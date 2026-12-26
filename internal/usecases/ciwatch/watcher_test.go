package ciwatch_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/patch"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/resilience"
	"github.com/MarioCroSite/tailfix/internal/usecases/ciwatch"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 10, 25, 21, 5, 0, 0, time.UTC)

const marker = "<!-- tailfix:signature=3f9a1c7d20be4e81 -->"

func draft(head string) ports.PRState {
	return ports.PRState{Draft: true, Open: true, HeadSHA: head, BaseRef: "main", Body: "Adds a null check.\n\n" + marker}
}

var (
	failingTest = ports.CheckResult{Name: "build / test", Completed: true, Conclusion: "failure", Actions: true, JobID: 88, RunID: 77}
	greenTest   = ports.CheckResult{Name: "build / test", Completed: true, Conclusion: "success", Actions: true, JobID: 89, RunID: 78}
	pendingTest = ports.CheckResult{Name: "build / test", Completed: false, Actions: true, JobID: 90, RunID: 79}
)

const failingLog = "Run mvn test\nFAIL ATest.a\n\tat com.x.ATest.a(ATest.java:2)\nexpected 1 but was 0\n"

func visitHost(checks map[string][]ports.CheckResult, prs ...ports.PRState) *fakeHost {
	if len(prs) == 0 {
		prs = []ports.PRState{draft("sha1")}
	}
	h := fixHost()
	h.prs = prs
	h.checks = checks
	h.branchHead = map[string]string{"main": "base1"}
	h.logs = map[int64]string{88: failingLog}
	h.prFiles = prFiles
	h.pushSHA = "sha2"
	return h
}

func scriptedFixLLM() *scriptedLLM {
	return newLLM().
		on("CIClassification", map[string]any{"caused_by_change": true, "cause": "ATest.a expects 1 for null"}).
		on("Patch", patchReply(prodPath, "x == null ? 0 : x", "x == null ? 1 : x")).
		on("CISuggestion", map[string]any{"suggestion": "Check what A.f should return for null."})
}

func visit(t *testing.T, host *fakeHost, llm *scriptedLLM, w domain.CIWatch, at time.Time) (domain.CIWatch, error) {
	t.Helper()
	watcher := ciwatch.NewWatcher(host, llm, func(context.Context) (*repomap.Index, error) { return fixIndex, nil },
		ciwatch.Config{MaxAttempts: 3, StartTimeout: 30 * time.Minute, MaxWatch: 6 * time.Hour, LLMAttempts: 2, BaseBranch: "main"},
		func() time.Time { return at }, slog.New(slog.DiscardHandler))
	return watcher.Visit(context.Background(), w)
}

func started() domain.CIWatch {
	w := watchFixture()
	w.StartedAt = t0
	return w
}

func TestVisitPendingWaits(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {pendingTest}})
	got, err := visit(t, host, newLLM(), started(), t0.Add(5*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchWatching, got.State)
	assert.Equal(t, t0.Add(5*time.Minute), got.CheckedAt)
	assert.Empty(t, host.comments)
}

func TestVisitPassedFirstRunNoSection(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {greenTest}})
	got, err := visit(t, host, newLLM(), started(), t0.Add(10*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchPassed, got.State)
	assert.Empty(t, host.bodies)
}

func TestVisitPassedAfterFixAddsSection(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha2": {greenTest}}, draft("sha2"))
	w := started()
	w.LastSHA, w.Attempts = "sha2", 1
	w.History = []domain.CIAttempt{{Attempt: 1, FailedCheck: "build / test", Cause: "ATest.a expects 1 for null", Change: "return 1 for null", Commit: "sha2abcdef"}}
	got, err := visit(t, host, newLLM(), w, t0.Add(30*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchPassed, got.State)
	require.Len(t, host.bodies, 1)
	body := host.bodies[0]
	assert.True(t, strings.HasSuffix(body, marker), "marker stays last")
	assert.Contains(t, body, "## CI fixes by tailfix")
	assert.Contains(t, body, "Attempt 1 (sha2abc)")
	assert.Contains(t, body, "`build / test`")
	assert.Contains(t, body, "return 1 for null")
	assert.Less(t, strings.Index(body, "Adds a null check."), strings.Index(body, "## CI fixes by tailfix"))
}

func assertStoppedSilently(t *testing.T, host *fakeHost, got domain.CIWatch) {
	t.Helper()
	assert.Equal(t, domain.WatchStopped, got.State)
	assert.Empty(t, host.comments)
	assert.Empty(t, host.pushes)
	assert.Empty(t, host.bodies)
}

func TestVisitNotDraftStops(t *testing.T) {
	pr := draft("sha1")
	pr.Draft = false
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}}, pr)
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(time.Minute))
	require.NoError(t, err)
	assertStoppedSilently(t, host, got)
}

