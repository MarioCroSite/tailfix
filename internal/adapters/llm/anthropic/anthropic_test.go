package anthropic_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/adapters/llm/anthropic"
	"tailfix/internal/ports"
)

func TestCompleteReturnsContent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/messages", r.URL.Path)
		assert.Equal(t, "test-key", r.Header.Get("x-api-key"))
		assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"))
		assert.Equal(t, "application/json", r.Header.Get("content-type"))

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"content": []map[string]interface{}{
				{"type": "text", "text": `{"actionable":true,"severity":"high","summary":"test"}`},
			},
		})
	}))
	defer ts.Close()

	p := anthropic.NewWithBaseURL("test-key", "", ts.URL)
	resp, err := p.Complete(context.Background(), ports.LLMRequest{
		System: "You are an SRE triage agent.",
		User:   "incident data",
	})
	require.NoError(t, err)
	assert.Contains(t, resp.Content, "actionable")
}

func TestCompleteReturnsErrorOnHTTPFailure(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()

	p := anthropic.NewWithBaseURL("bad-key", "", ts.URL)
	_, err := p.Complete(context.Background(), ports.LLMRequest{System: "test", User: "test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "401")
}

func TestCompleteErrorsOnEmptyContent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"content": []interface{}{}})
	}))
	defer ts.Close()

	p := anthropic.NewWithBaseURL("test-key", "", ts.URL)
	_, err := p.Complete(context.Background(), ports.LLMRequest{System: "test", User: "test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty response")
}

func TestNewRequiresAPIKey(t *testing.T) {
	_, err := anthropic.New("", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TAILFIX_ANTHROPIC_API_KEY")
}

func TestNewDefaultsModel(t *testing.T) {
	p, err := anthropic.New("some-key", "")
	require.NoError(t, err)
	assert.NotNil(t, p)
}

func TestCompleteStructuredReturnsToolUseContent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"content": []map[string]interface{}{
				{
					"type":  "tool_use",
					"name":  "TriageResult",
					"input": map[string]interface{}{"actionable": true, "severity": "high"},
				},
			},
		})
	}))
	defer ts.Close()

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"actionable": map[string]any{"type": "boolean"},
			"severity":   map[string]any{"type": "string"},
		},
	}
	p := anthropic.NewWithBaseURL("test-key", "", ts.URL)
	resp, err := p.Complete(context.Background(), ports.LLMRequest{
		System:     "You are an SRE triage agent.",
		User:       "incident data",
		Schema:     schema,
		SchemaName: "TriageResult",
	})
	require.NoError(t, err)
	assert.Contains(t, resp.Content, "actionable")
}

func TestCompleteStructuredErrorsOnMissingToolUseBlock(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"content": []map[string]interface{}{
				{"type": "text", "text": "no tool use here"},
			},
		})
	}))
	defer ts.Close()

	schema := map[string]any{"type": "object"}
	p := anthropic.NewWithBaseURL("test-key", "", ts.URL)
	_, err := p.Complete(context.Background(), ports.LLMRequest{
		System: "test", User: "test", Schema: schema, SchemaName: "output",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no tool_use block")
}
