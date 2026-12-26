package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/app"
	"github.com/MarioCroSite/tailfix/internal/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

const minimalConfig = `
llm:
  kind: stub
scm:
  kind: nop
`

func TestRunCancelsCleanly(t *testing.T) {
	cfgPath := writeConfig(t, minimalConfig)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx, cfgPath) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after ctx cancellation")
	}
}

func TestRunUnknownLLMKind(t *testing.T) {
	cfgPath := writeConfig(t, `
llm:
  kind: unknown-provider
scm:
  kind: nop
`)
	err := app.Run(context.Background(), cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported llm.kind")
}

func TestRunUnknownSCMKind(t *testing.T) {
	cfgPath := writeConfig(t, `
llm:
  kind: stub
scm:
  kind: bitbucket
`)
	err := app.Run(context.Background(), cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported scm.kind")
}

func TestRunUnknownIngestKind(t *testing.T) {
	cfgPath := writeConfig(t, `
llm:
  kind: stub
scm:
  kind: nop
ingest:
  kind: kafka
`)
	err := app.Run(context.Background(), cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported ingest.kind")
}

func TestRunMissingConfigFile(t *testing.T) {
	err := app.Run(context.Background(), "/nonexistent/path/config.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "load config")
}

func TestRunEmptyKindsUsesDefaults(t *testing.T) {
	cfgPath := writeConfig(t, `{}`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx, cfgPath) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after ctx cancellation")
	}
}

func TestRunAnthropicRequiresAPIKey(t *testing.T) {
	t.Setenv("TAILFIX_ANTHROPIC_API_KEY", "")
	cfgPath := writeConfig(t, `
llm:
  kind: anthropic
scm:
  kind: nop
`)
	err := app.Run(context.Background(), cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "anthropic provider")
}

func TestRunGitHubRequiresToken(t *testing.T) {
	t.Setenv("TAILFIX_GITHUB_TOKEN", "")
	cfgPath := writeConfig(t, `
llm:
  kind: stub
scm:
  kind: github
  owner: owner
  repo: repo
`)
	err := app.Run(context.Background(), cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "github adapter")
}

func TestRunTargetsRequiresToken(t *testing.T) {
	t.Setenv("TAILFIX_GITHUB_TOKEN", "")
	cfgPath := writeConfig(t, `
llm:
  kind: stub
targets:
  - service: my-app
    repo_url: https://github.com/o/r.git
`)
	err := app.Run(context.Background(), cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "github adapter for service")
}

func TestRunTargetsInvalidRepoURL(t *testing.T) {
	cfgPath := writeConfig(t, `
llm:
  kind: stub
targets:
  - service: my-app
    repo_url: not-a-github-url
`)
	err := app.Run(context.Background(), cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse repo_url")
}

func TestRunLokiKindWiresUp(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"resultType": "streams", "result": []any{}},
		})
	}))
	defer ts.Close()

	cfgPath := writeConfig(t, fmt.Sprintf(`
ingest:
  kind: loki
  url: %s
  query: '{service="test"}'
  poll_interval: 50ms
llm:
  kind: stub
scm:
  kind: nop
`, ts.URL))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	err := app.Run(ctx, cfgPath)
	assert.NoError(t, err)
}

func TestRunSecretBothSetFails(t *testing.T) {
	t.Setenv("TAILFIX_ANTHROPIC_API_KEY", "sk-test")
	t.Setenv("TAILFIX_ANTHROPIC_API_KEY_FILE", "/run/secrets/anthropic")
	cfgPath := writeConfig(t, `
llm:
  kind: anthropic
scm:
  kind: nop
`)
	// A bounded ctx keeps the test from hanging if Run starts instead of failing.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := app.Run(ctx, cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TAILFIX_ANTHROPIC_API_KEY_FILE")
}

