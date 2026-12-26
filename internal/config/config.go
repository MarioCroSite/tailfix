// Package config loads and validates the YAML config and reads secrets.
package config

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/MarioCroSite/tailfix/internal/branchname"
	"github.com/MarioCroSite/tailfix/internal/resilience"

	"gopkg.in/yaml.v3"
)

// Config is the whole config file.
type Config struct {
	Ingest     IngestConfig      `yaml:"ingest"`
	Detect     DetectConfig      `yaml:"detect"`
	LLM        LLMConfig         `yaml:"llm"`
	SCM        SCMConfig         `yaml:"scm"`
	Targets    []TargetConfig    `yaml:"targets"`
	Pipeline   PipelineConfig    `yaml:"pipeline"`
	Resilience resilience.Config `yaml:"resilience"`
	State      StateConfig       `yaml:"state"`
	CI         CIConfig          `yaml:"ci"`
}

// CIConfig controls watching GitHub CI on tailfix's draft PRs.
type CIConfig struct {
	Enabled      bool          `yaml:"enabled"`
	PollInterval time.Duration `yaml:"poll_interval"`
	StartTimeout time.Duration `yaml:"start_timeout"` // no check run by then → comment and stop
	MaxWatch     time.Duration `yaml:"max_watch"`     // a watch never runs longer
	MaxAttempts  int           `yaml:"max_attempts"`  // CI fix commits per PR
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

// IngestConfig says where logs are read.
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

// DetectConfig says when repeated errors become an incident.
type DetectConfig struct {
	Window         time.Duration `yaml:"window"`          // per-signature sliding window
	MinOccurrences int           `yaml:"min_occurrences"` // occurrences within window before an incident fires
	CollectFor     time.Duration `yaml:"collect_for"`     // wait after the threshold to gather more events
}

// LLMConfig selects the language model.
type LLMConfig struct {
	Kind    string        `yaml:"kind"`
	Model   string        `yaml:"model"`
	BaseURL string        `yaml:"base_url"` // empty = provider default
	Timeout time.Duration `yaml:"timeout"`  // per LLM call, including the resilience per-attempt timeout
}

// SCMConfig selects the default repository and how branches and items are named.
type SCMConfig struct {
	Kind       string `yaml:"kind"`
	Owner      string `yaml:"owner"`
	Repo       string `yaml:"repo"`
	BaseBranch string `yaml:"base_branch"`
	BaseURL    string `yaml:"base_url"` // empty = https://api.github.com; set for GitHub Enterprise

	BranchTemplate string `yaml:"branch_template"`
	BranchPrefix   string `yaml:"branch_prefix"`
	Team           string `yaml:"team"`
	Label          string `yaml:"label"`        // marks every tailfix PR and issue
	IgnoreLabel    string `yaml:"ignore_label"` // on any item of a signature, silences it
}

// TargetConfig maps a service to its own repository and, optionally, its own logs.
type TargetConfig struct {
	Service    string `yaml:"service"`
	RepoURL    string `yaml:"repo_url"`
	BaseBranch string `yaml:"base_branch"`
	LokiURL    string `yaml:"loki_url"`
	LokiQuery  string `yaml:"loki_query"`
	// LokiAuth overrides ingest.auth for this target's loki_url; nil inherits it.
	LokiAuth *LokiAuthConfig `yaml:"loki_auth"`

	// Naming and detection overrides; empty/zero inherits scm.* and detect.*.
	Team           string `yaml:"team"`
	BranchPrefix   string `yaml:"branch_prefix"`
	BranchTemplate string `yaml:"branch_template"`
	MinOccurrences int    `yaml:"min_occurrences"`
}

// Naming is the resolved branch/label configuration for one service.
type Naming struct {
	Template    branchname.Template
	Prefix      string
	Team        string
	Label       string
	IgnoreLabel string
}

func (c *Config) target(service string) *TargetConfig {
	for i := range c.Targets {
		if c.Targets[i].Service == service {
			return &c.Targets[i]
		}
	}
	return nil
}

// NamingFor resolves naming for service: target fields override scm.*.
// Load has already validated every template, so parsing cannot fail here.
func (c *Config) NamingFor(service string) Naming {
	tmpl, prefix, team := c.SCM.BranchTemplate, c.SCM.BranchPrefix, c.SCM.Team
	if t := c.target(service); t != nil {
		if t.BranchTemplate != "" {
			tmpl = t.BranchTemplate
		}
		if t.BranchPrefix != "" {
			prefix = t.BranchPrefix
		}
		if t.Team != "" {
			team = t.Team
		}
	}
	parsed, _ := branchname.Parse(tmpl)
	return Naming{Template: parsed, Prefix: prefix, Team: team, Label: c.SCM.Label, IgnoreLabel: c.SCM.IgnoreLabel}
}

// MinOccurrencesFor returns the detection threshold for service.
func (c *Config) MinOccurrencesFor(service string) int {
	if t := c.target(service); t != nil && t.MinOccurrences > 0 {
		return t.MinOccurrences
	}
	return c.Detect.MinOccurrences
}

// validateNaming parses every template and renders a sample, so a bad
// template or team fails at startup rather than when the first PR opens.
func (c *Config) validateNaming() error {
	services := []string{""}
	for _, t := range c.Targets {
		services = append(services, t.Service)
	}
	for _, svc := range services {
		tmpl, prefix, team := c.SCM.BranchTemplate, c.SCM.BranchPrefix, c.SCM.Team
		field := "scm"
		if t := c.target(svc); svc != "" && t != nil {
			field = fmt.Sprintf("targets[%s]", svc)
			if t.BranchTemplate != "" {
				tmpl = t.BranchTemplate
			}
			if t.BranchPrefix != "" {
				prefix = t.BranchPrefix
			}
			if t.Team != "" {
				team = t.Team
			}
			if t.MinOccurrences < 0 {
				return fmt.Errorf("%s.min_occurrences must not be negative", field)
			}
		}
		parsed, err := branchname.Parse(tmpl)
		if err != nil {
			return fmt.Errorf("%s.branch_template: %w", field, err)
		}
		if err := branchname.ValidateTeam(team); err != nil {
			return fmt.Errorf("%s.team: %w", field, err)
		}
		sample := branchname.Vars{Prefix: prefix, Team: team, Signature: "abc123", Slug: "sample-slug", Service: svc, Date: time.Unix(0, 0)}
		if _, err := parsed.Render(sample, 2); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
	}
	return nil
}

// PipelineConfig bounds a single incident run.
type PipelineConfig struct {
	Timeout             time.Duration `yaml:"timeout"`
	RemediationAttempts int           `yaml:"remediation_attempts"`
	MaxRunsPerHour      int           `yaml:"max_runs_per_hour"` // 0 = unlimited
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
	for _, check := range []func() error{
		c.validateIngest, c.validateState, c.validateCI, c.validateDetect, c.validateSCM, c.validatePipeline,
	} {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validateIngest() error {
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
		if t.LokiQuery != "" && t.LokiURL == "" && c.Ingest.URL == "" {
			return fmt.Errorf("targets[%s].loki_url or ingest.url is required when loki_query is set", t.Service)
		}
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
		return errors.New("ingest.delay, ingest.lookback and ingest.max_catchup must not be negative")
	}
	return nil
}

func (c *Config) validateState() error {
	switch c.State.Kind {
	case "", "memory", "postgres": // "" only when Validate is called on a hand-built Config
		return nil
	default:
		return fmt.Errorf("state.kind %q is not one of memory, postgres", c.State.Kind)
	}
}

func (c *Config) validateCI() error {
	// A zero CI block only occurs on a hand-built Config; Load always sets defaults.
	if c.CI == (CIConfig{}) {
		return nil
	}
	if c.CI.MaxAttempts < 1 {
		return fmt.Errorf("ci.max_attempts must be at least 1, got %d", c.CI.MaxAttempts)
	}
	if c.CI.PollInterval <= 0 {
		return errors.New("ci.poll_interval must be positive")
	}
	if c.CI.MaxWatch < c.CI.StartTimeout {
		return fmt.Errorf("ci.max_watch (%s) must not be shorter than ci.start_timeout (%s)", c.CI.MaxWatch, c.CI.StartTimeout)
	}
	return nil
}

func (c *Config) validateDetect() error {
	if c.Detect.MinOccurrences < 1 {
		return fmt.Errorf("detect.min_occurrences must be at least 1, got %d", c.Detect.MinOccurrences)
	}
	return nil
}

func (c *Config) validateSCM() error {
	if c.SCM.BranchTemplate != "" || c.SCM.Team != "" {
		if err := c.validateNaming(); err != nil {
			return err
		}
	}
	if c.SCM.Kind == "github" && (c.SCM.Owner == "" || c.SCM.Repo == "") {
		return fmt.Errorf("scm.owner and scm.repo are required when scm.kind is %q", c.SCM.Kind)
	}
	return nil
}

func (c *Config) validatePipeline() error {
	if c.Pipeline.RemediationAttempts < 1 {
		return fmt.Errorf("pipeline.remediation_attempts must be at least 1, got %d", c.Pipeline.RemediationAttempts)
	}
	if c.Pipeline.MaxRunsPerHour < 0 {
		return fmt.Errorf("pipeline.max_runs_per_hour must be 0 (unlimited) or more, got %d", c.Pipeline.MaxRunsPerHour)
	}
	return nil
}

func defaults() Config {
	return Config{
		Detect: DetectConfig{
			Window:         5 * time.Minute,
			MinOccurrences: 1,
			CollectFor:     30 * time.Second,
		},
		Ingest: IngestConfig{
			PollInterval: 5 * time.Second,
			Delay:        2 * time.Second,
			Lookback:     5 * time.Minute,
			MaxCatchup:   time.Hour,
			PageLimit:    1000,
		},
		State: StateConfig{Kind: "memory"},
		CI: CIConfig{
			Enabled:      true,
			PollInterval: time.Minute,
			StartTimeout: 30 * time.Minute,
			MaxWatch:     6 * time.Hour,
			MaxAttempts:  3,
		},
		SCM: SCMConfig{
			BranchTemplate: "{prefix}/{team}-{signature}-{slug}",
			BranchPrefix:   "bug",
			Team:           "TAILFIX",
			Label:          "tailfix",
			IgnoreLabel:    "tailfix:ignore",
		},
		LLM: LLMConfig{
			Timeout: 5 * time.Minute,
		},
		Pipeline: PipelineConfig{
			Timeout:             15 * time.Minute,
			RemediationAttempts: 2,
			MaxRunsPerHour:      10,
		},
		Resilience: resilience.DefaultConfig(),
	}
}

// ParseRepoURL extracts owner and repo from an HTTPS repository URL such as
// https://github.com/owner/repo(.git). baseURL is scm.base_url: with GitHub
// Enterprise its host is accepted too, any other host is rejected because
// tailfix would look for the repository on the wrong server.
func ParseRepoURL(rawURL, baseURL string) (owner, repo string, err error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" {
		return "", "", fmt.Errorf("unsupported repo URL %q: must start with https://", rawURL)
	}
	if !knownHost(u.Host, baseURL) {
		return "", "", fmt.Errorf("unsupported repo URL %q: host is neither github.com nor the scm.base_url host", rawURL)
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid repo URL %q: expected https://%s/owner/repo", rawURL, u.Host)
	}
	return parts[0], parts[1], nil
}

func knownHost(host, baseURL string) bool {
	if host == "github.com" {
		return true
	}
	base, err := url.Parse(baseURL)
	if err != nil || base.Host == "" {
		return false
	}
	return host == base.Host || "api."+host == base.Host
}
