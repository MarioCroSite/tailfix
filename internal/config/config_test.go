package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/config"
	"github.com/MarioCroSite/tailfix/internal/resilience"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadValid(t *testing.T) {
	cfg, err := config.Load("testdata/valid.yaml")
	require.NoError(t, err)

	assert.Equal(t, "loki", cfg.Ingest.Kind)
	assert.Equal(t, "http://localhost:3100", cfg.Ingest.URL)
	assert.Equal(t, 10*time.Second, cfg.Ingest.PollInterval)

	assert.Equal(t, 30*time.Second, cfg.Detect.Window)
	assert.Equal(t, 2, cfg.Detect.MinOccurrences)

	assert.Equal(t, "anthropic", cfg.LLM.Kind)
	assert.Equal(t, "claude-sonnet-4-6", cfg.LLM.Model)

	assert.Equal(t, "github", cfg.SCM.Kind)
	assert.Equal(t, "myorg", cfg.SCM.Owner)
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := config.Load("testdata/empty.yaml")
	require.NoError(t, err)

	assert.Equal(t, 5*time.Minute, cfg.Detect.Window)
	assert.Equal(t, 1, cfg.Detect.MinOccurrences)
	assert.Equal(t, 30*time.Second, cfg.Detect.CollectFor)
	assert.Equal(t, "{prefix}/{team}-{signature}-{slug}", cfg.SCM.BranchTemplate)
	assert.Equal(t, "bug", cfg.SCM.BranchPrefix)
	assert.Equal(t, "TAILFIX", cfg.SCM.Team)
	assert.Equal(t, "tailfix", cfg.SCM.Label)
	assert.Equal(t, "tailfix:ignore", cfg.SCM.IgnoreLabel)
	assert.True(t, cfg.CI.Enabled)
	assert.Equal(t, time.Minute, cfg.CI.PollInterval)
	assert.Equal(t, 30*time.Minute, cfg.CI.StartTimeout)
	assert.Equal(t, 6*time.Hour, cfg.CI.MaxWatch)
	assert.Equal(t, 3, cfg.CI.MaxAttempts)
	assert.Equal(t, 5*time.Second, cfg.Ingest.PollInterval)
	assert.Equal(t, resilience.DefaultConfig(), cfg.Resilience)
	assert.Equal(t, 5*time.Minute, cfg.LLM.Timeout)
	assert.Equal(t, 15*time.Minute, cfg.Pipeline.Timeout)
	assert.Equal(t, 2, cfg.Pipeline.RemediationAttempts)
	assert.Equal(t, 10, cfg.Pipeline.MaxRunsPerHour)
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

func TestValidateMaxRunsPerHour(t *testing.T) {
	_, err := config.Load(writeConfig(t, `
pipeline:
  max_runs_per_hour: -1
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pipeline.max_runs_per_hour")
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
		{"https://github.com/org/my-repo/", "org", "my-repo", false},
		{"https://github.com/org/my-repo.git/", "org", "my-repo", false},
		{"https://github.com/org/my-repo/tree/main", "", "", true},
		{"https://gitlab.com/org/my-repo", "", "", true},
		{"not-a-url", "", "", true},
		{"https://github.com/onlyowner", "", "", true},
		{"https://github.com/", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			owner, repo, err := config.ParseRepoURL(tt.url, "")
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

func TestValidatePassesForNonLokiIngest(t *testing.T) {
	cfg := &config.Config{
		Ingest:   config.IngestConfig{Kind: "nop"},
		Detect:   config.DetectConfig{MinOccurrences: 1},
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

func TestLoadRejectsRemovedDetectKeys(t *testing.T) {
	for _, key := range []string{"min_events", "error_rate_threshold", "critical_burst_threshold"} {
		_, err := config.Load(writeConfig(t, "detect:\n  "+key+": 1\n"))
		require.Error(t, err, key)
		assert.Contains(t, err.Error(), key)
	}
}

func TestNamingForInheritsAndOverrides(t *testing.T) {
	cfg, err := config.Load(writeConfig(t, `
scm:
  team: ACME
targets:
  - service: payment-api
    repo_url: https://github.com/acme/payments
    team: PAY
    branch_prefix: fix
`))
	require.NoError(t, err)
	n := cfg.NamingFor("payment-api")
	assert.Equal(t, "PAY", n.Team)
	assert.Equal(t, "fix", n.Prefix)
	assert.Equal(t, "{prefix}/{team}-{signature}-{slug}", n.Template.String())
	assert.Equal(t, "tailfix", n.Label)
	assert.Equal(t, "tailfix:ignore", n.IgnoreLabel)

	other := cfg.NamingFor("other")
	assert.Equal(t, "ACME", other.Team)
	assert.Equal(t, "bug", other.Prefix)
}

func TestValidateNaming(t *testing.T) {
	cases := map[string]string{
		"scm template without signature": "scm:\n  branch_template: \"bug/{team}\"\n",
		"target unknown variable":        "targets:\n  - service: s\n    repo_url: https://github.com/o/r\n    branch_template: \"x/{ticket}-{signature}\"\n",
		"target lowercase team":          "targets:\n  - service: s\n    repo_url: https://github.com/o/r\n    team: pay\n",
		"scm team with space":            "scm:\n  team: \"TEAM 1\"\n",
		"invalid rendered ref":           "scm:\n  branch_prefix: \"bad prefix\"\n",
	}
	for name, yaml := range cases {
		_, err := config.Load(writeConfig(t, yaml))
		assert.Error(t, err, name)
	}
}

func TestMinOccurrencesFor(t *testing.T) {
	cfg, err := config.Load(writeConfig(t, `
targets:
  - service: noisy
    repo_url: https://github.com/o/r
    min_occurrences: 3
`))
	require.NoError(t, err)
	assert.Equal(t, 3, cfg.MinOccurrencesFor("noisy"))
	assert.Equal(t, 1, cfg.MinOccurrencesFor("other"))

	_, err = config.Load(writeConfig(t, "detect:\n  min_occurrences: 0\n"))
	assert.Error(t, err)
}

func TestValidateCI(t *testing.T) {
	for name, yaml := range map[string]string{
		"zero attempts":            "ci:\n  max_attempts: 0\n",
		"zero poll":                "ci:\n  poll_interval: 0s\n",
		"watch shorter than start": "ci:\n  max_watch: 10m\n  start_timeout: 30m\n",
	} {
		_, err := config.Load(writeConfig(t, yaml))
		assert.Error(t, err, name)
	}
	cfg, err := config.Load(writeConfig(t, "ci:\n  enabled: false\n"))
	require.NoError(t, err)
	assert.False(t, cfg.CI.Enabled)
}

func TestParseRepoURLEnterprise(t *testing.T) {
	cases := []struct {
		url, base string
		ok        bool
	}{
		{"https://ghe.acme.com/org/r.git", "https://ghe.acme.com/api/v3", true},
		{"https://acme.ghe.com/org/r", "https://api.acme.ghe.com", true},
		{"https://github.com/org/r", "https://ghe.acme.com/api/v3", true},
		{"https://other.com/org/r", "https://ghe.acme.com/api/v3", false},
	}
	for _, tc := range cases {
		owner, repo, err := config.ParseRepoURL(tc.url, tc.base)
		if !tc.ok {
			assert.Error(t, err, tc.url)
			continue
		}
		require.NoError(t, err, tc.url)
		assert.Equal(t, "org/r", owner+"/"+repo)
	}
}

func TestTargetQueryNeedsALokiURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	yaml := "targets:\n  - service: a\n    repo_url: https://github.com/o/r\n    loki_query: '{app=\"a\"}'\n"
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	_, err := config.Load(path)
	assert.ErrorContains(t, err, "targets[a].loki_url")
}