func TestVisitClosedStops(t *testing.T) {
	pr := draft("sha1")
	pr.Open = false
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}}, pr)
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(time.Minute))
	require.NoError(t, err)
	assertStoppedSilently(t, host, got)
}

func TestVisitForeignPushStops(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"human1": {failingTest}}, draft("human1"))
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(time.Minute))
	require.NoError(t, err)
	assertStoppedSilently(t, host, got)
}

func TestVisitStartTimeoutGivesUp(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{})
	got, err := visit(t, host, newLLM(), started(), t0.Add(31*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "no CI check started")
}

func TestVisitNoChecksWithinStartTimeoutWaits(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{})
	got, err := visit(t, host, newLLM(), started(), t0.Add(10*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchWatching, got.State)
}

func TestVisitMaxWatchGivesUp(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {pendingTest}})
	got, err := visit(t, host, newLLM(), started(), t0.Add(6*time.Hour+time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "`build / test`")
}

func TestVisitFixesOurFailure(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	require.Len(t, host.pushes, 1)
	p := host.pushes[0]
	assert.Equal(t, "bug/T-3f9a1c-x", p.branch)
	assert.Equal(t, "sha1", p.parent)
	assert.Equal(t, "fix(ci): tailfix attempt 1/3 — ATest.a expects 1 for null", p.message)
	assert.Contains(t, p.files[prodPath], "x == null ? 1 : x")
	assert.Equal(t, domain.WatchWatching, got.State)
	assert.Equal(t, 1, got.Attempts)
	assert.Equal(t, "sha2", got.LastSHA)
	require.Len(t, got.History, 1)
	assert.Equal(t, domain.CIAttempt{Attempt: 1, At: t0.Add(12 * time.Minute), FailedCheck: "build / test",
		Cause: "ATest.a expects 1 for null", Change: "return 1 for null", Commit: "sha2"}, got.History[0])
	assert.Empty(t, host.comments)
}

func TestVisitThreeAttemptsThenGivesUp(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha4": {failingTest}}, draft("sha4"))
	w := started()
	w.LastSHA, w.Attempts = "sha4", 3
	for i := 1; i <= 3; i++ {
		w.History = append(w.History, domain.CIAttempt{Attempt: i, FailedCheck: "build / test", Cause: "cause " + string(rune('0'+i)), Change: "change", Commit: "c"})
	}
	got, err := visit(t, host, scriptedFixLLM(), w, t0.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	assert.Empty(t, host.pushes)
	require.Len(t, host.comments, 1)
	c := host.comments[0]
	assert.Contains(t, c, "tailfix could not get CI green on this PR")
	assert.Contains(t, c, "1. cause 1")
	assert.Contains(t, c, "3. cause 3")
	assert.Contains(t, c, "Check what A.f should return for null.")
	assert.Contains(t, c, "<details>")
}

func TestVisitReadyForReviewMidFixStops(t *testing.T) {
	ready := draft("sha1")
	ready.Draft = false
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}}, draft("sha1"), ready)
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	assertStoppedSilently(t, host, got)
}

func TestVisitPushRejectedStops(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	host.pushErr = ports.ErrNotFastForward
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchStopped, got.State)
	assert.Empty(t, host.comments)
}

func TestVisitNotOursReRunsOncePerHead(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}, "base1": {failingTest}})
	got, err := visit(t, host, newLLM(), started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, []int64{77}, host.reruns)
	assert.True(t, got.RerunDone)
	assert.Equal(t, domain.WatchWatching, got.State)

	got, err = visit(t, host, newLLM().on("CISuggestion", map[string]any{"suggestion": "s"}), got, t0.Add(30*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "not caused by")
	assert.Contains(t, host.comments[0], "`build / test`")
}

func TestVisitFixCommitResetsRerun(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	w := started()
	w.RerunDone = true
	got, err := visit(t, host, scriptedFixLLM(), w, t0.Add(12*time.Minute))
	require.NoError(t, err)
	assert.False(t, got.RerunDone, "a new head gets its own re-run")
}

