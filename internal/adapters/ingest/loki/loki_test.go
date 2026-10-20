package loki_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/adapters/ingest/loki"
	"tailfix/internal/domain"
)

func TestFetchReturnsEvents(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/loki/api/v1/query_range", r.URL.Path)
		resp := map[string]interface{}{
			"status": "success",
			"data": map[string]interface{}{
				"resultType": "streams",
				"result": []map[string]interface{}{
					{
						"stream": map[string]string{"service": "user-service", "level": "error"},
						"values": [][]string{
							{"1700000000000000000", "NullPointerException in getUserById"},
						},
					},
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	src := loki.New(loki.Config{
		URL:          ts.URL,
		Query:        `{service="user-service"}`,
		PollInterval: 50 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	events, err := src.Events(ctx)
	require.NoError(t, err)

	var received []domain.LogEvent
	for e := range events {
		received = append(received, e)
	}

	require.NotEmpty(t, received)
	assert.Equal(t, "user-service", received[0].Service)
	assert.Equal(t, "error", received[0].Level)
	assert.Equal(t, "NullPointerException in getUserById", received[0].Message)
	assert.Equal(t, time.Unix(0, 1700000000000000000), received[0].Timestamp)
}

func TestFetchReturnsEmptyOnNoStreams(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]interface{}{
			"status": "success",
			"data":   map[string]interface{}{"resultType": "streams", "result": []interface{}{}},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	src := loki.New(loki.Config{
		URL:          ts.URL,
		Query:        `{service="user-service"}`,
		PollInterval: 50 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	events, err := src.Events(ctx)
	require.NoError(t, err)

	var received []domain.LogEvent
	for e := range events {
		received = append(received, e)
	}
	assert.Empty(t, received)
}

func TestFetchSkipsHTTPErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	src := loki.New(loki.Config{
		URL:          ts.URL,
		Query:        `{service="user-service"}`,
		PollInterval: 50 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	events, err := src.Events(ctx)
	require.NoError(t, err)

	var received []domain.LogEvent
	for e := range events {
		received = append(received, e)
	}
	assert.Empty(t, received)
}

func TestServiceFallsBackToUnknown(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]interface{}{
			"status": "success",
			"data": map[string]interface{}{
				"resultType": "streams",
				"result": []map[string]interface{}{
					{
						"stream": map[string]string{},
						"values": [][]string{{"1700000000000000000", "some log line"}},
					},
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	src := loki.New(loki.Config{URL: ts.URL, Query: `{}`, PollInterval: 50 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	events, err := src.Events(ctx)
	require.NoError(t, err)

	var received []domain.LogEvent
	for e := range events {
		received = append(received, e)
	}
	require.NotEmpty(t, received)
	assert.Equal(t, "unknown", received[0].Service)
	assert.Equal(t, "info", received[0].Level)
}
