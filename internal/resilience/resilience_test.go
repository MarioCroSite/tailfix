package resilience_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/resilience"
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
		return "", errors.New("transient")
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
	for i := 0; i < 3; i++ {
		executor.Execute(context.Background(), func(_ context.Context) (string, error) { //nolint:errcheck
			return "", errors.New("fail")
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
