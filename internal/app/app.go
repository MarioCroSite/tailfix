package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	lokiAdapter "tailfix/internal/adapters/ingest/loki"
	anthropicAdapter "tailfix/internal/adapters/llm/anthropic"
	githubAdapter "tailfix/internal/adapters/scm/github"
	"tailfix/internal/adapters/stub"
	"tailfix/internal/config"
	"tailfix/internal/domain"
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
		p, anthropicErr := anthropicAdapter.New(anthropicAdapter.Config{
			APIKey:  os.Getenv("TAILFIX_ANTHROPIC_API_KEY"),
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

	var defaultTarget ports.PRTarget
	var defaultFetcher ports.FileFetcher
	switch cfg.SCM.Kind {
	case "github":
		opener, ghErr := githubAdapter.New(githubAdapter.Config{
			Token:      os.Getenv("TAILFIX_GITHUB_TOKEN"),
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
		opener, ghErr := githubAdapter.New(githubAdapter.Config{
			Token:      os.Getenv("TAILFIX_GITHUB_TOKEN"),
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

	// Default ingest worker — reads all services from the shared stream.
	workers := 1
	switch cfg.Ingest.Kind {
	case "loki":
		src := lokiAdapter.New(lokiAdapter.Config{
			URL:          cfg.Ingest.URL,
			Query:        cfg.Ingest.Query,
			PollInterval: cfg.Ingest.PollInterval,
		})
		runWorker(src, detect.New(detCfg), serviceRoute{target: defaultTarget, fetcher: defaultFetcher})
	case "nop", "":
		runWorker(&nopSource{}, detect.New(detCfg), serviceRoute{target: defaultTarget, fetcher: defaultFetcher})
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
		route, found := routingTable[t.Service]
		if !found {
			route = serviceRoute{target: defaultTarget, fetcher: defaultFetcher}
		}
		src := lokiAdapter.New(lokiAdapter.Config{
			URL:          lokiURL,
			Query:        t.LokiQuery,
			PollInterval: cfg.Ingest.PollInterval,
		})
		runWorker(src, detect.New(detCfg), route)
		workers++
	}

	logger.Info("tailfix started",
		"ingest", cfg.Ingest.Kind,
		"llm", cfg.LLM.Kind,
		"scm", cfg.SCM.Kind,
		"workers", workers,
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
