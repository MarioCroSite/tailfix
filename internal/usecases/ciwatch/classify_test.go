package ciwatch_test

import (
	"context"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/usecases/ciwatch"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func failure(name, excerpt string) ciwatch.Failure {
	return ciwatch.Failure{Check: ports.CheckResult{Name: name, Completed: true, Conclusion: "failure", Actions: true, JobID: 1, RunID: 2}, Excerpt: excerpt}
}

var prFiles = []ports.PRFile{{Path: "src/main/java/A.java", Patch: "@@ -1 +1 @@\n-return x;\n+return x == null ? 0 : x;"}}

func TestClassifyBaseRedIsNotOurs(t *testing.T) {
	llm := newLLM()
	v, err := ciwatch.Classify(context.Background(), llm, []ciwatch.Failure{failure("lint", "FAIL lint")}, map[string]bool{"lint": true}, prFiles)
	require.NoError(t, err)
	assert.Empty(t, v.Ours)
	assert.Len(t, v.NotOurs, 1)
	assert.Empty(t, llm.requests)
}

func TestClassifyInfrastructureIsNotOurs(t *testing.T) {
	llm := newLLM()
	v, err := ciwatch.Classify(context.Background(), llm, []ciwatch.Failure{failure("build", "write: No space left on device")}, nil, prFiles)
	require.NoError(t, err)
	assert.Len(t, v.NotOurs, 1)
	assert.Empty(t, llm.requests)
}

func TestClassifyUsesLLMForTheRest(t *testing.T) {
	llm := newLLM().on("CIClassification", map[string]any{"caused_by_change": true, "cause": "AT.a expects 1 but got 0"})
	v, err := ciwatch.Classify(context.Background(), llm, []ciwatch.Failure{failure("build / test", "FAIL AT.a expected 1")}, nil, prFiles)
	require.NoError(t, err)
	require.Len(t, v.Ours, 1)
	assert.Equal(t, "AT.a expects 1 but got 0", v.Cause)
	req := llm.calls("CIClassification")[0]
	assert.Contains(t, req.User, "FAIL AT.a expected 1")
	assert.Contains(t, req.User, "+return x == null ? 0 : x;")
}

func TestClassifyOldBehaviour(t *testing.T) {
	llm := newLLM().on("CIClassification", map[string]any{"caused_by_change": true, "cause": "c",
		"test_expects_old_behaviour": "UserServiceTest.findByUser_throwsOnNull"})
	v, err := ciwatch.Classify(context.Background(), llm, []ciwatch.Failure{failure("test", "FAIL")}, nil, prFiles)
	require.NoError(t, err)
	assert.Equal(t, "UserServiceTest.findByUser_throwsOnNull", v.OldBehaviour)
}

func TestClassifyMixed(t *testing.T) {
	llm := newLLM().on("CIClassification", map[string]any{"caused_by_change": true, "cause": "c"})
	v, err := ciwatch.Classify(context.Background(), llm,
		[]ciwatch.Failure{failure("lint", "FAIL lint"), failure("test", "FAIL test")}, map[string]bool{"lint": true}, prFiles)
	require.NoError(t, err)
	require.Len(t, v.Ours, 1)
	require.Len(t, v.NotOurs, 1)
	assert.Equal(t, "test", v.Ours[0].Check.Name)
	assert.Equal(t, "lint", v.NotOurs[0].Check.Name)
}

func TestClassifyLLMSaysNotCaused(t *testing.T) {
	llm := newLLM().on("CIClassification", map[string]any{"caused_by_change": false, "cause": "flaky network test"})
	v, err := ciwatch.Classify(context.Background(), llm, []ciwatch.Failure{failure("test", "FAIL")}, nil, prFiles)
	require.NoError(t, err)
	assert.Empty(t, v.Ours)
	assert.Len(t, v.NotOurs, 1)
}
