package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"tailfix/internal/resilience"
)

type Config struct {
	Ingest     IngestConfig      `yaml:"ingest"`
	Detect     DetectConfig      `yaml:"detect"`
	LLM        LLMConfig         `yaml:"llm"`
	SCM        SCMConfig         `yaml:"scm"`
	Targets    []TargetConfig    `yaml:"targets"`
	Pipeline   PipelineConfig    `yaml:"pipeline"`
	Resilience resilience.Config `yaml:"resilience"`
	State      StateConfig       `yaml:"state"`
}

// StateConfig selects where tailfix keeps its own state (e.g. the Loki cursor).
type StateConfig struct {
	Kind string `yaml:"kind"` // "memory" (default) | "postgres"
}

// LokiAuthConfig describes how to authenticate against Loki. The secret itself
// comes from the env var named by SecretEnvName, never from the config file.
type LokiAuthConfig struct {
	Kind      string `yaml:"kind"`       // "", "none", "basic", "bearer"
	Username  string `yaml:"username"`   // basic only; Grafana Cloud: instance ID
	Tenant    string `yaml:"tenant"`     // optional X-Scope-OrgID
	SecretEnv string `yaml:"secret_env"` // optional; default depends on Kind
}

// SecretEnvName returns the env var holding the password (basic) or token
// (bearer), or "" when no secret is needed.
func (a LokiAuthConfig) SecretEnvName() string {
	if a.Kind != "basic" && a.Kind != "bearer" {
		return ""
	}
	if a.SecretEnv != "" {
		return a.SecretEnv
	}
	if a.Kind == "basic" {
		return "TAILFIX_LOKI_PASSWORD"
	}
	return "TAILFIX_LOKI_TOKEN"
}

func (a LokiAuthConfig) validate(field string) error {
	switch a.Kind {
	case "", "none", "bearer":
		return nil
	case "basic":
		if a.Username == "" {
			return fmt.Errorf("%s.username is required when %s.kind is basic", field, field)
		}
		return nil
	default:
		return fmt.Errorf("%s.kind %q is not one of none, basic, bearer", field, a.Kind)
	}
}

type IngestConfig struct {
	Kind         string         `yaml:"kind"`
	URL          string         `yaml:"url"`
	Query        string         `yaml:"query"`
	PollInterval time.Duration  `yaml:"poll_interval"`
	Delay        time.Duration  `yaml:"delay"`       // query up to now-delay; Loki accepts entries slightly late
	Lookback     time.Duration  `yaml:"lookback"`    // re-read window for late entries
	MaxCatchup   time.Duration  `yaml:"max_catchup"` // furthest the cursor may lag before skipping ahead
	PageLimit    int            `yaml:"page_limit"`
	Auth         LokiAuthConfig `yaml:"auth"`
}

type DetectConfig struct {
	Window                 time.Duration `yaml:"window"`
	MinEvents              int           `yaml:"min_events"`
	ErrorRateThreshold     float64       `yaml:"error_rate_threshold"`
	CriticalBurstThreshold int           `yaml:"critical_burst_threshold"`
}

type LLMConfig struct {
	Kind    string        `yaml:"kind"`
	Model   string        `yaml:"model"`
	BaseURL string        `yaml:"base_url"` // empty = provider default
	Timeout time.Duration `yaml:"timeout"`  // per LLM call, including the resilience per-attempt timeout
}

type SCMConfig struct {
	Kind       string `yaml:"kind"`
	Owner      string `yaml:"owner"`
	Repo       string `yaml:"repo"`
	BaseBranch string `yaml:"base_branch"`
	BaseURL    string `yaml:"base_url"` // empty = https://api.github.com; set for GitHub Enterprise
}

type TargetConfig struct {
	Service    string `yaml:"service"`
	RepoURL    string `yaml:"repo_url"`
	BaseBranch string `yaml:"base_branch"`
	LokiURL    string `yaml:"loki_url"`
	LokiQuery  string `yaml:"loki_query"`
	// LokiAuth overrides ingest.auth for this target's loki_url; nil inherits it.
	LokiAuth *LokiAuthConfig `yaml:"loki_auth"`
}

