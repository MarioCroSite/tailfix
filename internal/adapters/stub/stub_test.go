package stub_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/adapters/stub"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStubTriage(t *testing.T) {
	s := stub.New()
	resp, err := s.Complete(context.Background(), ports.LLMRequest{
		System: "You are an SRE triage agent.",
		User:   "incident data",
	})
	require.NoError(t, err)
	var tr domain.TriageResult
	require.NoError(t, json.Unmarshal([]byte(resp.Content), &tr))
	assert.True(t, tr.Actionable)
	assert.NotEmpty(t, tr.Severity)
	assert.NotEmpty(t, tr.Summary)
}

func TestStubAnalysis(t *testing.T) {
	s := stub.New()
	resp, err := s.Complete(context.Background(), ports.LLMRequest{
		System: "You are an SRE analysis agent.",
		User:   "incident data",
	})
	require.NoError(t, err)
	var an domain.Analysis
	require.NoError(t, json.Unmarshal([]byte(resp.Content), &an))
	assert.NotEmpty(t, an.RootCause)
	assert.NotEmpty(t, an.Plan)
}

func TestStubRemediation(t *testing.T) {
	s := stub.New()
	resp, err := s.Complete(context.Background(), ports.LLMRequest{
		System: "You are an SRE remediation agent.",
		User:   "analysis data",
	})
	require.NoError(t, err)
	var p domain.Patch
	require.NoError(t, json.Unmarshal([]byte(resp.Content), &p))
	assert.NotEmpty(t, p.PRTitle)
	require.NotEmpty(t, p.Edits)
	assert.NotEmpty(t, p.Edits[0].OldText)
}
