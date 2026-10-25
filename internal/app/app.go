package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	lokiAdapter "tailfix/internal/adapters/ingest/loki"
	anthropicAdapter "tailfix/internal/adapters/llm/anthropic"
	githubAdapter "tailfix/internal/adapters/scm/github"
	memoryState "tailfix/internal/adapters/state/memory"
	postgresState "tailfix/internal/adapters/state/postgres"
	"tailfix/internal/adapters/stub"
	"tailfix/internal/config"
	"tailfix/internal/domain"
	"tailfix/internal/logparse"
	"tailfix/internal/obs"
	"tailfix/internal/ports"
	"tailfix/internal/sanitizer"
	"tailfix/internal/stacktrace"
	detect "tailfix/internal/usecases/detect"
	pipeline "tailfix/internal/usecases/pipeline"
)

// maxConcurrentPipelines caps the number of LLM+SCM pipelines running at once
// across all services. Each pipeline holds open HTTP connections for ~30-90s.
const maxConcurrentPipelines = 5

type nopSource struct{}

func (n *nopSource) Events(ctx context.Context) (<-chan domain.LogEvent, error) {
	ch := make(chan domain.LogEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

type nopTarget struct{}

func (n *nopTarget) OpenDraftPR(_ context.Context, _ domain.ChangeSet) (string, error) {
	return "local://stub-pr", nil
}

// serviceRoute pairs the PR target with an optional file fetcher for a service.
type serviceRoute struct {
	target  ports.PRTarget
	fetcher ports.FileFetcher // nil when the SCM adapter does not support file reads
}

func Run(ctx context.Context, cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := obs.NewLogger()
	status := obs.NewStatusPrinter()

	var provider ports.LLMProvider
	switch cfg.LLM.Kind {
	case "anthropic":
		apiKey, secretErr := config.Secret("TAILFIX_ANTHROPIC_API_KEY")
		if secretErr != nil {
			return fmt.Errorf("anthropic provider: %w", secretErr)
		}
		p, anthropicErr := anthropicAdapter.New(anthropicAdapter.Config{
			APIKey:  apiKey,
			Model:   cfg.LLM.Model,
			BaseURL: cfg.LLM.BaseURL,
			Timeout: cfg.LLM.Timeout,
		})
		if anthropicErr != nil {
			return fmt.Errorf("anthropic provider: %w", anthropicErr)
		}
		// LLM calls (especially remediation) outlast the generic per-attempt timeout.
		llmResilience := cfg.Resilience
		llmResilience.Timeout.Timeout = cfg.LLM.Timeout
		p.WithResilience(llmResilience)
		provider = p
	case "stub", "":
		provider = stub.New()
	default:
		return fmt.Errorf("unsupported llm.kind %q", cfg.LLM.Kind)
	}

	// Resolved lazily so configs without GitHub never require the token.
	githubToken := func() (string, error) { return config.Secret("TAILFIX_GITHUB_TOKEN") }

	var defaultTarget ports.PRTarget
	var defaultFetcher ports.FileFetcher
	switch cfg.SCM.Kind {
	case "github":
		token, secretErr := githubToken()
		if secretErr != nil {
			return fmt.Errorf("github adapter: %w", secretErr)
		}
		opener, ghErr := githubAdapter.New(githubAdapter.Config{
			Token:      token,
			Owner:      cfg.SCM.Owner,
			Repo:       cfg.SCM.Repo,
			BaseBranch: cfg.SCM.BaseBranch,
			BaseURL:    cfg.SCM.BaseURL,
		})
		if ghErr != nil {
			return fmt.Errorf("github adapter: %w", ghErr)
		}
		opener.WithResilience(cfg.Resilience)
		defaultTarget = opener
		defaultFetcher = opener
	case "nop", "":
		defaultTarget = &nopTarget{}
	default:
		return fmt.Errorf("unsupported scm.kind %q", cfg.SCM.Kind)
	}

	// Per-service routing table — overrides the default target/fetcher above.
	routingTable := make(map[string]serviceRoute)
	for _, t := range cfg.Targets {
		owner, repo, parseErr := config.ParseRepoURL(t.RepoURL)
		if parseErr != nil {
			return fmt.Errorf("parse repo_url for service %q: %w", t.Service, parseErr)
		}
		baseBranch := t.BaseBranch
		if baseBranch == "" {
			baseBranch = "main"
		}
		token, secretErr := githubToken()
		if secretErr != nil {
			return fmt.Errorf("github adapter for service %q: %w", t.Service, secretErr)
		}
		opener, ghErr := githubAdapter.New(githubAdapter.Config{
			Token:      token,
			Owner:      owner,
			Repo:       repo,
			BaseBranch: baseBranch,
			BaseURL:    cfg.SCM.BaseURL,
		})
		if ghErr != nil {
			return fmt.Errorf("github adapter for service %q: %w", t.Service, ghErr)
		}
		opener.WithResilience(cfg.Resilience)
		routingTable[t.Service] = serviceRoute{target: opener, fetcher: opener}
	}

	detCfg := detect.Config{
		Window:                 cfg.Detect.Window,
		MinEvents:              cfg.Detect.MinEvents,
		ErrorRateThreshold:     cfg.Detect.ErrorRateThreshold,
		CriticalBurstThreshold: cfg.Detect.CriticalBurstThreshold,
	}

	// Shared pipeline options, built once — the per-route fetcher is added per incident.
	pipeOpts := []pipeline.Option{
		pipeline.WithLogger(logger),
		pipeline.WithRemediationAttempts(cfg.Pipeline.RemediationAttempts),
	}

	// sem caps concurrent LLM+SCM pipelines; wg tracks in-flight goroutines for
	// graceful drain when ctx is cancelled.
	sem := make(chan struct{}, maxConcurrentPipelines)
	var wg sync.WaitGroup

	// runWorker launches a goroutine that reads log events from src, feeds them into
	// det, and dispatches a bounded pipeline goroutine for each incident that fires.
	// defaultRoute is used when the incident's service has no entry in routingTable.
	runWorker := func(src ports.LogSource, det *detect.Detector, defaultRoute serviceRoute) {
		events, startErr := src.Events(ctx)
		if startErr != nil {
			logger.Error("start ingest worker", "err", startErr)
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case e, ok := <-events:
					if !ok {
						return
					}
					// Only errors become incidents; the level is resolved by the source.
					if !logparse.IsError(e.Level) {
						continue
					}
					e.Message = sanitizer.Redact(e.Message)
					inc, fired := det.Add(e)
					if !fired {
						continue
					}
					// Per-service entry in the routing table wins over the worker default.
					incRoute := defaultRoute
					if r, found := routingTable[inc.Service]; found {
						incRoute = r
					}
					inc = enrichWithSource(ctx, inc, incRoute.fetcher)

					// Acquire a pipeline slot, respecting context cancellation.
					select {
					case sem <- struct{}{}:
					case <-ctx.Done():
						return
					}

					wg.Add(1)
					incCopy := inc
					routeCopy := incRoute
					go func() {
						defer wg.Done()
						defer func() { <-sem }()
						// Decouple the pipeline context from the shutdown signal so an
						// in-flight LLM+GitHub run can complete gracefully after SIGTERM.
						// pipeline.timeout bounds the run so drain cannot hang indefinitely.
						pipeCtx, pipeCancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.Pipeline.Timeout)
						defer pipeCancel()
						opts := append([]pipeline.Option{pipeline.WithFileFetcher(routeCopy.fetcher)}, pipeOpts...)
						pipe := pipeline.New(provider, routeCopy.target, status, opts...)
						if runErr := pipe.Run(pipeCtx, incCopy); runErr != nil {
							logger.Error("pipeline error", "err", runErr)
						}
					}()

				case <-ctx.Done():
					return
				}
			}
		}()
	}

	store, err := openState(ctx, cfg.State.Kind)
	if err != nil {
		return err
	}
	defer store.Close() //nolint:errcheck

	// newLokiSource resolves credentials up front so a missing secret fails
	// startup before any worker runs.
	newLokiSource := func(url, query string, auth config.LokiAuthConfig) (*lokiAdapter.Source, error) {
		a, authErr := lokiAuth(auth)
		if authErr != nil {
			return nil, authErr
		}
		return lokiAdapter.New(lokiAdapter.Config{
			URL:          url,
			Query:        query,
			PollInterval: cfg.Ingest.PollInterval,
			Delay:        cfg.Ingest.Delay,
			Lookback:     cfg.Ingest.Lookback,
			MaxCatchup:   cfg.Ingest.MaxCatchup,
			PageLimit:    cfg.Ingest.PageLimit,
			Auth:         a,
			State:        store,
			Logger:       logger,
		}), nil
	}

	type worker struct {
		src   ports.LogSource
		route serviceRoute
	}
	defaultRoute := serviceRoute{target: defaultTarget, fetcher: defaultFetcher}
	var workers []worker

	// Default ingest worker — reads all services from the shared stream.
	switch cfg.Ingest.Kind {
	case "loki":
		src, srcErr := newLokiSource(cfg.Ingest.URL, cfg.Ingest.Query, cfg.Ingest.Auth)
		if srcErr != nil {
			return fmt.Errorf("ingest: %w", srcErr)
		}
		workers = append(workers, worker{src, defaultRoute})
	case "nop", "":
		workers = append(workers, worker{&nopSource{}, defaultRoute})
	default:
		return fmt.Errorf("unsupported ingest.kind %q", cfg.Ingest.Kind)
	}

	// Per-target workers for services that declare their own loki_query.
	for _, t := range cfg.Targets {
		if t.LokiQuery == "" {
			continue
		}
		lokiURL := t.LokiURL
		if lokiURL == "" {
			lokiURL = cfg.Ingest.URL
		}
		auth := cfg.Ingest.Auth
		if t.LokiAuth != nil {
			auth = *t.LokiAuth
		}
		route, found := routingTable[t.Service]
		if !found {
			route = defaultRoute
		}
		src, srcErr := newLokiSource(lokiURL, t.LokiQuery, auth)
		if srcErr != nil {
			return fmt.Errorf("ingest for service %q: %w", t.Service, srcErr)
		}
		workers = append(workers, worker{src, route})
	}

	for _, w := range workers {
		runWorker(w.src, detect.New(detCfg), w.route)
	}

	logger.Info("tailfix started",
		"ingest", cfg.Ingest.Kind,
		"llm", cfg.LLM.Kind,
		"scm", cfg.SCM.Kind,
		"workers", len(workers),
		"state", cfg.State.Kind,
		"max_pipelines", maxConcurrentPipelines,
	)

	<-ctx.Done()
	wg.Wait()
	return nil
}

