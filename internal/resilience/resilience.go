// Package resilience adds retries, timeouts, rate limits and circuit breaking to calls
// to outside services.
package resilience

import (
	"context"
	"time"

	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
)

// Config holds configuration for all resilience policies.
type Config struct {
	Retry          RetryConfig          `yaml:"retry"`
	CircuitBreaker CircuitBreakerConfig `yaml:"circuit_breaker"`
	RateLimiter    RateLimiterConfig    `yaml:"rate_limiter"`
	Timeout        TimeoutConfig        `yaml:"timeout"`
}

// RetryConfig configures exponential-backoff retry behaviour.
type RetryConfig struct {
	Enabled       bool          `yaml:"enabled"`
	MaxRetries    int           `yaml:"max_retries"`
	InitialDelay  time.Duration `yaml:"initial_delay"`
	MaxDelay      time.Duration `yaml:"max_delay"`
	BackoffFactor float64       `yaml:"backoff_factor"`
	JitterFactor  float64       `yaml:"jitter_factor"`
	// SkipTimeouts stops retries after a timed-out attempt; adapters set it
	// when an attempt is long and billed.
	SkipTimeouts bool `yaml:"-"`
}

// CircuitBreakerConfig configures the circuit breaker.
type CircuitBreakerConfig struct {
	Enabled          bool          `yaml:"enabled"`
	FailureThreshold uint          `yaml:"failure_threshold"`
	SuccessThreshold uint          `yaml:"success_threshold"`
	Delay            time.Duration `yaml:"delay"`
}

// RateLimiterConfig configures a smooth token-bucket rate limiter.
type RateLimiterConfig struct {
	Enabled       bool          `yaml:"enabled"`
	MaxExecutions uint          `yaml:"max_executions"`
	Period        time.Duration `yaml:"period"`
	MaxWaitTime   time.Duration `yaml:"max_wait_time"`
}

// TimeoutConfig configures the per-attempt timeout.
type TimeoutConfig struct {
	Enabled bool          `yaml:"enabled"`
	Timeout time.Duration `yaml:"timeout"`
}

// DefaultConfig returns a sensible production stack:
// 3 retries with 100ms→2s exponential backoff, circuit breaker opens after 5
// consecutive failures, 60 req/min smooth rate limit, 30s per-attempt timeout.
func DefaultConfig() Config {
	return Config{
		Retry: RetryConfig{
			Enabled:       true,
			MaxRetries:    3,
			InitialDelay:  100 * time.Millisecond,
			MaxDelay:      2 * time.Second,
			BackoffFactor: 2,
			JitterFactor:  0.2,
		},
		CircuitBreaker: CircuitBreakerConfig{
			Enabled:          true,
			FailureThreshold: 5,
			SuccessThreshold: 1,
			Delay:            30 * time.Second,
		},
		RateLimiter: RateLimiterConfig{
			Enabled:       true,
			MaxExecutions: 60,
			Period:        time.Minute,
			MaxWaitTime:   5 * time.Second,
		},
		Timeout: TimeoutConfig{
			Enabled: true,
			Timeout: 30 * time.Second,
		},
	}
}

// Executor holds pre-built resilience policies for a specific return type T.
// Build once per adapter instance in WithResilience; reuse across calls so that
// the circuit breaker and rate limiter retain their state between invocations.
type Executor[T any] struct {
	policies []failsafe.Policy[T]
}

// NewExecutor builds policies from cfg. Build once per adapter instance.
func NewExecutor[T any](cfg Config) *Executor[T] {
	return &Executor[T]{policies: buildPolicies[T](cfg)}
}

// Execute runs fn under the pre-built policies.
func (e *Executor[T]) Execute(ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	if len(e.policies) == 0 {
		return fn(ctx)
	}
	v, err := failsafe.With(e.policies...).WithContext(ctx).GetWithExecution(func(exec failsafe.Execution[T]) (T, error) {
		return fn(exec.Context())
	})
	return v, MarkOutage(err)
}

// buildPolicies constructs the ordered slice of failsafe policies for type T.
// Order matters: outermost policy is listed first (rate limiter → circuit breaker → retry → timeout).
func buildPolicies[T any](cfg Config) []failsafe.Policy[T] {
	var policies []failsafe.Policy[T]
	if p := newRateLimiter[T](cfg.RateLimiter); p != nil {
		policies = append(policies, p)
	}
	if p := newCircuitBreaker[T](cfg.CircuitBreaker); p != nil {
		policies = append(policies, p)
	}
	if p := newRetry[T](cfg.Retry); p != nil {
		policies = append(policies, p)
	}
	if p := newTimeout[T](cfg.Timeout); p != nil {
		policies = append(policies, p)
	}
	return policies
}

func newRetry[T any](c RetryConfig) failsafe.Policy[T] {
	if !c.Enabled {
		return nil
	}
	b := retrypolicy.NewBuilder[T]().
		WithMaxRetries(c.MaxRetries).
		HandleIf(func(_ T, err error) bool { return IsRetryable(err) && (!c.SkipTimeouts || !IsTimeout(err)) })
	if c.InitialDelay > 0 && c.MaxDelay >= c.InitialDelay {
		factor := c.BackoffFactor
		if factor <= 1 {
			factor = 2
		}
		b.WithBackoffFactor(c.InitialDelay, c.MaxDelay, factor)
	} else if c.InitialDelay > 0 {
		b.WithDelay(c.InitialDelay)
	}
	if c.JitterFactor > 0 {
		b.WithJitterFactor(c.JitterFactor)
	}
	return b.Build()
}

func newCircuitBreaker[T any](c CircuitBreakerConfig) failsafe.Policy[T] {
	if !c.Enabled {
		return nil
	}
	// Only transient failures count; a 404 or 400 says nothing about upstream health.
	b := circuitbreaker.NewBuilder[T]().
		HandleIf(func(_ T, err error) bool { return IsRetryable(err) })
	if c.FailureThreshold > 0 {
		b.WithFailureThreshold(c.FailureThreshold)
	}
	suc := c.SuccessThreshold
	if suc == 0 {
		suc = 1
	}
	b.WithSuccessThreshold(suc)
	if c.Delay > 0 {
		b.WithDelay(c.Delay)
	}
	return b.Build()
}

func newRateLimiter[T any](c RateLimiterConfig) failsafe.Policy[T] {
	if !c.Enabled || c.MaxExecutions == 0 || c.Period <= 0 {
		return nil
	}
	b := ratelimiter.NewSmoothBuilder[T](c.MaxExecutions, c.Period)
	if c.MaxWaitTime > 0 {
		b.WithMaxWaitTime(c.MaxWaitTime)
	}
	return b.Build()
}

func newTimeout[T any](c TimeoutConfig) failsafe.Policy[T] {
	if !c.Enabled || c.Timeout <= 0 {
		return nil
	}
	return timeout.NewBuilder[T](c.Timeout).Build()
}
