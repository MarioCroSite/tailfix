package config

import (
	"fmt"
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
	Output     OutputConfig      `yaml:"output"`
	Resilience resilience.Config `yaml:"resilience"`
}

type IngestConfig struct {
	Kind         string        `yaml:"kind"`
	URL          string        `yaml:"url"`
	Query        string        `yaml:"query"`
	PollInterval time.Duration `yaml:"poll_interval"`
}

type DetectConfig struct {
	Window                 time.Duration `yaml:"window"`
	MinEvents              int           `yaml:"min_events"`
	ErrorRateThreshold     float64       `yaml:"error_rate_threshold"`
	CriticalBurstThreshold int           `yaml:"critical_burst_threshold"`
}

type LLMConfig struct {
	Kind  string `yaml:"kind"`
	Model string `yaml:"model"`
}

type SCMConfig struct {
	Kind       string `yaml:"kind"`
	Owner      string `yaml:"owner"`
	Repo       string `yaml:"repo"`
	BaseBranch string `yaml:"base_branch"`
}

type TargetConfig struct {
	Service    string `yaml:"service"`
	RepoURL    string `yaml:"repo_url"`
	BaseBranch string `yaml:"base_branch"`
	LokiURL    string `yaml:"loki_url"`
	LokiQuery  string `yaml:"loki_query"`
}

type OutputConfig struct {
	Dir string `yaml:"dir"`
}

// Load reads a YAML config file, applies defaults, and validates the result.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	cfg := defaults()
	if err := yaml.NewDecoder(f).Decode(&cfg); err != nil {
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
	if c.Detect.ErrorRateThreshold < 0 || c.Detect.ErrorRateThreshold > 1 {
		return fmt.Errorf("detect.error_rate_threshold must be between 0 and 1, got %g", c.Detect.ErrorRateThreshold)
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
		},
		Output: OutputConfig{
			Dir: "./out",
		},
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
