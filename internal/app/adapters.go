package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/ingest/loki"
	"github.com/MarioCroSite/tailfix/internal/adapters/llm/anthropic"
	"github.com/MarioCroSite/tailfix/internal/adapters/state/memory"
	"github.com/MarioCroSite/tailfix/internal/adapters/state/postgres"
	"github.com/MarioCroSite/tailfix/internal/adapters/stub"
	"github.com/MarioCroSite/tailfix/internal/config"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

const stateConnectTimeout = 30 * time.Second

func newProvider(cfg *config.Config) (ports.LLMProvider, error) {
	switch cfg.LLM.Kind {
	case "anthropic":
		apiKey, err := config.Secret("TAILFIX_ANTHROPIC_API_KEY")
		if err != nil {
			return nil, fmt.Errorf("anthropic provider: %w", err)
		}
		p, err := anthropic.New(anthropic.Config{
			APIKey:  apiKey,
			Model:   cfg.LLM.Model,
			BaseURL: cfg.LLM.BaseURL,
			Timeout: cfg.LLM.Timeout,
		})
		if err != nil {
			return nil, fmt.Errorf("anthropic provider: %w", err)
		}
		// LLM calls (especially remediation) outlast the generic per-attempt timeout.
		res := cfg.Resilience
		res.Timeout.Timeout = cfg.LLM.Timeout
		return p.WithResilience(res), nil
	case "stub", "":
		return stub.New(), nil
	default:
		return nil, fmt.Errorf("unsupported llm.kind %q", cfg.LLM.Kind)
	}
}

// openState builds the configured state store; postgres fails fast when the
// database is unset or unreachable. longLived is how many locks, each holding
// a database connection, may be taken at once.
func openState(ctx context.Context, kind string, longLived int) (ports.StateStore, error) {
	if kind != "postgres" {
		return memory.New(), nil
	}
	dsn, err := config.Secret("TAILFIX_DATABASE_URL")
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if dsn == "" {
		return nil, errors.New("state: TAILFIX_DATABASE_URL is required when state.kind is postgres")
	}
	connectCtx, cancel := context.WithTimeout(ctx, stateConnectTimeout)
	defer cancel()
	store, err := postgres.Open(connectCtx, dsn, longLived)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return store, nil
}

// worker reads one log source. fromDefault marks the stream shared by all
// services without a loki_query of their own.
type worker struct {
	src         ports.LogSource
	fromDefault bool
}

// newWorkers builds the default source and one per target with its own
// loki_query. Credentials are resolved here, so a missing secret fails startup
// before any source is read.
func newWorkers(cfg *config.Config, store ports.StateStore, logger *slog.Logger) ([]worker, error) {
	var workers []worker
	switch cfg.Ingest.Kind {
	case "loki":
		src, err := newLokiSource(cfg, cfg.Ingest.URL, cfg.Ingest.Query, cfg.Ingest.Auth, store, logger)
		if err != nil {
			return nil, fmt.Errorf("ingest: %w", err)
		}
		workers = append(workers, worker{src, true})
	case "nop", "":
		workers = append(workers, worker{stub.Source{}, true})
	default:
		return nil, fmt.Errorf("unsupported ingest.kind %q", cfg.Ingest.Kind)
	}

	for _, t := range cfg.Targets {
		if t.LokiQuery == "" {
			continue
		}
		url, auth := t.LokiURL, cfg.Ingest.Auth
		if url == "" {
			url = cfg.Ingest.URL
		}
		if t.LokiAuth != nil {
			auth = *t.LokiAuth
		}
		src, err := newLokiSource(cfg, url, t.LokiQuery, auth, store, logger)
		if err != nil {
			return nil, fmt.Errorf("ingest for service %q: %w", t.Service, err)
		}
		workers = append(workers, worker{src, false})
	}
	return workers, nil
}

func newLokiSource(cfg *config.Config, url, query string, auth config.LokiAuthConfig, store ports.StateStore, logger *slog.Logger) (*loki.Source, error) {
	a, err := lokiAuth(auth)
	if err != nil {
		return nil, err
	}
	return loki.New(loki.Config{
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

// lokiAuth resolves the secret for a Loki auth block from its env var.
func lokiAuth(a config.LokiAuthConfig) (loki.Auth, error) {
	kind := a.Kind
	if kind == "" {
		kind = "none"
	}
	out := loki.Auth{Kind: kind, Username: a.Username, Tenant: a.Tenant}
	envName := a.SecretEnvName()
	if envName == "" {
		return out, nil
	}
	secret, err := config.Secret(envName)
	if err != nil {
		return loki.Auth{}, err
	}
	if secret == "" {
		return loki.Auth{}, fmt.Errorf("%s is required when loki auth kind is %s", envName, kind)
	}
	out.Secret = secret
	return out, nil
}