// enrichWithSource parses stack frames from incident events and fetches matching
// source files from the target repo. Errors are silently skipped — enrichment is
// best-effort and should never block the pipeline.
func enrichWithSource(ctx context.Context, inc domain.Incident, fetcher ports.FileFetcher) domain.Incident {
	if fetcher == nil {
		return inc
	}
	var msgs strings.Builder
	for _, e := range inc.Events {
		msgs.WriteString(e.Message)
		msgs.WriteByte('\n')
	}
	for _, frame := range stacktrace.Parse(msgs.String()) {
		content, err := fetcher.FetchFile(ctx, frame.File)
		if err != nil {
			continue
		}
		inc.SourceFiles = append(inc.SourceFiles, domain.SourceFile{
			Path:    frame.File,
			Content: content,
		})
	}
	return inc
}

// openState builds the configured state store; postgres fails fast when the
// database is unset or unreachable.
func openState(ctx context.Context, kind string) (ports.StateStore, error) {
	if kind != "postgres" {
		return memoryState.New(), nil
	}
	dsn, err := config.Secret("TAILFIX_DATABASE_URL")
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if dsn == "" {
		return nil, fmt.Errorf("state: TAILFIX_DATABASE_URL is required when state.kind is postgres")
	}
	connectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	store, err := postgresState.Open(connectCtx, dsn)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return store, nil
}

// lokiAuth resolves the secret for a Loki auth block from its env var.
func lokiAuth(a config.LokiAuthConfig) (lokiAdapter.Auth, error) {
	kind := a.Kind
	if kind == "" {
		kind = "none"
	}
	out := lokiAdapter.Auth{Kind: kind, Username: a.Username, Tenant: a.Tenant}
	envName := a.SecretEnvName()
	if envName == "" {
		return out, nil
	}
	secret, err := config.Secret(envName)
	if err != nil {
		return lokiAdapter.Auth{}, err
	}
	if secret == "" {
		return lokiAdapter.Auth{}, fmt.Errorf("%s is required when loki auth kind is %s", envName, kind)
	}
	out.Secret = secret
	return out, nil
}
