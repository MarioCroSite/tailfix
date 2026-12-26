// Package app is the composition root: it builds the adapters the config asks
// for, connects them to the use cases, and runs them until shutdown.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/status/terminal"
	"github.com/MarioCroSite/tailfix/internal/config"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/logparse"
	"github.com/MarioCroSite/tailfix/internal/obs"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/sanitizer"
	"github.com/MarioCroSite/tailfix/internal/usecases/detect"
	"github.com/MarioCroSite/tailfix/internal/usecases/pipeline"
)

const (
	// maxConcurrentPipelines caps the number of LLM+SCM pipelines running at once
	// across all services. Each pipeline holds open HTTP connections for ~30-90s.
	maxConcurrentPipelines = 5

	tickEvery = time.Second
	// pruneEvery is how often old occurrence rows and CI watches are deleted.
	pruneEvery   = time.Hour
	rowRetention = 30 * 24 * time.Hour
	repoTreeTTL  = 10 * time.Minute
)

// Run starts tailfix with the config file at cfgPath and blocks until ctx is
// cancelled and all work in progress has finished.
func Run(ctx context.Context, cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := obs.NewLogger()

	provider, err := newProvider(cfg)
	if err != nil {
		return err
	}
	store, err := openState(ctx, cfg.State.Kind, lokiSources(cfg)+maxConcurrentPipelines)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := store.Close(); closeErr != nil {
			logger.Warn("close state store", "err", closeErr)
		}
	}()
	routes, err := newRouting(cfg, provider, store, logger)
	if err != nil {
		return err
	}
	workers, err := newWorkers(cfg, store, logger)
	if err != nil {
		return err
	}

	disp := newDispatcher(dispatcherDeps{
		det:            detect.New(detect.Config{Window: cfg.Detect.Window, CollectFor: cfg.Detect.CollectFor}),
		store:          store,
		routes:         routes.byService,
		fallback:       routes.fallback,
		ownQuery:       routes.ownQuery,
		naming:         cfg.NamingFor,
		minOcc:         cfg.MinOccurrencesFor,
		run:            newRunner(cfg, provider, terminal.New(os.Stdout), logger),
		now:            time.Now,
		log:            logger,
		maxPipelines:   maxConcurrentPipelines,
		maxRunsPerHour: cfg.Pipeline.MaxRunsPerHour,
	})
	watchers := routes.ciWatchers()
	poll := newPoller(store, func(repo string) visitor { return watchers[repo] },
		cfg.CI.PollInterval, disp.sem, time.Now, logger)
	poll.visitTimeout = cfg.Pipeline.Timeout

	var wg sync.WaitGroup
	for _, w := range workers {
		events, startErr := w.src.Events(ctx)
		if startErr != nil {
			logger.Error("start ingest worker", "err", startErr)
			continue
		}
		wg.Go(func() { forwardErrors(ctx, events, disp, w.fromDefault) })
	}
	wg.Go(func() { runClock(ctx, disp, poll, store, logger) })

	logger.Info("tailfix started",
		"ingest", cfg.Ingest.Kind,
		"llm", cfg.LLM.Kind,
		"scm", cfg.SCM.Kind,
		"workers", len(workers),
		"state", cfg.State.Kind,
		"ci_watch", len(watchers) > 0,
		"max_pipelines", maxConcurrentPipelines,
		"max_runs_per_hour", cfg.Pipeline.MaxRunsPerHour,
	)

	<-ctx.Done()
	wg.Wait()
	disp.wait()
	poll.wait()
	return nil
}

// newRunner returns the function that takes one incident through the pipeline.
func newRunner(cfg *config.Config, provider ports.LLMProvider, status ports.StatusReporter, logger *slog.Logger) runFunc {
	return func(ctx context.Context, r *route, inc domain.Incident, pub pipeline.Publish) (pipeline.Result, error) {
		// Decouple the run from the shutdown signal so an in-flight
		// LLM+GitHub run completes after SIGTERM; pipeline.timeout bounds it.
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.Pipeline.Timeout)
		defer cancel()
		opts := []pipeline.Option{
			pipeline.WithFileFetcher(r.fetcher),
			pipeline.WithLogger(logger),
			pipeline.WithRemediationAttempts(cfg.Pipeline.RemediationAttempts),
		}
		if r.tracker != nil {
			opts = append(opts, pipeline.WithIssueTracker(r.tracker))
		}
		return pipeline.New(provider, r.target, status, opts...).Run(runCtx, inc, pub)
	}
}

// forwardErrors hands the error events of one source to the dispatcher, with
// secrets removed.
func forwardErrors(ctx context.Context, events <-chan domain.LogEvent, disp *dispatcher, fromDefault bool) {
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
}

// runClock retries deferred events, fires due incidents, visits CI watches and
// prunes old rows until ctx ends.
func runClock(ctx context.Context, disp *dispatcher, poll *poller, store ports.StateStore, logger *slog.Logger) {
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
			if now.Sub(lastPrune) < pruneEvery {
				continue
			}
			lastPrune = now
			if err := store.PruneOccurrences(ctx, now.Add(-rowRetention)); err != nil {
				logger.Warn("prune occurrences", "err", err)
			}
			if err := store.PruneWatches(ctx, now.Add(-rowRetention)); err != nil {
				logger.Warn("prune CI watches", "err", err)
			}
		}
	}
}
