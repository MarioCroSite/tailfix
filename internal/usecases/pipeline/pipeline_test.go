package pipeline_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/domain"
	"tailfix/internal/obs"
	"tailfix/internal/ports"
	"tailfix/internal/usecases/pipeline"
)

type capturePRTarget struct {
	calls     int
	lastPatch domain.ChangeSet
}

func (c *capturePRTarget) OpenDraftPR(_ context.Context, cs domain.ChangeSet) (string, error) {
	c.calls++
	c.lastPatch = cs
	return "https://github.com/test/repo/pull/1", nil
}

// scriptedLLM answers by schema name; Patch replies are consumed in order
// (the last one repeats). A reply is either a JSON string or an error.
type scriptedLLM struct {
	mu       sync.Mutex
	triage   string
	analysis string
	patches  []any
	requests []ports.LLMRequest
	patchN   int
}

func (s *scriptedLLM) Complete(_ context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	switch req.SchemaName {
	case "TriageResult":
		return ports.LLMResponse{Content: s.triage}, nil
	case "Analysis":
		return ports.LLMResponse{Content: s.analysis}, nil
	}
	item := s.patches[min(s.patchN, len(s.patches)-1)]
	s.patchN++
	if err, ok := item.(error); ok {
		return ports.LLMResponse{}, err
	}
	return ports.LLMResponse{Content: item.(string)}, nil
}

func (s *scriptedLLM) patchRequests() []ports.LLMRequest {
	var out []ports.LLMRequest
	for _, r := range s.requests {
		if r.SchemaName == "Patch" {
			out = append(out, r)
		}
	}
	return out
}

const actionable = `{"actionable":true,"severity":"high","summary":"NPE"}`

func analysisJSON(files ...string) string {
	b, _ := json.Marshal(domain.Analysis{RootCause: "x may be null", AffectedFiles: files, Plan: "add a null check"})
	return string(b)
}

func patchJSON(edits ...domain.FileEdit) string {
	if edits == nil {
		edits = []domain.FileEdit{}
	}
	b, _ := json.Marshal(domain.Patch{Edits: edits, PRTitle: "fix: null check", PRBody: "body"})
	return string(b)
}

func edit(path, oldText, newText string) domain.FileEdit {
	return domain.FileEdit{Path: path, OldText: oldText, NewText: newText}
}

type fakeFetcher struct {
	files map[string]string
	asked []string
}

func (f *fakeFetcher) FetchFile(_ context.Context, path string) (string, error) {
	f.asked = append(f.asked, path)
	if c, ok := f.files[path]; ok {
		return c, nil
	}
	return "", fmt.Errorf("%w: %s", ports.ErrFileNotFound, path)
}

const javaSrc = "return x.get();"

var validEdit = edit("src/A.java", "x.get()", "x == null ? null : x.get()")

func testIncident(sources ...domain.SourceFile) domain.Incident {
	now := time.Now()
	return domain.Incident{
		ID:          "inc-1",
		Service:     "user-service",
		StartedAt:   now,
		Events:      []domain.LogEvent{{Timestamp: now, Level: "error", Service: "user-service", Message: "NPE"}},
		ErrorRate:   1.0,
		SourceFiles: sources,
	}
}

func javaIncident() domain.Incident {
	return testIncident(domain.SourceFile{Path: "src/A.java", Content: javaSrc})
}

func run(t *testing.T, llm ports.LLMProvider, inc domain.Incident, opts ...pipeline.Option) (*capturePRTarget, string, error) {
	t.Helper()
	target := &capturePRTarget{}
	var out bytes.Buffer
	err := pipeline.New(llm, target, obs.NewStatusPrinterTo(&out), opts...).Run(context.Background(), inc)
	return target, out.String(), err
}

func TestPipelineOpensPRWithAppliedEdits(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{patchJSON(validEdit)}}
	target, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	require.Equal(t, 1, target.calls)
	assert.Equal(t, "inc-1", target.lastPatch.IncidentID)
	assert.Equal(t, map[string]string{"src/A.java": "return x == null ? null : x.get();"}, target.lastPatch.Files)
	assert.Equal(t, "fix: null check", target.lastPatch.PRTitle)
}

func TestPipelineSkipsNonActionable(t *testing.T) {
	llm := &scriptedLLM{triage: `{"actionable":false,"severity":"low","summary":"not worth fixing"}`}
	target, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	assert.Zero(t, target.calls)
}

func TestPipelineFetchesAffectedFiles(t *testing.T) {
	fetcher := &fakeFetcher{files: map[string]string{"src/B.java": "return y.get();"}}
	llm := &scriptedLLM{
		triage:   actionable,
		analysis: analysisJSON("src/B.java", "pom.xml"),
		patches:  []any{patchJSON(edit("src/B.java", "y.get()", "y.orElse(null)"))},
	}
	target, _, err := run(t, llm, testIncident(), pipeline.WithFileFetcher(fetcher))
	require.NoError(t, err)
	require.Equal(t, 1, target.calls)
	assert.Equal(t, "return y.orElse(null);", target.lastPatch.Files["src/B.java"])
	assert.Equal(t, []string{"src/B.java"}, fetcher.asked)
}

