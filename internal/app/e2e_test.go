package app_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/app"
)

type e2eEnv struct {
	llm    *fakeAnthropic
	github *fakeGitHub
	cancel context.CancelFunc
	done   chan error
}

// startE2E runs app.Run against fake Loki, Anthropic and GitHub servers.
func startE2E(t *testing.T, patches ...patchReply) *e2eEnv {
	t.Helper()
	loki := httptest.NewServer(&fakeLoki{})
	llm := &fakeAnthropic{patches: patches}
	llmSrv := httptest.NewServer(llm)
	gh := newFakeGitHub()
	ghSrv := httptest.NewServer(gh)
	t.Cleanup(func() { loki.Close(); llmSrv.Close(); ghSrv.Close() })

	t.Setenv("TAILFIX_ANTHROPIC_API_KEY", "test-key")
	t.Setenv("TAILFIX_GITHUB_TOKEN", "test-token")
	cfgPath := writeConfig(t, fmt.Sprintf(`
ingest:
  kind: loki
  url: %s
  query: '{service="user-service"}'
  poll_interval: 50ms
detect:
  min_events: 3
llm:
  kind: anthropic
  base_url: %s
scm:
  kind: github
  owner: o
  repo: r
  base_branch: main
  base_url: %s
resilience:
  rate_limiter:
    enabled: false
`, loki.URL, llmSrv.URL, ghSrv.URL))

	ctx, cancel := context.WithCancel(context.Background())
	env := &e2eEnv{llm: llm, github: gh, cancel: cancel, done: make(chan error, 1)}
	go func() { env.done <- app.Run(ctx, cfgPath) }()
	return env
}

func (e *e2eEnv) stop(t *testing.T) {
	t.Helper()
	e.cancel()
	select {
	case err := <-e.done:
		assert.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("app.Run did not return after cancellation")
	}
}

func (e *e2eEnv) waitForPR(t *testing.T) {
	t.Helper()
	select {
	case <-e.github.prOpened:
	case <-time.After(5 * time.Second):
		t.Fatal("no draft PR was opened")
	}
}

const (
	validOld = "return user.getName();"
	validNew = "return user == null ? null : user.getName();"
)

func TestE2EOpensDraftPRForExistingFile(t *testing.T) {
	env := startE2E(t, editsReply(validOld, validNew))
	env.waitForPR(t)
	env.stop(t)

	treeCalls, tree, prs := env.github.snapshot()
	assert.Equal(t, 1, treeCalls)
	require.Len(t, tree, 1)
	assert.Equal(t, e2eFilePath, tree[0]["path"])
	assert.Equal(t, "class UserService {\n  String name(User user) {\n    "+validNew+"\n  }\n}\n", tree[0]["content"])
	require.Len(t, prs, 1)
	assert.Equal(t, true, prs[0]["draft"])
}

func TestE2ERepairsInvalidEditThenOpensPR(t *testing.T) {
	env := startE2E(t, editsReply("does not exist", "x"), editsReply(validOld, validNew))
	env.waitForPR(t)
	env.stop(t)

	assert.Equal(t, 2, env.llm.callCount("Patch"))
	_, _, prs := env.github.snapshot()
	assert.Len(t, prs, 1)
}

func TestE2ETruncatedTwiceOpensNoPR(t *testing.T) {
	env := startE2E(t, patchReply{truncated: true})
	require.Eventually(t, func() bool { return env.llm.callCount("Patch") == 2 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	env.stop(t)

	treeCalls, _, prs := env.github.snapshot()
	assert.Zero(t, treeCalls)
	assert.Empty(t, prs)
	assert.Equal(t, 2, env.llm.callCount("Patch"))
}
