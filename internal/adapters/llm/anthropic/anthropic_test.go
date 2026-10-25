package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/adapters/llm/anthropic"
	"tailfix/internal/ports"
	"tailfix/internal/resilience"
)

func newProvider(t *testing.T, key, baseURL string) *anthropic.Provider {
	t.Helper()
	p, err := anthropic.New(anthropic.Config{APIKey: key, BaseURL: baseURL})
	require.NoError(t, err)
	return p
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}

func toolUseResponse(stopReason string) map[string]any {
	return map[string]any{
		"stop_reason": stopReason,
		"content": []map[string]any{
			{"type": "tool_use", "name": "Patch", "input": map[string]any{"edits": []any{}}},
		},
	}
}

var objectSchema = map[string]any{"type": "object"}

func TestCompleteSendsMaxTokens(t *testing.T) {
	cases := []struct {
		requested int
		want      float64
	}{{8192, 8192}, {0, 1024}}
	for _, tc := range cases {
		var body map[string]any
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			writeJSON(w, toolUseResponse("tool_use"))
		}))
		_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{
			User: "x", Schema: objectSchema, SchemaName: "Patch", MaxTokens: tc.requested,
		})
		ts.Close()
		require.NoError(t, err)
		assert.Equal(t, tc.want, body["max_tokens"])
	}
}

func TestCompleteTruncatedReturnsErrOutputTruncated(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, toolUseResponse("max_tokens"))
	}))
	defer ts.Close()

	_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{
		User: "x", Schema: objectSchema, SchemaName: "Patch",
	})
	assert.ErrorIs(t, err, ports.ErrOutputTruncated)
}

func TestCompletePlainTruncatedReturnsErrOutputTruncated(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"stop_reason": "max_tokens",
			"content":     []map[string]any{{"type": "text", "text": "partial"}},
		})
	}))
	defer ts.Close()

	_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{User: "x"})
	assert.ErrorIs(t, err, ports.ErrOutputTruncated)
}

func TestCompleteHTTPErrorIsTyped(t *testing.T) {
	cases := []struct {
		status    int
		retryable bool
	}{{529, true}, {400, false}}
	for _, tc := range cases {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{User: "x"})
		ts.Close()
		var httpErr *resilience.HTTPError
		require.True(t, errors.As(err, &httpErr))
		assert.Equal(t, tc.status, httpErr.StatusCode)
		assert.Equal(t, tc.retryable, resilience.IsRetryable(err))
	}
}

func TestCompleteRetriesOverloadedThenSucceeds(t *testing.T) {
	cases := []struct {
		firstStatus int
		wantErr     bool
		wantCalls   int
	}{{529, false, 2}, {400, true, 1}}
	for _, tc := range cases {
		calls := 0
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls == 1 {
				w.WriteHeader(tc.firstStatus)
				return
			}
			writeJSON(w, map[string]any{"content": []map[string]any{{"type": "text", "text": "ok"}}})
		}))
		p := newProvider(t, "k", ts.URL)
		p.WithResilience(resilience.Config{
			Retry: resilience.RetryConfig{Enabled: true, MaxRetries: 3, InitialDelay: time.Millisecond},
		})
		_, err := p.Complete(context.Background(), ports.LLMRequest{User: "x"})
		ts.Close()
		if tc.wantErr {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
		assert.Equal(t, tc.wantCalls, calls)
	}
}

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

	p := newProvider(t, "test-key", ts.URL)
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

	p := newProvider(t, "bad-key", ts.URL)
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

	p := newProvider(t, "test-key", ts.URL)
	_, err := p.Complete(context.Background(), ports.LLMRequest{System: "test", User: "test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty response")
}

func TestNewRequiresAPIKey(t *testing.T) {
	_, err := anthropic.New(anthropic.Config{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TAILFIX_ANTHROPIC_API_KEY")
}

func TestNewDefaultsModel(t *testing.T) {
	var body map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		writeJSON(w, map[string]any{"content": []map[string]any{{"type": "text", "text": "ok"}}})
	}))
	defer ts.Close()

	_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{User: "x"})
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-5-5", body["model"])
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
	p := newProvider(t, "test-key", ts.URL)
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
	p := newProvider(t, "test-key", ts.URL)
	_, err := p.Complete(context.Background(), ports.LLMRequest{
		System: "test", User: "test", Schema: schema, SchemaName: "output",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no tool_use block")
}