// PipelineConfig bounds a single incident run.
type PipelineConfig struct {
	Timeout             time.Duration `yaml:"timeout"`
	RemediationAttempts int           `yaml:"remediation_attempts"`
}

// Load reads a YAML config file, applies defaults, and validates the result.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	cfg := defaults()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return &cfg, nil
}

// Validate returns an error if required fields are missing for the chosen providers.
func (c *Config) Validate() error {
	if c.Ingest.Kind == "loki" {
		if c.Ingest.URL == "" {
			return fmt.Errorf("ingest.url is required when ingest.kind is %q", c.Ingest.Kind)
		}
		if c.Ingest.Query == "" {
			return fmt.Errorf("ingest.query is required when ingest.kind is %q", c.Ingest.Kind)
		}
	}
	if err := c.Ingest.Auth.validate("ingest.auth"); err != nil {
		return err
	}
	for _, t := range c.Targets {
		if t.LokiAuth == nil {
			continue
		}
		if err := t.LokiAuth.validate(fmt.Sprintf("targets[%s].loki_auth", t.Service)); err != nil {
			return err
		}
	}
	if c.Ingest.Kind == "loki" && c.Ingest.PageLimit < 1 {
		return fmt.Errorf("ingest.page_limit must be at least 1, got %d", c.Ingest.PageLimit)
	}
	if c.Ingest.Delay < 0 || c.Ingest.Lookback < 0 || c.Ingest.MaxCatchup < 0 {
		return fmt.Errorf("ingest.delay, ingest.lookback and ingest.max_catchup must not be negative")
	}
	switch c.State.Kind {
	case "", "memory", "postgres": // "" only when Validate is called on a hand-built Config
	default:
		return fmt.Errorf("state.kind %q is not one of memory, postgres", c.State.Kind)
	}
	if c.Detect.ErrorRateThreshold < 0 || c.Detect.ErrorRateThreshold > 1 {
		return fmt.Errorf("detect.error_rate_threshold must be between 0 and 1, got %g", c.Detect.ErrorRateThreshold)
	}
	if c.SCM.Kind == "github" && (c.SCM.Owner == "" || c.SCM.Repo == "") {
		return fmt.Errorf("scm.owner and scm.repo are required when scm.kind is %q", c.SCM.Kind)
	}
	if c.Pipeline.RemediationAttempts < 1 {
		return fmt.Errorf("pipeline.remediation_attempts must be at least 1, got %d", c.Pipeline.RemediationAttempts)
	}
	return nil
}

func defaults() Config {
	return Config{
		Detect: DetectConfig{
			Window:                 60 * time.Second,
			MinEvents:              5,
			ErrorRateThreshold:     0.5,
			CriticalBurstThreshold: 3,
		},
		Ingest: IngestConfig{
			PollInterval: 5 * time.Second,
			Delay:        2 * time.Second,
			Lookback:     5 * time.Minute,
			MaxCatchup:   time.Hour,
			PageLimit:    1000,
		},
		State: StateConfig{Kind: "memory"},
		LLM: LLMConfig{
			Timeout: 2 * time.Minute,
		},
		Pipeline: PipelineConfig{
			Timeout:             10 * time.Minute,
			RemediationAttempts: 2,
		},
		Resilience: resilience.DefaultConfig(),
	}
}

// ParseRepoURL extracts owner and repo from a GitHub HTTPS URL.
// Accepts https://github.com/owner/repo and https://github.com/owner/repo.git.
func ParseRepoURL(rawURL string) (owner, repo string, err error) {
	rawURL = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rawURL), ".git"))
	const prefix = "https://github.com/"
	if !strings.HasPrefix(rawURL, prefix) {
		return "", "", fmt.Errorf("unsupported repo URL %q: must start with %s", rawURL, prefix)
	}
	parts := strings.SplitN(strings.TrimPrefix(rawURL, prefix), "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid repo URL %q: expected https://github.com/owner/repo", rawURL)
	}
	return parts[0], parts[1], nil
}
