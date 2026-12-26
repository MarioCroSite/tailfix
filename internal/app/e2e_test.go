package app_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/app"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type e2eEnv struct {
	loki   *fakeLoki
	llm    *fakeAnthropic
	github *fakeGitHub
	cancel context.CancelFunc
	done   chan error
}

// startE2E runs app.Run against fake Loki, Anthropic and GitHub servers, with
// one burst of the UserService NPE queued.
func startE2E(t *testing.T, patches ...patchReply) *e2eEnv {
	t.Helper()
	return startE2EWith(t, &fakeAnthropic{patches: patches})
}

func startE2EWith(t *testing.T, llm *fakeAnthropic) *e2eEnv {
	t.Helper()
	return startE2EConfig(t, llm, newFakeGitHub(), "ci:\n  enabled: false\n")
}

// startE2EConfig is startE2EWith with a prepared fake GitHub and extra YAML.
func startE2EConfig(t *testing.T, llm *fakeAnthropic, gh *fakeGitHub, extraYAML string) *e2eEnv {
	t.Helper()
	lokiFake := &fakeLoki{}
	lokiFake.queue(e2eStackTrace, 5)
	loki := httptest.NewServer(lokiFake)
	llmSrv := httptest.NewServer(llm)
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
  delay: 0s
detect:
  min_occurrences: 1
  collect_for: 0s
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
`, loki.URL, llmSrv.URL, ghSrv.URL)+extraYAML)

	ctx, cancel := context.WithCancel(context.Background())
	env := &e2eEnv{loki: lokiFake, llm: llm, github: gh, cancel: cancel, done: make(chan error, 1)}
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
	case <-time.After(8 * time.Second):
		t.Fatal("no draft PR was opened")
	}
}

func (e *e2eEnv) waitForIssue(t *testing.T) {
	t.Helper()
	select {
	case <-e.github.issueOpened:
	case <-time.After(8 * time.Second):
		t.Fatal("no issue was opened")
	}
}

// settle gives the dispatcher a few ticks to act on newly queued events.
func settle() { time.Sleep(3 * time.Second) }

var markerRe = regexp.MustCompile(`<!-- tailfix:signature=[0-9a-f]{16} -->$`)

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
	env.waitForIssue(t)
	env.stop(t)

	treeCalls, _, prs := env.github.snapshot()
	assert.Zero(t, treeCalls)
	assert.Empty(t, prs)
	assert.Equal(t, 2, env.llm.callCount("Patch"))
	issues := env.github.issues()
	require.Len(t, issues, 1)
	assert.Contains(t, issues[0].title, "No valid fix found: ")
}

func TestE2ETwoDistinctErrorsTwoPRs(t *testing.T) {
	env := startE2E(t)
	env.loki.queue(e2eOrderTrace, 1)
	env.waitForPR(t)
	env.waitForPR(t)
	env.stop(t)

	_, _, prs := env.github.snapshot()
	require.Len(t, prs, 2)
	heads := []string{prs[0]["head"].(string), prs[1]["head"].(string)}
	assert.ElementsMatch(t, []bool{true, true}, []bool{
		regexp.MustCompile(`^bug/TAILFIX-[0-9a-f]{6}-nullpointer-userservice-getuser$`).MatchString(heads[0]) ||
			regexp.MustCompile(`^bug/TAILFIX-[0-9a-f]{6}-nullpointer-userservice-getuser$`).MatchString(heads[1]),
		regexp.MustCompile(`^bug/TAILFIX-[0-9a-f]{6}-nullpointer-orderservice-place$`).MatchString(heads[0]) ||
			regexp.MustCompile(`^bug/TAILFIX-[0-9a-f]{6}-nullpointer-orderservice-place$`).MatchString(heads[1]),
	}, "%v", heads)
	for _, pr := range prs {
		assert.Contains(t, pr["labels"], "tailfix")
		assert.Regexp(t, markerRe, pr["body"])
		assert.Regexp(t, `^\[TAILFIX-[0-9a-f]{6}\] fix: `, pr["title"])
	}
}

func TestE2ERecurrenceWhileOpenSkipsLLM(t *testing.T) {
	env := startE2E(t)
	env.waitForPR(t)
	triage := env.llm.callCount("TriageResult")

	env.loki.queue(e2eStackTrace, 3)
	settle()
	env.stop(t)

	assert.Equal(t, triage, env.llm.callCount("TriageResult"), "an open PR means no new LLM run")
	_, _, prs := env.github.snapshot()
	assert.Len(t, prs, 1)
}

func TestE2EAfterMergeOpensSecondPR(t *testing.T) {
	env := startE2E(t)
	env.waitForPR(t)
	_, _, prs := env.github.snapshot()
	require.Len(t, prs, 1)
	first := prs[0]["head"].(string)
	env.github.markMerged(1)

	env.loki.queue(e2eStackTrace, 1)
	env.waitForPR(t)
	env.stop(t)

	_, _, prs = env.github.snapshot()
	require.Len(t, prs, 2)
	assert.Equal(t, first+"-2", prs[1]["head"])
	short := strings.TrimPrefix(first, "bug/TAILFIX-")[:6]
	assert.True(t, strings.HasPrefix(prs[1]["body"].(string), "This error (TAILFIX-"+short+") occurred again after #1 was merged."), prs[1]["body"])
}

func TestE2ENotActionableOpensIssue(t *testing.T) {
	env := startE2EWith(t, &fakeAnthropic{notActionable: true})
	env.waitForIssue(t)
	env.loki.queue(e2eStackTrace, 2)
	settle()
	env.stop(t)

	issues := env.github.issues()
	require.Len(t, issues, 1, "an open issue dedups like an open PR")
	assert.Regexp(t, `^\[TAILFIX-[0-9a-f]{6}\] Not a code fix: `, issues[0].title)
	assert.Contains(t, issues[0].labels, "tailfix")
	assert.Regexp(t, markerRe, issues[0].body)
	_, _, prs := env.github.snapshot()
	assert.Empty(t, prs)
}

const ciLog = "Run mvn test\n[ERROR] Tests run: 3, Failures: 1\nFAIL UserServiceTest.name_returnsUnknownForNull\n" +
	"org.opentest4j.AssertionFailedError: expected: <unknown> but was: <null>\n" +
	"\tat com.example.UserService.name(UserService.java:3)\n"

const ciYAML = "ci:\n  enabled: true\n  poll_interval: 1s\n"

func TestE2ECIFailureFixedThenPassed(t *testing.T) {
	gh := newFakeGitHub()
	// The PR commit is c2 (tree t1, commit c2); the CI fix commit is c4.
	gh.setChecks("c2", actionsRun(88, "failure"))
	gh.jobLogs["88"] = ciLog
	gh.setChecks("c4", actionsRun(89, "success"))
	env := startE2EConfig(t, &fakeAnthropic{}, gh, ciYAML)
	env.waitForPR(t)

	require.Eventually(t, func() bool {
		_, _, bodies := gh.ciState()
		return len(bodies) == 1 && strings.Contains(bodies[0], "## CI fixes by tailfix")
	}, 15*time.Second, 100*time.Millisecond)
	env.stop(t)

	comments, pushes, bodies := gh.ciState()
	assert.Empty(t, comments)
	require.Len(t, pushes, 1)
	assert.True(t, strings.HasPrefix(pushes[0], "fix(ci): tailfix attempt 1/3 — "), pushes[0])
	assert.Regexp(t, markerRe, bodies[0], "the marker stays last")
	content, _ := gh.fileAt("c4", e2eFilePath)
	assert.Contains(t, content, `return user == null ? "unknown" : user.getName();`)
}

func TestE2ECIGiveUpComments(t *testing.T) {
	gh := newFakeGitHub()
	for i := 1; i <= 20; i++ {
		gh.setChecks("c"+strconv.Itoa(i), actionsRun(88, "failure"))
	}
	gh.jobLogs["88"] = ciLog
	env := startE2EConfig(t, &fakeAnthropic{}, gh, ciYAML)
	env.waitForPR(t)

	require.Eventually(t, func() bool {
		comments, _, _ := gh.ciState()
		return len(comments) == 1
	}, 20*time.Second, 100*time.Millisecond)
	settle()
	env.stop(t)

	comments, pushes, _ := gh.ciState()
	require.Len(t, comments, 1, "one comment, then tailfix stops")
	assert.Contains(t, comments[0], "tailfix could not get CI green on this PR")
	assert.LessOrEqual(t, len(pushes), 3)
}
