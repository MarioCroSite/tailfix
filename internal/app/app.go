package app

import (
	"context"
	"fmt"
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
	"tailfix/internal/repomap"
	"tailfix/internal/sanitizer"
	"tailfix/internal/usecases/ciwatch"
	"tailfix/internal/usecases/dedup"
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

func (n *nopTarget) OpenDraftPR(_ context.Context, _ domain.ChangeSet) (domain.ItemRef, error) {
	return domain.ItemRef{URL: "local://stub-pr"}, nil
}

// pruneEvery is how often old occurrence rows are deleted.
const (
	pruneEvery          = time.Hour
	occurrenceRetention = 30 * 24 * time.Hour
	repoTreeTTL         = 10 * time.Minute
	tickEvery           = time.Second
)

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

	store, err := openState(ctx, cfg.State.Kind, lokiSources(cfg)+maxConcurrentPipelines)
	if err != nil {
		return err
	}
	defer store.Close() //nolint:errcheck

	// Resolved lazily so configs without GitHub never require the token.
	githubToken := func() (string, error) { return config.Secret("TAILFIX_GITHUB_TOKEN") }
	newGitHubRoute := func(owner, repo, baseBranch string) (*route, error) {
		token, secretErr := githubToken()
		if secretErr != nil {
			return nil, secretErr
		}
		opener, ghErr := githubAdapter.New(githubAdapter.Config{
			Token:      token,
			Owner:      owner,
			Repo:       repo,
			BaseBranch: baseBranch,
			BaseURL:    cfg.SCM.BaseURL,
		})
		if ghErr != nil {
			return nil, ghErr
		}
		opener.WithResilience(cfg.Resilience)
		name := owner + "/" + repo
		r := &route{
			repo:    name,
			target:  opener,
			fetcher: opener,
			tracker: opener,
			index:   repomap.NewCache(opener, repoTreeTTL, nil),
			checker: dedup.NewChecker(opener, store, name, cfg.SCM.Label, cfg.SCM.IgnoreLabel, nil),
		}
		if cfg.CI.Enabled {
			r.ci = ciwatch.NewWatcher(opener, provider, r.index.Index, ciwatch.Config{
				MaxAttempts:  cfg.CI.MaxAttempts,
				StartTimeout: cfg.CI.StartTimeout,
				MaxWatch:     cfg.CI.MaxWatch,
				LLMAttempts:  cfg.Pipeline.RemediationAttempts,
				BaseBranch:   baseBranch,
			}, nil, logger)
		}
		return r, nil
	}

	var fallback *route
	switch cfg.SCM.Kind {
	case "github":
		r, ghErr := newGitHubRoute(cfg.SCM.Owner, cfg.SCM.Repo, cfg.SCM.BaseBranch)
		if ghErr != nil {
			return fmt.Errorf("github adapter: %w", ghErr)
		}
		fallback = r
	case "nop", "":
		fallback = &route{repo: "default", target: &nopTarget{}}
	default:
		return fmt.Errorf("unsupported scm.kind %q", cfg.SCM.Kind)
	}

	// Per-service routes override the fallback.
	routes := make(map[string]*route)
	ownQuery := make(map[string]bool)
	for _, t := range cfg.Targets {
		owner, repo, parseErr := config.ParseRepoURL(t.RepoURL, cfg.SCM.BaseURL)
		if parseErr != nil {
			return fmt.Errorf("parse repo_url for service %q: %w", t.Service, parseErr)
		}
		baseBranch := t.BaseBranch
		if baseBranch == "" {
			baseBranch = "main"
		}
		r, ghErr := newGitHubRoute(owner, repo, baseBranch)
		if ghErr != nil {
			return fmt.Errorf("github adapter for service %q: %w", t.Service, ghErr)
		}
		routes[t.Service] = r
		if t.LokiQuery != "" {
			ownQuery[t.Service] = true
		}
	}

	pipeOpts := []pipeline.Option{
		pipeline.WithLogger(logger),
		pipeline.WithRemediationAttempts(cfg.Pipeline.RemediationAttempts),
	}
	disp := newDispatcher(dispatcherDeps{
		det: detect.New(detect.Config{
			Window:     cfg.Detect.Window,
			CollectFor: cfg.Detect.CollectFor,
		}),
		store:    store,
		routes:   routes,
		fallback: fallback,
		ownQuery: ownQuery,
		naming:   cfg.NamingFor,
		minOcc:   cfg.MinOccurrencesFor,
		run: func(ctx context.Context, r *route, inc domain.Incident, pub pipeline.Publish) (pipeline.Result, error) {
			// Decouple the run from the shutdown signal so an in-flight
			// LLM+GitHub run completes after SIGTERM; pipeline.timeout bounds it.
			runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.Pipeline.Timeout)
			defer cancel()
			opts := append([]pipeline.Option{pipeline.WithFileFetcher(r.fetcher)}, pipeOpts...)
			if r.tracker != nil {
				opts = append(opts, pipeline.WithIssueTracker(r.tracker))
			}
			return pipeline.New(provider, r.target, status, opts...).Run(runCtx, inc, pub)
		},
		now:            time.Now,
		log:            logger,
		maxPipelines:   maxConcurrentPipelines,
		maxRunsPerHour: cfg.Pipeline.MaxRunsPerHour,
	})

	ciWatchers := map[string]visitor{}
	for _, r := range append([]*route{fallback}, mapValues(routes)...) {
		if r.ci != nil {
			ciWatchers[r.repo] = r.ci
		}
	}
	poll := newPoller(store, func(repo string) visitor { return ciWatchers[repo] },
		cfg.CI.PollInterval, disp.sem, time.Now, logger)
	poll.visitTimeout = cfg.Pipeline.Timeout

	var wg sync.WaitGroup
	// runWorker forwards error events from src to the dispatcher.
	runWorker := func(src ports.LogSource, fromDefault bool) {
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
					disp.handle(ctx, e, fromDefault)
				case <-ctx.Done():
					return
				}
			}
		}()
	}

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
		src         ports.LogSource
		fromDefault bool
	}
	var workers []worker

	// Default ingest worker — reads all services from the shared stream.
	switch cfg.Ingest.Kind {
	case "loki":
		src, srcErr := newLokiSource(cfg.Ingest.URL, cfg.Ingest.Query, cfg.Ingest.Auth)
		if srcErr != nil {
			return fmt.Errorf("ingest: %w", srcErr)
		}
		workers = append(workers, worker{src, true})
	case "nop", "":
		workers = append(workers, worker{&nopSource{}, true})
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
		src, srcErr := newLokiSource(lokiURL, t.LokiQuery, auth)
		if srcErr != nil {
			return fmt.Errorf("ingest for service %q: %w", t.Service, srcErr)
		}
		workers = append(workers, worker{src, false})
	}

	for _, w := range workers {
		runWorker(w.src, w.fromDefault)
	}

	// The dispatcher's clock: retry deferred events, fire due incidents, and
	// prune old occurrence rows.
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(tickEvery)
		defer ticker.Stop()
		lastPrune := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				disp.tick(ctx)
				poll.tick(ctx)
				if now.Sub(lastPrune) >= pruneEvery {
					lastPrune = now
					if pruneErr := store.PruneOccurrences(ctx, now.Add(-occurrenceRetention)); pruneErr != nil {
						logger.Warn("prune occurrences", "err", pruneErr)
					}
					if pruneErr := store.PruneWatches(ctx, now.Add(-occurrenceRetention)); pruneErr != nil {
						logger.Warn("prune CI watches", "err", pruneErr)
					}
				}
			}
		}
	}()

	logger.Info("tailfix started",
		"ingest", cfg.Ingest.Kind,
		"llm", cfg.LLM.Kind,
		"scm", cfg.SCM.Kind,
		"workers", len(workers),
		"state", cfg.State.Kind,
		"ci_watch", cfg.CI.Enabled && len(ciWatchers) > 0,
		"max_pipelines", maxConcurrentPipelines,
		"max_runs_per_hour", cfg.Pipeline.MaxRunsPerHour,
	)

	<-ctx.Done()
	wg.Wait()
	disp.wait()
	poll.wait()
	return nil
}

func mapValues(m map[string]*route) []*route {
	out := make([]*route, 0, len(m))
	for _, r := range m {
		out = append(out, r)
	}
	return out
}

// lokiSources counts the ingest workers, each of which holds a source lock.
func lokiSources(cfg *config.Config) int {
	n := 1
	for _, t := range cfg.Targets {
		if t.LokiQuery != "" {
			n++
		}
	}
	return n
}

// openState builds the configured state store; postgres fails fast when the
// database is unset or unreachable. longLived is how many locks, each holding
// a database connection, may be taken at once.
func openState(ctx context.Context, kind string, longLived int) (ports.StateStore, error) {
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
	store, err := postgresState.Open(connectCtx, dsn, longLived)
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