func TestVisitOldBehaviourGivesUp(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	llm := newLLM().on("CIClassification", map[string]any{"caused_by_change": true, "cause": "c",
		"test_expects_old_behaviour": "UserServiceTest.findByUser_throwsOnNull"})
	got, err := visit(t, host, llm, started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	assert.Empty(t, host.pushes)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "UserServiceTest.findByUser_throwsOnNull")
}

func TestVisitTransientErrorKeepsAttempts(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	llm := newLLM().on("CIClassification", errors.New("503 overloaded"))
	got, err := visit(t, host, llm, started(), t0.Add(12*time.Minute))
	require.Error(t, err)
	assert.Equal(t, 0, got.Attempts)
	assert.Equal(t, domain.WatchWatching, got.State)
	assert.Empty(t, host.pushes)
}

func TestGiveUpCommentHasNoSecret(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha4": {failingTest}}, draft("sha4"))
	host.logs[88] = "connecting with password=hunter2\n" + failingLog
	w := started()
	w.LastSHA, w.Attempts = "sha4", 3
	llm := scriptedFixLLM()
	got, err := visit(t, host, llm, w, t0.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	require.Len(t, host.comments, 1)
	assert.NotContains(t, host.comments[0], "hunter2")
	require.NotEmpty(t, llm.requests)
	for _, r := range llm.requests {
		assert.NotContains(t, r.User, "hunter2")
	}
}

func TestVisitGitHubErrorKeepsWatching(t *testing.T) {
	for name, host := range map[string]*fakeHost{
		"pr":     func() *fakeHost { h := visitHost(nil); h.prErr = errors.New("502"); return h }(),
		"checks": func() *fakeHost { h := visitHost(nil); h.checksErr = errors.New("502"); return h }(),
	} {
		got, err := visit(t, host, newLLM(), started(), t0.Add(time.Hour))
		require.Error(t, err, name)
		assert.Equal(t, domain.WatchWatching, got.State, name)
		assert.Equal(t, t0.Add(time.Hour), got.CheckedAt, name)
	}
}

func TestGiveUpCommentWithoutSuggestion(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha4": {failingTest}}, draft("sha4"))
	w := started()
	w.LastSHA, w.Attempts = "sha4", 3
	llm := newLLM().
		on("CIClassification", map[string]any{"caused_by_change": true, "cause": "still failing"}).
		on("CISuggestion", errors.New("503"))
	got, err := visit(t, host, llm, w, t0.Add(2*time.Hour))
	require.NoError(t, err, "a failed suggestion never fails the visit")
	assert.Equal(t, domain.WatchGaveUp, got.State)
	require.Len(t, host.comments, 1)
	assert.NotContains(t, host.comments[0], "What is left for you")
	assert.Contains(t, host.comments[0], "still failing")
}

func TestVisitNoValidFixGivesUp(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	llm := newLLM().
		on("CIClassification", map[string]any{"caused_by_change": true, "cause": "c"}).
		on("Patch", patchReply(prodPath, "not in file", "x")).
		on("CISuggestion", map[string]any{"suggestion": "s"})
	got, err := visit(t, host, llm, started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	assert.Empty(t, host.pushes)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "No valid follow-up patch")
}

func TestVisitTruncatesLongCauseInCommitMessage(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	long := strings.Repeat("very long cause ", 10)
	llm := newLLM().
		on("CIClassification", map[string]any{"caused_by_change": true, "cause": long}).
		on("Patch", patchReply(prodPath, "x == null ? 0 : x", "x == null ? 1 : x"))
	_, err := visit(t, host, llm, started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	require.Len(t, host.pushes, 1)
	msg := host.pushes[0].message
	cause := strings.TrimPrefix(msg, "fix(ci): tailfix attempt 1/3 — ")
	assert.Len(t, []rune(cause), 60)
	assert.True(t, strings.HasSuffix(cause, "…"))
}

func TestVisitMaxWatchEndsEvenWhenGitHubKeepsFailing(t *testing.T) {
	host := visitHost(nil)
	host.checksErr = errors.New("403 resource not accessible by integration")
	got, err := visit(t, host, newLLM(), started(), t0.Add(6*time.Hour+time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "6h0m0s")
}

func TestVisitMaxWatchWithUnreadablePRStopsSilently(t *testing.T) {
	host := visitHost(nil)
	host.prErr = errors.New("404 not found")
	got, err := visit(t, host, newLLM(), started(), t0.Add(7*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	assert.Empty(t, host.comments, "the PR state is unknown, so nothing is written")
}

func TestVisitStartTimeoutCountsFromLatestPush(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{}, draft("sha2"))
	w := started()
	w.LastSHA, w.Attempts = "sha2", 1
	w.HeadSince = t0.Add(2*time.Hour - time.Minute)
	got, err := visit(t, host, newLLM(), w, t0.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchWatching, got.State, "checks for the new commit may not have registered yet")
	assert.Empty(t, host.comments)
}

func TestVisitFixSetsHeadSince(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(12*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, t0.Add(12*time.Minute), got.HeadSince)
}

func TestVisitReadyForReviewBeforeCommentStops(t *testing.T) {
	ready := draft("sha4")
	ready.Draft = false
	host := visitHost(map[string][]ports.CheckResult{"sha4": {failingTest}}, draft("sha4"), ready)
	w := started()
	w.LastSHA, w.Attempts = "sha4", 3
	got, err := visit(t, host, scriptedFixLLM(), w, t0.Add(2*time.Hour))
	require.NoError(t, err)
	assertStoppedSilently(t, host, got)
}

func TestVisitReadyForReviewBeforeBodyUpdateStops(t *testing.T) {
	ready := draft("sha2")
	ready.Draft = false
	host := visitHost(map[string][]ports.CheckResult{"sha2": {greenTest}}, draft("sha2"), ready)
	w := started()
	w.LastSHA, w.Attempts = "sha2", 1
	w.History = []domain.CIAttempt{{Attempt: 1, Commit: "sha2"}}
	got, err := visit(t, host, newLLM(), w, t0.Add(30*time.Minute))
	require.NoError(t, err)
	assertStoppedSilently(t, host, got)
}

func TestGiveUpCommentFenceCannotBeClosedByTheLog(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	host.logs = map[int64]string{88: "FAIL x\n```\n@everyone\n"}
	w := started()
	w.Attempts = 3
	_, err := visit(t, host, scriptedFixLLM(), w, t0.Add(10*time.Minute))
	require.NoError(t, err)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "\n````\nFAIL x\n```\n@everyone\n````\n")
}

func TestCheckSummaryIsRedactedForTheLLM(t *testing.T) {
	check := ports.CheckResult{Name: "ext", Completed: true, Conclusion: "failure", Summary: "login password=hunter2 failed"}
	host := visitHost(map[string][]ports.CheckResult{"sha1": {check}})
	llm := scriptedFixLLM()
	_, err := visit(t, host, llm, started(), t0.Add(10*time.Minute))
	require.NoError(t, err)
	require.NotEmpty(t, llm.calls("CIClassification"))
	assert.NotContains(t, llm.calls("CIClassification")[0].User, "hunter2")
}

func TestCIRequestsLeaveRoomForThinking(t *testing.T) {
	host := visitHost(map[string][]ports.CheckResult{"sha1": {failingTest}})
	w := started()
	w.Attempts = 3
	llm := scriptedFixLLM()
	_, err := visit(t, host, llm, w, t0.Add(10*time.Minute))
	require.NoError(t, err)
	require.NotEmpty(t, llm.requests)
	for _, r := range llm.requests {
		assert.GreaterOrEqual(t, r.MaxTokens, 8192, r.SchemaName)
	}
}

func failingChecks() map[string][]ports.CheckResult {
	return map[string][]ports.CheckResult{"sha1": {failingTest}}
}

func TestLLMFailureIsCounted(t *testing.T) {
	host := visitHost(failingChecks())
	llm := newLLM().on("CIClassification", ports.ErrOutputTruncated)
	got, err := visit(t, host, llm, started(), t0.Add(10*time.Minute))
	require.Error(t, err)
	assert.Equal(t, 1, got.Failures)
	assert.Equal(t, domain.WatchWatching, got.State)
	assert.Empty(t, host.comments)
}

func TestRepeatedLLMFailuresGiveUpWithoutAnotherCall(t *testing.T) {
	host := visitHost(failingChecks())
	llm := newLLM().on("CIClassification", ports.ErrOutputTruncated)
	w := started()
	w.Failures = 4
	got, err := visit(t, host, llm, w, t0.Add(40*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "5 times in a row")
	assert.Len(t, llm.requests, 1)
}

// Every retry of a rejected push pays for a new classification and fix.
func TestFailedPushIsCounted(t *testing.T) {
	host := visitHost(failingChecks())
	host.pushErr = &resilience.HTTPError{Op: "github update ref", StatusCode: 403}
	got, err := visit(t, host, scriptedFixLLM(), started(), t0.Add(10*time.Minute))
	require.Error(t, err)
	assert.Equal(t, 1, got.Failures)
}

func TestGivesUpEvenWhenCommentingFails(t *testing.T) {
	host := visitHost(failingChecks())
	host.commentErr = &resilience.HTTPError{Op: "github comment", StatusCode: 403}
	llm := newLLM().on("CIClassification", ports.ErrOutputTruncated)
	w := started()
	w.Failures = 4
	got, err := visit(t, host, llm, w, t0.Add(40*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
}

func TestOutagesAreNotCounted(t *testing.T) {
	outage := &resilience.HTTPError{Op: "anthropic", StatusCode: 529}
	w := started()
	w.Failures = 4
	got, err := visit(t, visitHost(failingChecks()), newLLM().on("CIClassification", outage), w, t0.Add(10*time.Minute))
	require.Error(t, err)
	assert.Equal(t, 4, got.Failures)

	host := visitHost(failingChecks())
	host.checksErr = errors.New("decode response")
	got, err = visit(t, host, newLLM(), w, t0.Add(10*time.Minute))
	require.Error(t, err)
	assert.Equal(t, 4, got.Failures, "nothing was spent before the LLM was asked")
}

func TestProgressResetsFailures(t *testing.T) {
	w := started()
	w.Failures = 3
	got, err := visit(t, visitHost(failingChecks()), scriptedFixLLM(), w, t0.Add(10*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, "sha2", got.LastSHA)
	assert.Zero(t, got.Failures, "a pushed fix resets the count")

	notOurs := newLLM().on("CIClassification", map[string]any{"caused_by_change": false, "cause": "flaky"})
	got, err = visit(t, visitHost(failingChecks()), notOurs, w, t0.Add(10*time.Minute))
	require.NoError(t, err)
	assert.True(t, got.RerunDone)
	assert.Zero(t, got.Failures, "a re-run resets the count")
}

func TestPublishedCITextMentionsNobody(t *testing.T) {
	host := visitHost(failingChecks())
	llm := newLLM().on("CIClassification", map[string]any{"caused_by_change": true, "cause": "@Transactional is missing", "test_expects_old_behaviour": "ATest.x"})
	_, err := visit(t, host, llm, started(), t0)
	require.NoError(t, err)
	require.Len(t, host.comments, 1)
	assert.Contains(t, host.comments[0], "Transactional is missing")
	assert.NotContains(t, host.comments[0], "@Transactional")
}

func TestFixSkipsHugeFiles(t *testing.T) {
	host := fixHost()
	host.files["src/Big.java"] = strings.Repeat("x", patch.MaxFileBytes+1)
	llm := newLLM().on("Patch", patchReply("src/A.java", "nope", "x"))
	_, err := ciwatch.Fix(context.Background(), llm, host, nil, watchFixture(), ours(""),
		[]ports.PRFile{{Path: "src/A.java"}, {Path: "src/Big.java"}}, 1)
	require.NoError(t, err)
	for _, r := range llm.calls("Patch") {
		assert.Less(t, len(r.User), 10_000)
	}
}

// hangingLLM answers only when the visit's time is up.
type hangingLLM struct{}

func (hangingLLM) Complete(ctx context.Context, _ ports.LLMRequest) (ports.LLMResponse, error) {
	<-ctx.Done()
	return ports.LLMResponse{}, ctx.Err()
}

func TestGivesUpWithACommentWhenTheVisitTimedOut(t *testing.T) {
	host := visitHost(failingChecks())
	host.respectCtx = true
	w := started()
	w.Failures = 4
	watcher := ciwatch.NewWatcher(host, hangingLLM{}, nil, ciwatch.Config{MaxAttempts: 3, StartTimeout: time.Hour, MaxWatch: 6 * time.Hour, LLMAttempts: 1, BaseBranch: "main"},
		func() time.Time { return t0 }, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	got, err := watcher.Visit(ctx, w)
	require.NoError(t, err)
	assert.Equal(t, domain.WatchGaveUp, got.State)
	assert.Len(t, host.comments, 1)
}
