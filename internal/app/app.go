package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"tailfix/internal/adapters/stub"
	"tailfix/internal/config"
	"tailfix/internal/domain"
	"tailfix/internal/obs"
	"tailfix/internal/ports"
	"tailfix/internal/sanitizer"
	detect "tailfix/internal/usecases/detect"
	pipeline "tailfix/internal/usecases/pipeline"
)

// maxConcurrentPipelines caps the number of LLM+SCM pipelines running at once.
const maxConcurrentPipelines = 5

type nopSource struct{}

func (n *nopSource) Events(ctx context.Context) (<-chan domain.LogEvent, error) {
	ch := make(chan domain.LogEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

type nopTarget struct{}

func (n *nopTarget) OpenDraftPR(_ context.Context, _ domain.Patch) (string, error) {
	return "local://stub-pr", nil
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
	case "stub", "":
		provider = stub.New()
	default:
		return fmt.Errorf("unsupported llm.kind %q (phase 2 supports: stub)", cfg.LLM.Kind)
	}

	var target ports.PRTarget
	switch cfg.SCM.Kind {
	case "nop", "":
		target = &nopTarget{}
	default:
		return fmt.Errorf("unsupported scm.kind %q (phase 2 supports: nop)", cfg.SCM.Kind)
	}

	detCfg := detect.Config{
		Window:                 cfg.Detect.Window,
		MinEvents:              cfg.Detect.MinEvents,
		ErrorRateThreshold:     cfg.Detect.ErrorRateThreshold,
		CriticalBurstThreshold: cfg.Detect.CriticalBurstThreshold,
	}

	pipeOpts := []pipeline.Option{
		pipeline.WithLogger(logger),
	}

	sem := make(chan struct{}, maxConcurrentPipelines)
	var wg sync.WaitGroup

	runWorker := func(src ports.LogSource, det *detect.Detector) {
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

					select {
					case sem <- struct{}{}:
					case <-ctx.Done():
						return
					}

					wg.Add(1)
					incCopy := inc
					go func() {
						defer wg.Done()
						defer func() { <-sem }()
						// Decouple pipeline ctx from shutdown so in-flight LLM calls finish.
						pipeCtx, pipeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
						defer pipeCancel()
						pipe := pipeline.New(provider, target, status, pipeOpts...)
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

	switch cfg.Ingest.Kind {
	case "nop", "":
		runWorker(&nopSource{}, detect.New(detCfg))
	default:
		return fmt.Errorf("unsupported ingest.kind %q (phase 2 supports: nop)", cfg.Ingest.Kind)
	}

	logger.Info("tailfix started",
		"ingest", cfg.Ingest.Kind,
		"llm", cfg.LLM.Kind,
		"scm", cfg.SCM.Kind,
	)

	<-ctx.Done()
	wg.Wait()
	return nil
}
