package app

import (
	"fmt"
	"log/slog"

	"github.com/MarioCroSite/tailfix/internal/adapters/scm/github"
	"github.com/MarioCroSite/tailfix/internal/adapters/stub"
	"github.com/MarioCroSite/tailfix/internal/config"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/usecases/ciwatch"
	"github.com/MarioCroSite/tailfix/internal/usecases/dedup"
)

// routing says which repository the errors of a service belong to.
type routing struct {
	fallback  *route
	byService map[string]*route
	ownQuery  map[string]bool // services with a loki_query of their own
}

func newRouting(cfg *config.Config, provider ports.LLMProvider, store ports.StateStore, logger *slog.Logger) (routing, error) {
	r := routing{byService: map[string]*route{}, ownQuery: map[string]bool{}}
	switch cfg.SCM.Kind {
	case "github":
		fallback, err := newGitHubRoute(cfg, cfg.SCM.Owner, cfg.SCM.Repo, cfg.SCM.BaseBranch, provider, store, logger)
		if err != nil {
			return routing{}, fmt.Errorf("github adapter: %w", err)
		}
		r.fallback = fallback
	case "nop", "":
		r.fallback = &route{repo: "default", target: stub.Target{}}
	default:
		return routing{}, fmt.Errorf("unsupported scm.kind %q", cfg.SCM.Kind)
	}

	for _, t := range cfg.Targets {
		owner, repo, err := config.ParseRepoURL(t.RepoURL, cfg.SCM.BaseURL)
		if err != nil {
			return routing{}, fmt.Errorf("parse repo_url for service %q: %w", t.Service, err)
		}
		baseBranch := t.BaseBranch
		if baseBranch == "" {
			baseBranch = "main"
		}
		target, err := newGitHubRoute(cfg, owner, repo, baseBranch, provider, store, logger)
		if err != nil {
			return routing{}, fmt.Errorf("github adapter for service %q: %w", t.Service, err)
		}
		r.byService[t.Service] = target
		if t.LokiQuery != "" {
			r.ownQuery[t.Service] = true
		}
	}
	return r, nil
}

// ciWatchers returns the CI watcher of every repository that has one.
func (r routing) ciWatchers() map[string]visitor {
	out := map[string]visitor{}
	if r.fallback.ci != nil {
		out[r.fallback.repo] = r.fallback.ci
	}
	for _, t := range r.byService {
		if t.ci != nil {
			out[t.repo] = t.ci
		}
	}
	return out
}

// newGitHubRoute connects one repository. The token is read here, so configs
// without GitHub never need it.
func newGitHubRoute(cfg *config.Config, owner, repo, baseBranch string, provider ports.LLMProvider, store ports.StateStore, logger *slog.Logger) (*route, error) {
	token, err := config.Secret("TAILFIX_GITHUB_TOKEN")
	if err != nil {
		return nil, err
	}
	client, err := github.New(github.Config{
		Token:      token,
		Owner:      owner,
		Repo:       repo,
		BaseBranch: baseBranch,
		BaseURL:    cfg.SCM.BaseURL,
	})
	if err != nil {
		return nil, err
	}
	client.WithResilience(cfg.Resilience)
	name := owner + "/" + repo
	r := &route{
		repo:    name,
		target:  client,
		fetcher: client,
		tracker: client,
		index:   repomap.NewCache(client, repoTreeTTL, nil),
		checker: dedup.NewChecker(client, store, name, cfg.SCM.Label, cfg.SCM.IgnoreLabel, nil),
	}
	if cfg.CI.Enabled {
		r.ci = ciwatch.NewWatcher(client, provider, r.index.Index, ciwatch.Config{
			MaxAttempts:  cfg.CI.MaxAttempts,
			StartTimeout: cfg.CI.StartTimeout,
			MaxWatch:     cfg.CI.MaxWatch,
			LLMAttempts:  cfg.Pipeline.RemediationAttempts,
			BaseBranch:   baseBranch,
		}, nil, logger)
	}
	return r, nil
}