func TestPipelineSkipsWhenNoEditableFiles(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/Missing.java"), patches: []any{patchJSON(validEdit)}}
	target, out, err := run(t, llm, testIncident(), pipeline.WithFileFetcher(&fakeFetcher{}))
	require.NoError(t, err)
	assert.Zero(t, target.calls)
	assert.Contains(t, out, "no editable source files")
	assert.Empty(t, llm.patchRequests())
}

func TestPipelineRepairsInvalidPatch(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{
		patchJSON(edit("src/A.java", "does not exist", "y")),
		patchJSON(validEdit),
	}}
	target, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	assert.Equal(t, 1, target.calls)
	reqs := llm.patchRequests()
	require.Len(t, reqs, 2)
	assert.Contains(t, reqs[1].User, "src/A.java: old_text not found")
}

func TestPipelineTruncatedConsumesAttempt(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{
		ports.ErrOutputTruncated,
		patchJSON(validEdit),
	}}
	target, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	assert.Equal(t, 1, target.calls)
	assert.Contains(t, llm.patchRequests()[1].User, "truncated")
}

func TestPipelineUnparseableConsumesAttempt(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{
		`{"edits": "nope"`,
		patchJSON(validEdit),
	}}
	target, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	assert.Equal(t, 1, target.calls)
	assert.Contains(t, llm.patchRequests()[1].User, "not valid JSON")
}

func TestPipelineGivesUpAfterAttempts(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{
		patchJSON(edit("src/A.java", "nope", "y")),
	}}
	target, out, err := run(t, llm, javaIncident())
	require.Error(t, err)
	assert.Zero(t, target.calls)
	assert.Contains(t, out, "remediation failed")
	assert.Len(t, llm.patchRequests(), 2)
}

func TestPipelineRemediationAttemptsOption(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{
		patchJSON(edit("src/A.java", "nope", "y")),
	}}
	_, _, err := run(t, llm, javaIncident(), pipeline.WithRemediationAttempts(3))
	require.Error(t, err)
	assert.Len(t, llm.patchRequests(), 3)
}

func TestPipelineEmptyEditsSkipsWithoutRetry(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{patchJSON()}}
	target, out, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	assert.Zero(t, target.calls)
	assert.Contains(t, out, "no source fix")
	assert.Len(t, llm.patchRequests(), 1)
}

func TestPipelineRejectsForbiddenEdit(t *testing.T) {
	inc := testIncident(
		domain.SourceFile{Path: "src/A.java", Content: javaSrc},
		domain.SourceFile{Path: ".github/workflows/ci.yml", Content: "run: test"},
	)
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{
		patchJSON(edit(".github/workflows/ci.yml", "run: test", "run: evil")),
	}}
	target, _, err := run(t, llm, inc)
	require.Error(t, err)
	assert.Zero(t, target.calls)
	assert.NotContains(t, llm.patchRequests()[0].User, "run: test", "forbidden files must not be offered as editable context")
}

func TestPipelineSetsMaxTokens(t *testing.T) {
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{patchJSON(validEdit)}}
	_, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	got := map[string]int{}
	for _, r := range llm.requests {
		got[r.SchemaName] = r.MaxTokens
	}
	assert.Equal(t, map[string]int{"TriageResult": 1024, "Analysis": 2048, "Patch": 8192}, got)
}

type fenceLLM struct{ scriptedLLM }

func (f *fenceLLM) Complete(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	resp, err := f.scriptedLLM.Complete(ctx, req)
	resp.Content = "```JSON\n" + resp.Content + "\n```"
	return resp, err
}

func TestPipelineHandlesUppercaseFence(t *testing.T) {
	llm := &fenceLLM{scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{patchJSON(validEdit)}}}
	target, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	assert.Equal(t, 1, target.calls)
}

func TestPipelineSkipsNonUTF8Files(t *testing.T) {
	inc := testIncident(domain.SourceFile{Path: "src/A.java", Content: "// caf\xe9\n" + javaSrc})
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{patchJSON(validEdit)}}
	target, out, err := run(t, llm, inc)
	require.NoError(t, err)
	assert.Zero(t, target.calls)
	assert.Contains(t, out, "no editable source files")
}

func TestPipelineNormalizesSourceFilePaths(t *testing.T) {
	inc := testIncident(domain.SourceFile{Path: "./main.go", Content: "package main\n\nfunc f() int { return 1 }\n"})
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("main.go"), patches: []any{
		patchJSON(edit("./main.go", "return 1", "return 2")),
	}}
	target, _, err := run(t, llm, inc)
	require.NoError(t, err)
	require.Equal(t, 1, target.calls)
	assert.Contains(t, target.lastPatch.Files, "main.go")
}

func TestPipelineDefaultsEmptyPRTitle(t *testing.T) {
	b, _ := json.Marshal(domain.Patch{Edits: []domain.FileEdit{validEdit}})
	llm := &scriptedLLM{triage: actionable, analysis: analysisJSON("src/A.java"), patches: []any{string(b)}}
	target, _, err := run(t, llm, javaIncident())
	require.NoError(t, err)
	assert.Equal(t, "fix: tailfix remediation for inc-1", target.lastPatch.PRTitle)
}
