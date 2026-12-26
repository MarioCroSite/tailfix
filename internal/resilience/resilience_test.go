package resilience_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/resilience"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecutorSucceeds(t *testing.T) {
	calls := 0
	ex := resilience.NewExecutor[string](resilience.Config{})
	result, err := ex.Execute(context.Background(), func(_ context.Context) (string, error) {
		calls++
		return "ok", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", result)
	assert.Equal(t, 1, calls)
}

func TestExecutorRetries(t *testing.T) {
	calls := 0
	ex := resilience.NewExecutor[string](resilience.Config{
		Retry: resilience.RetryConfig{Enabled: true, MaxRetries: 2},
	})
	_, err := ex.Execute(context.Background(), func(_ context.Context) (string, error) {
		calls++
		return "", &resilience.HTTPError{Op: "x", StatusCode: 503}
	})
	require.Error(t, err)
	assert.Equal(t, 3, calls) // 1 initial + 2 retries
}

func TestExecutorNoRetryWhenDisabled(t *testing.T) {
	calls := 0
	ex := resilience.NewExecutor[string](resilience.Config{})
	_, err := ex.Execute(context.Background(), func(_ context.Context) (string, error) {
		calls++
		return "", errors.New("fail")
	})
	require.Error(t, err)
	assert.Equal(t, 1, calls)
}

func TestDefaultConfigFields(t *testing.T) {
	cfg := resilience.DefaultConfig()
	assert.True(t, cfg.Retry.Enabled)
	assert.Equal(t, 3, cfg.Retry.MaxRetries)
	assert.True(t, cfg.Timeout.Enabled)
}

func TestExecutorCircuitBreakerOpens(t *testing.T) {
	executor := resilience.NewExecutor[string](resilience.Config{
		CircuitBreaker: resilience.CircuitBreakerConfig{
			Enabled:          true,
			FailureThreshold: 3,
			SuccessThreshold: 1,
			Delay:            10 * time.Millisecond,
		},
	})
	for range 3 {
		executor.Execute(context.Background(), func(_ context.Context) (string, error) {
			return "", &resilience.HTTPError{Op: "x", StatusCode: 503}
		})
	}
	_, err := executor.Execute(context.Background(), func(_ context.Context) (string, error) {
		return "should not run", nil
	})
	require.Error(t, err)
	assert.NotEqual(t, "should not run", err.Error())
}

func TestExecutorRateLimiterBlocks(t *testing.T) {
	executor := resilience.NewExecutor[string](resilience.Config{
		RateLimiter: resilience.RateLimiterConfig{
			Enabled:       true,
			MaxExecutions: 1,
			Period:        time.Second,
			MaxWaitTime:   1 * time.Millisecond,
		},
	})
	_, err := executor.Execute(context.Background(), func(_ context.Context) (string, error) {
		return "ok", nil
	})
	require.NoError(t, err)
	_, err = executor.Execute(context.Background(), func(_ context.Context) (string, error) {
		return "ok", nil
	})
	require.Error(t, err)
}

func TestRetrySkipsNonRetryable(t *testing.T) {
	calls := 0
	ex := resilience.NewExecutor[string](resilience.Config{
		Retry: resilience.RetryConfig{Enabled: true, MaxRetries: 3, InitialDelay: time.Millisecond},
	})
	_, err := ex.Execute(context.Background(), func(_ context.Context) (string, error) {
		calls++
		return "", &resilience.HTTPError{Op: "x", StatusCode: 400}
	})
	require.Error(t, err)
	assert.Equal(t, 1, calls)
}

func TestRetryRetriesRetryable(t *testing.T) {
	calls := 0
	ex := resilience.NewExecutor[string](resilience.Config{
		Retry: resilience.RetryConfig{Enabled: true, MaxRetries: 3, InitialDelay: time.Millisecond},
	})
	result, err := ex.Execute(context.Background(), func(_ context.Context) (string, error) {
		calls++
		if calls < 3 {
			return "", &resilience.HTTPError{Op: "x", StatusCode: 503}
		}
		return "ok", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", result)
	assert.Equal(t, 3, calls)
}

func TestCircuitBreakerIgnoresNonRetryable(t *testing.T) {
	executor := resilience.NewExecutor[string](resilience.Config{
		CircuitBreaker: resilience.CircuitBreakerConfig{Enabled: true, FailureThreshold: 3, SuccessThreshold: 1, Delay: time.Minute},
	})
	for range 5 {
		executor.Execute(context.Background(), func(_ context.Context) (string, error) {
			return "", errors.New("file not found")
		})
	}
	result, err := executor.Execute(context.Background(), func(_ context.Context) (string, error) {
		return "ran", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "ran", result)
}
