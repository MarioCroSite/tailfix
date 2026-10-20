package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/app"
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
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status": "success",
			"data":   map[string]interface{}{"resultType": "streams", "result": []interface{}{}},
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
