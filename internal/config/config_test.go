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
	assert.Equal(t, 2*time.Second, cfg.Ingest.Delay)
	assert.Equal(t, 5*time.Minute, cfg.Ingest.Lookback)
	assert.Equal(t, time.Hour, cfg.Ingest.MaxCatchup)
	assert.Equal(t, 1000, cfg.Ingest.PageLimit)
	assert.Equal(t, "memory", cfg.State.Kind)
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

func TestLoadRejectsUnknownKeys(t *testing.T) {
	_, err := config.Load(writeConfig(t, `
ingest:
  kind: nop
  bogus: 1
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")
}

func TestValidateLokiAuth(t *testing.T) {
	cases := []struct {
		name    string
		auth    string
		wantErr string
	}{
		{"none", "{kind: none}", ""},
		{"empty", "{kind: \"\"}", ""},
		{"bearer", "{kind: bearer}", ""},
		{"basic with username", "{kind: basic, username: u}", ""},
		{"basic without username", "{kind: basic}", "username"},
		{"unknown kind", "{kind: ftp}", "ftp"},
	}
	for _, tc := range cases {
		t.Run("ingest/"+tc.name, func(t *testing.T) {
			_, err := config.Load(writeConfig(t, `
ingest:
  kind: loki
  url: http://loki:3100
  query: '{app="x"}'
  auth: `+tc.auth+`
`))
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
		t.Run("target/"+tc.name, func(t *testing.T) {
			_, err := config.Load(writeConfig(t, `
targets:
  - service: svc
    repo_url: https://github.com/o/r
    loki_url: http://loki-eu:3100
    loki_query: '{app="svc"}'
    loki_auth: `+tc.auth+`
`))
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestValidateStateKind(t *testing.T) {
	_, err := config.Load(writeConfig(t, "state:\n  kind: redis\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "state.kind")

	cfg, err := config.Load(writeConfig(t, "state:\n  kind: postgres\n"))
	require.NoError(t, err)
	assert.Equal(t, "postgres", cfg.State.Kind)
}

func TestValidateIngestLimits(t *testing.T) {
	_, err := config.Load(writeConfig(t, "ingest:\n  kind: loki\n  url: http://loki:3100\n  query: '{app=\"x\"}'\n  page_limit: 0\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ingest.page_limit")

	_, err = config.Load(writeConfig(t, "ingest:\n  lookback: -1s\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ingest.lookback")
}

func TestSecretEnvName(t *testing.T) {
	cases := []struct {
		auth config.LokiAuthConfig
		want string
	}{
		{config.LokiAuthConfig{Kind: "basic"}, "TAILFIX_LOKI_PASSWORD"},
		{config.LokiAuthConfig{Kind: "bearer"}, "TAILFIX_LOKI_TOKEN"},
		{config.LokiAuthConfig{Kind: "basic", SecretEnv: "EU_LOKI_PW"}, "EU_LOKI_PW"},
		{config.LokiAuthConfig{Kind: "none"}, ""},
		{config.LokiAuthConfig{}, ""},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, tc.auth.SecretEnvName(), "%+v", tc.auth)
	}
}