func TestRunLokiBasicAuthRequiresSecret(t *testing.T) {
	t.Setenv("TAILFIX_LOKI_PASSWORD", "")
	cfgPath := writeConfig(t, `
ingest:
  kind: loki
  url: http://127.0.0.1:1
  query: '{app="x"}'
  auth: {kind: basic, username: u}
llm:
  kind: stub
scm:
  kind: nop
`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := app.Run(ctx, cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TAILFIX_LOKI_PASSWORD")
}

func TestRunTargetLokiAuthCustomSecretEnv(t *testing.T) {
	t.Setenv("TAILFIX_GITHUB_TOKEN", "test-token")
	cfgPath := writeConfig(t, `
llm:
  kind: stub
scm:
  kind: nop
targets:
  - service: svc
    repo_url: https://github.com/o/r
    loki_url: http://127.0.0.1:1
    loki_query: '{app="svc"}'
    loki_auth: {kind: bearer, secret_env: EU_LOKI_TOKEN}
`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := app.Run(ctx, cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "EU_LOKI_TOKEN")
}

func TestRunPostgresStateRequiresDatabaseURL(t *testing.T) {
	t.Setenv("TAILFIX_DATABASE_URL", "")
	cfgPath := writeConfig(t, minimalConfig+"state:\n  kind: postgres\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := app.Run(ctx, cfgPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TAILFIX_DATABASE_URL")
}

func TestRunPostgresStateUnreachableFailsFast(t *testing.T) {
	t.Setenv("TAILFIX_DATABASE_URL", "postgres://u:p@127.0.0.1:1/x?connect_timeout=1")
	cfgPath := writeConfig(t, minimalConfig+"state:\n  kind: postgres\n")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()
	err := app.Run(ctx, cfgPath)
	require.Error(t, err)
	assert.Less(t, time.Since(started), 5*time.Second)
	assert.NotContains(t, err.Error(), "u:p@")
}

// scriptedLoki serves whatever entries the test has queued, once each.
type scriptedLoki struct {
	mu      sync.Mutex
	pending [][]string
}

func (s *scriptedLoki) queue(level string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range n {
		ts := strconv.FormatInt(time.Now().Add(-time.Minute).UnixNano()+int64(len(s.pending)), 10)
		s.pending = append(s.pending, []string{ts, fmt.Sprintf(`{"level":%q,"msg":"event %d"}`, level, i)})
	}
}

func (s *scriptedLoki) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	values := s.pending
	s.pending = nil
	s.mu.Unlock()
	result := []any{}
	if len(values) > 0 {
		result = append(result, map[string]any{"stream": map[string]string{"service": "user-service"}, "values": values})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": "streams", "result": result},
	})
}

func TestNonErrorEventsDoNotReachDetector(t *testing.T) {
	lokiFake := &scriptedLoki{}
	lokiSrv := httptest.NewServer(lokiFake)
	llm := &fakeAnthropic{patches: []patchReply{editsReply("x", "y")}}
	llmSrv := httptest.NewServer(llm)
	t.Cleanup(func() { lokiSrv.Close(); llmSrv.Close() })
	t.Setenv("TAILFIX_ANTHROPIC_API_KEY", "test-key")

	cfgPath := writeConfig(t, fmt.Sprintf(`
ingest:
  kind: loki
  url: %s
  query: '{service="user-service"}'
  poll_interval: 20ms
  delay: 0s
detect:
  min_occurrences: 1
  collect_for: 0s
llm:
  kind: anthropic
  base_url: %s
scm:
  kind: nop
`, lokiSrv.URL, llmSrv.URL))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx, cfgPath) }()
	t.Cleanup(func() { cancel(); <-done })

	lokiFake.queue("info", 10)
	time.Sleep(300 * time.Millisecond)
	assert.Zero(t, llm.callCount("TriageResult"), "info events must not trigger a pipeline")

	lokiFake.queue("error", 5)
	require.Eventually(t, func() bool { return llm.callCount("TriageResult") >= 1 }, 3*time.Second, 10*time.Millisecond)
}

func TestComposeConfigExcludesTailfix(t *testing.T) {
	cfg, err := config.Load("../../docker/tailfix/config.yaml")
	require.NoError(t, err)
	assert.Contains(t, cfg.Ingest.Query, `service!~"tailfix|loki|promtail|grafana|postgres"`)
	assert.Equal(t, "postgres", cfg.State.Kind)
}
