package ciwatch_test

import (
	"context"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/usecases/ciwatch"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	prodPath = "src/main/java/A.java"
	prodSrc  = "class A { int f(Integer x) { return x == null ? 0 : x; } }\n"
	testPath = "src/test/java/com/x/ATest.java"
	testSrc  = "class ATest {\n  void a() { assertEquals(1, new A().f(null)); }\n}\n"
)

var fixIndex = repomap.NewIndex([]string{prodPath, testPath}, false)

func fixHost() *fakeHost {
	return &fakeHost{files: map[string]string{prodPath: prodSrc, testPath: testSrc}}
}

func ours(excerpt string) ciwatch.Verdict {
	return ciwatch.Verdict{Ours: []ciwatch.Failure{failure("build / test", excerpt)}, Cause: "ATest.a expects 1 for null"}
}

func patchReply(path, oldText, newText string) map[string]any {
	return map[string]any{"edits": []map[string]any{{"path": path, "old_text": oldText, "new_text": newText}},
		"pr_title": "return 1 for null", "pr_body": ""}
}

func TestFixFetchesFromBranchHead(t *testing.T) {
	host := fixHost()
	llm := newLLM().on("Patch", patchReply(prodPath, "x == null ? 0 : x", "x == null ? 1 : x"))
	res, err := ciwatch.Fix(context.Background(), llm, host, fixIndex, watchFixture(),
		ours("FAIL\n\tat com.x.ATest.a(ATest.java:2)"), prFiles, 2)
	require.NoError(t, err)
	require.NotNil(t, res.Files)
	assert.Contains(t, res.Files[prodPath], "x == null ? 1 : x")
	assert.Contains(t, host.fetches, prodPath+"@sha1")
	assert.Contains(t, host.fetches, testPath+"@sha1", "a file named in the log is fetched from the branch head")
	assert.Equal(t, "return 1 for null", res.Change)
}

func TestFixRepairsInvalidPatch(t *testing.T) {
	llm := newLLM().on("Patch",
		patchReply(testPath, "assertEquals(1, new A().f(null))", "assertEquals(0, new A().f(null))"),
		patchReply(prodPath, "x == null ? 0 : x", "x == null ? 1 : x"))
	res, err := ciwatch.Fix(context.Background(), llm, fixHost(), fixIndex, watchFixture(),
		ours("FAIL\n\tat com.x.ATest.a(ATest.java:2)"), prFiles, 2)
	require.NoError(t, err)
	require.NotNil(t, res.Files)
	reqs := llm.calls("Patch")
	require.Len(t, reqs, 2)
	assert.Contains(t, reqs[1].User, "must not change")
}

func TestFixGivesUpAfterLLMAttempts(t *testing.T) {
	llm := newLLM().on("Patch", patchReply(prodPath, "does not exist", "y"))
	res, err := ciwatch.Fix(context.Background(), llm, fixHost(), fixIndex, watchFixture(), ours("FAIL"), prFiles, 2)
	require.NoError(t, err)
	assert.Nil(t, res.Files)
	assert.NotEmpty(t, res.Diagnostics)
	assert.Len(t, llm.calls("Patch"), 2)
}

func TestFixPromptIncludesHistory(t *testing.T) {
	w := watchFixture()
	w.History = []domain.CIAttempt{{Attempt: 1, Cause: "first cause", Change: "first change"}}
	llm := newLLM().on("Patch", patchReply(prodPath, "x == null ? 0 : x", "x == null ? 1 : x"))
	_, err := ciwatch.Fix(context.Background(), llm, fixHost(), fixIndex, w, ours("FAIL"), prFiles, 2)
	require.NoError(t, err)
	req := llm.calls("Patch")[0]
	assert.Contains(t, req.User, "first cause")
	assert.Contains(t, req.User, "first change")
	assert.Contains(t, req.User, "ATest.a expects 1 for null")
}

func TestSuggest(t *testing.T) {
	llm := newLLM().on("CISuggestion", map[string]any{"suggestion": "Check the null contract of A.f"})
	got, err := ciwatch.Suggest(context.Background(), llm, watchFixture(), ours("FAIL"))
	require.NoError(t, err)
	assert.Equal(t, "Check the null contract of A.f", got)
}

func TestFixChangeFallsBackToChangedFiles(t *testing.T) {
	reply := patchReply(prodPath, "x == null ? 0 : x", "x == null ? 1 : x")
	reply["pr_title"] = "  "
	llm := newLLM().on("Patch", reply)
	res, err := ciwatch.Fix(context.Background(), llm, fixHost(), fixIndex, watchFixture(), ours("FAIL"), prFiles, 2)
	require.NoError(t, err)
	assert.Equal(t, "updated "+prodPath, res.Change)
}

func TestFixNoEditableFiles(t *testing.T) {
	res, err := ciwatch.Fix(context.Background(), newLLM(), &fakeHost{files: map[string]string{}}, fixIndex, watchFixture(), ours("FAIL"), prFiles, 2)
	require.NoError(t, err)
	assert.Nil(t, res.Files)
	assert.Contains(t, res.Diagnostics[0], "no editable source files")
}
