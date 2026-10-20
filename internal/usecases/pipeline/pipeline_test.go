package pipeline_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/adapters/stub"
	"tailfix/internal/domain"
	"tailfix/internal/obs"
	"tailfix/internal/ports"
	"tailfix/internal/usecases/pipeline"
)

type capturePRTarget struct {
	lastPatch domain.Patch
}

func (c *capturePRTarget) OpenDraftPR(_ context.Context, patch domain.Patch) (string, error) {
	c.lastPatch = patch
	return "https://github.com/test/repo/pull/1", nil
}

type notActionableStub struct{}

func (n *notActionableStub) Complete(_ context.Context, _ ports.LLMRequest) (ports.LLMResponse, error) {
	return ports.LLMResponse{Content: `{"actionable":false,"severity":"low","summary":"not worth fixing"}`}, nil
}

func testIncident() domain.Incident {
	now := time.Now()
	return domain.Incident{
		ID:        "inc-1",
		Service:   "user-service",
		StartedAt: now,
		Events: []domain.LogEvent{
			{Timestamp: now, Level: "error", Service: "user-service", Message: "NullPointerException in getUserById"},
			{Timestamp: now, Level: "error", Service: "user-service", Message: "NullPointerException in getUserById"},
			{Timestamp: now, Level: "error", Service: "user-service", Message: "NullPointerException in getUserById"},
		},
		ErrorRate: 1.0,
	}
}

func TestPipelineRunSuccess(t *testing.T) {
	provider := stub.New()
	target := &capturePRTarget{}
	status := obs.NewStatusPrinterTo(nil)

	p := pipeline.New(provider, target, status)
	err := p.Run(context.Background(), testIncident())
	require.NoError(t, err)
	assert.NotEmpty(t, target.lastPatch.PRTitle)
	assert.NotEmpty(t, target.lastPatch.Files)
}

func TestPipelineSkipsNonActionable(t *testing.T) {
	provider := &notActionableStub{}
	target := &capturePRTarget{}
	status := obs.NewStatusPrinterTo(nil)

	p := pipeline.New(provider, target, status)
	err := p.Run(context.Background(), testIncident())
	require.NoError(t, err)
	assert.Empty(t, target.lastPatch.PRTitle, "non-actionable incident should not open PR")
}

type uppercaseFenceStub struct{}

func (u *uppercaseFenceStub) Complete(_ context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	sys := strings.ToLower(req.System)
	switch {
	case strings.Contains(sys, "triage"):
		return ports.LLMResponse{Content: "```JSON\n{\"actionable\":true,\"severity\":\"high\",\"summary\":\"fence test\"}\n```"}, nil
	case strings.Contains(sys, "analysis"):
		return ports.LLMResponse{Content: "```JSON\n{\"root_cause\":\"rc\",\"affected_files\":[\"a.java\"],\"plan\":\"fix it\"}\n```"}, nil
	default:
		return ports.LLMResponse{Content: "```JSON\n{\"files\":{\"a.java\":\"patch\"},\"pr_title\":\"fix: test\",\"pr_body\":\"body\"}\n```"}, nil
	}
}

func TestPipelineHandlesUppercaseFence(t *testing.T) {
	provider := &uppercaseFenceStub{}
	target := &capturePRTarget{}
	status := obs.NewStatusPrinterTo(nil)
	p := pipeline.New(provider, target, status)
	err := p.Run(context.Background(), testIncident())
	require.NoError(t, err)
	assert.NotEmpty(t, target.lastPatch.PRTitle)
}

type stubValidator struct {
	result ports.ValidationResult
	err    error
}

func (s *stubValidator) Validate(_ context.Context, _, _ string) (ports.ValidationResult, error) {
	return s.result, s.err
}

func TestPipelineWithValidatorAccepts(t *testing.T) {
	provider := stub.New()
	target := &capturePRTarget{}
	status := obs.NewStatusPrinterTo(nil)
	v := &stubValidator{result: ports.ValidationResult{OK: true}}
	p := pipeline.New(provider, target, status, pipeline.WithValidator(v))
	err := p.Run(context.Background(), testIncident())
	require.NoError(t, err)
	assert.NotEmpty(t, target.lastPatch.PRTitle)
}

func TestPipelineWithValidatorRejects(t *testing.T) {
	provider := stub.New()
	target := &capturePRTarget{}
	status := obs.NewStatusPrinterTo(nil)
	v := &stubValidator{result: ports.ValidationResult{OK: false, Diagnostics: []string{"syntax error"}}}
	p := pipeline.New(provider, target, status, pipeline.WithValidator(v))
	err := p.Run(context.Background(), testIncident())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rejected")
}

func TestPipelineWithValidatorError(t *testing.T) {
	provider := stub.New()
	target := &capturePRTarget{}
	status := obs.NewStatusPrinterTo(nil)
	v := &stubValidator{err: errors.New("toolchain unavailable")}
	p := pipeline.New(provider, target, status, pipeline.WithValidator(v))
	err := p.Run(context.Background(), testIncident())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "toolchain unavailable")
}
