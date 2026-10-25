package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/config"
	"tailfix/internal/resilience"
)

func TestLoadValid(t *testing.T) {
	cfg, err := config.Load("testdata/valid.yaml")
	require.NoError(t, err)

	assert.Equal(t, "loki", cfg.Ingest.Kind)
	assert.Equal(t, "http://localhost:3100", cfg.Ingest.URL)
	assert.Equal(t, 10*time.Second, cfg.Ingest.PollInterval)

	assert.Equal(t, 30*time.Second, cfg.Detect.Window)
	assert.Equal(t, 3, cfg.Detect.MinEvents)
	assert.InDelta(t, 0.6, cfg.Detect.ErrorRateThreshold, 0.001)

	assert.Equal(t, "anthropic", cfg.LLM.Kind)
	assert.Equal(t, "claude-sonnet-4-6", cfg.LLM.Model)

	assert.Equal(t, "github", cfg.SCM.Kind)
	assert.Equal(t, "myorg", cfg.SCM.Owner)
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := config.Load("testdata/empty.yaml")
	require.NoError(t, err)

	assert.Equal(t, 60*time.Second, cfg.Detect.Window)
	assert.Equal(t, 5, cfg.Detect.MinEvents)
	assert.InDelta(t, 0.5, cfg.Detect.ErrorRateThreshold, 0.001)
	assert.Equal(t, 3, cfg.Detect.CriticalBurstThreshold)
	assert.Equal(t, 5*time.Second, cfg.Ingest.PollInterval)
	assert.Equal(t, resilience.DefaultConfig(), cfg.Resilience)
	assert.Equal(t, 2*time.Minute, cfg.LLM.Timeout)
	assert.Equal(t, 10*time.Minute, cfg.Pipeline.Timeout)
	assert.Equal(t, 2, cfg.Pipeline.RemediationAttempts)
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

func TestLoadPartialResilienceKeepsDefaults(t *testing.T) {
	cfg, err := config.Load(writeConfig(t, `
resilience:
  retry:
    max_retries: 7
`))
	require.NoError(t, err)
	assert.Equal(t, 7, cfg.Resilience.Retry.MaxRetries)
	assert.True(t, cfg.Resilience.Retry.Enabled)
	assert.Equal(t, resilience.DefaultConfig().CircuitBreaker, cfg.Resilience.CircuitBreaker)
}

func TestValidateGitHubRequiresOwnerAndRepo(t *testing.T) {
	_, err := config.Load(writeConfig(t, `
scm:
  kind: github
  owner: myorg
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scm.owner and scm.repo")
}

func TestValidateRemediationAttempts(t *testing.T) {
	_, err := config.Load(writeConfig(t, `
pipeline:
  remediation_attempts: 0
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pipeline.remediation_attempts")
}

func TestLoadMissingFile(t *testing.T) {
	_, err := config.Load("testdata/nonexistent.yaml")
	assert.Error(t, err)
}

func TestParseRepoURL(t *testing.T) {
	tests := []struct {
		url     string
		owner   string
		repo    string
		wantErr bool
	}{
		{"https://github.com/MarioCroSite/tailfix.git", "MarioCroSite", "tailfix", false},
		{"https://github.com/MarioCroSite/tailfix", "MarioCroSite", "tailfix", false},
		{"https://github.com/org/my-repo.git", "org", "my-repo", false},
		{"not-a-url", "", "", true},
		{"https://github.com/onlyowner", "", "", true},
		{"https://github.com/", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			owner, repo, err := config.ParseRepoURL(tt.url)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.owner, owner)
			assert.Equal(t, tt.repo, repo)
		})
	}
}

func TestLoadConfigWithTargets(t *testing.T) {
	cfg, err := config.Load("testdata/valid.yaml")
	require.NoError(t, err)
	require.Len(t, cfg.Targets, 1)
	assert.Equal(t, "spring-demo", cfg.Targets[0].Service)
	assert.Equal(t, "https://github.com/MarioCroSite/spring-demo.git", cfg.Targets[0].RepoURL)
	assert.Equal(t, "main", cfg.Targets[0].BaseBranch)
}

func TestValidateLokiRequiresURL(t *testing.T) {
	cfg := &config.Config{
		Ingest: config.IngestConfig{Kind: "loki", URL: "", Query: "{app=\"x\"}"},
	}
	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ingest.url")
}

func TestValidateLokiRequiresQuery(t *testing.T) {
	cfg := &config.Config{
		Ingest: config.IngestConfig{Kind: "loki", URL: "http://loki:3100", Query: ""},
	}
	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ingest.query")
}

func TestValidateRejectsInvalidErrorRateThreshold(t *testing.T) {
	cfg := &config.Config{
		Detect: config.DetectConfig{ErrorRateThreshold: 1.5},
	}
	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "error_rate_threshold")
}

func TestValidatePassesForNonLokiIngest(t *testing.T) {
	cfg := &config.Config{
		Ingest:   config.IngestConfig{Kind: "nop"},
		Detect:   config.DetectConfig{ErrorRateThreshold: 0.5},
		Pipeline: config.PipelineConfig{RemediationAttempts: 2},
	}
	assert.NoError(t, cfg.Validate())
}
