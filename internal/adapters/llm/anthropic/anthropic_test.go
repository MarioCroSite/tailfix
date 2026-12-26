package anthropic_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/llm/anthropic"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/resilience"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newProvider(t *testing.T, key, baseURL string) *anthropic.Provider {
	t.Helper()
	p, err := anthropic.New(anthropic.Config{APIKey: key, BaseURL: baseURL})
	require.NoError(t, err)
	return p
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func structuredReply(stopReason string) map[string]any {
	return map[string]any{
		"stop_reason": stopReason,
		"content": []map[string]any{
			{"type": "thinking", "thinking": "", "signature": "s"},
			{"type": "text", "text": `{"edits":[]}`},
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
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			writeJSON(w, structuredReply("end_turn"))
		}))
		_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{
			User: "x", Schema: objectSchema, SchemaName: "Patch", MaxTokens: tc.requested,
		})
		ts.Close()
		require.NoError(t, err)
		assert.InDelta(t, tc.want, body["max_tokens"], 0)
	}
}

func TestCompleteTruncatedReturnsErrOutputTruncated(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, structuredReply("max_tokens"))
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
		require.ErrorAs(t, err, &httpErr)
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
		json.NewEncoder(w).Encode(map[string]any{
			"content": []map[string]any{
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
		json.NewEncoder(w).Encode(map[string]any{"content": []any{}})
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
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		writeJSON(w, map[string]any{"content": []map[string]any{{"type": "text", "text": "ok"}}})
	}))
	defer ts.Close()

	_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{User: "x"})
	require.NoError(t, err)
	assert.Equal(t, "claude-opus-5-5", body["model"])
}

// Claude 5.5+ models reject a forced tool_choice with a 400, so structured
// output must be requested through output_config.format.
func TestCompleteStructuredUsesOutputConfig(t *testing.T) {
	var body map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		writeJSON(w, structuredReply("end_turn"))
	}))
	defer ts.Close()

	resp, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{
		User: "x", Schema: objectSchema, SchemaName: "Patch",
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"edits":[]}`, resp.Content, "the thinking block is skipped")
	assert.NotContains(t, body, "tool_choice")
	assert.NotContains(t, body, "tools")
	assert.Equal(t, map[string]any{"format": map[string]any{"type": "json_schema", "schema": map[string]any{"type": "object"}}}, body["output_config"])
}

func TestCompletePlainSkipsThinkingBlock(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"content": []map[string]any{
			{"type": "thinking", "thinking": ""}, {"type": "text", "text": "answer"},
		}})
	}))
	defer ts.Close()
	resp, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{User: "x"})
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
}

func TestCompleteRefusalIsAnError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, structuredReply("refusal"))
	}))
	defer ts.Close()
	_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{User: "x", Schema: objectSchema})
	assert.ErrorContains(t, err, "refus")
}

func TestCompleteHTTPErrorCarriesAPIMessage(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "model not found"}})
	}))
	defer ts.Close()
	_, err := newProvider(t, "k", ts.URL).Complete(context.Background(), ports.LLMRequest{User: "x"})
	assert.ErrorContains(t, err, "anthropic returned 400: model not found")
}

// A timed-out call may have been billed in full; repeating it multiplies the
// cost and holds a pipeline slot for minutes.
func TestTimeoutIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		<-release
	}))
	defer ts.Close()
	defer close(release)
	p := newProvider(t, "k", ts.URL)
	p.WithResilience(resilience.Config{
		Retry:   resilience.RetryConfig{Enabled: true, MaxRetries: 3, InitialDelay: time.Millisecond},
		Timeout: resilience.TimeoutConfig{Enabled: true, Timeout: 50 * time.Millisecond},
	})
	_, err := p.Complete(context.Background(), ports.LLMRequest{User: "x"})
	require.Error(t, err)
	assert.EqualValues(t, 1, calls.Load())
}
