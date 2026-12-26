package resilience_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"

	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
	"github.com/stretchr/testify/assert"
	"tailfix/internal/resilience"
)

func TestIsRetryable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"429", &resilience.HTTPError{Op: "x", StatusCode: 429}, true},
		{"500", &resilience.HTTPError{Op: "x", StatusCode: 500}, true},
		{"529 overloaded", fmt.Errorf("wrap: %w", &resilience.HTTPError{Op: "x", StatusCode: 529}), true},
		{"400", &resilience.HTTPError{Op: "x", StatusCode: 400}, false},
		{"403", &resilience.HTTPError{Op: "x", StatusCode: 403}, false},
		{"422", &resilience.HTTPError{Op: "x", StatusCode: 422}, false},
		{"timeout policy", timeout.ErrExceeded, true},
		{"transport", &url.Error{Op: "Post", URL: "u", Err: errors.New("connection refused")}, true},
		{"ctx canceled", &url.Error{Op: "Post", URL: "u", Err: context.Canceled}, false},
		{"plain", errors.New("decode failed"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resilience.IsRetryable(tc.err))
		})
	}
}

func TestHTTPErrorMessage(t *testing.T) {
	err := &resilience.HTTPError{Op: "github create ref", StatusCode: 403}
	assert.Equal(t, "github create ref returned 403", err.Error())
}

func TestIsOutage(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"429", &resilience.HTTPError{StatusCode: 429}, true},
		{"529 wrapped", fmt.Errorf("w: %w", &resilience.HTTPError{StatusCode: 529}), true},
		{"400", &resilience.HTTPError{StatusCode: 400}, false},
		{"circuit open", circuitbreaker.ErrOpen, true},
		{"rate limiter", ratelimiter.ErrExceeded, true},
		{"connection refused", &url.Error{Op: "Post", URL: "u", Err: errors.New("connection refused")}, true},
		{"shutdown", fmt.Errorf("w: %w", context.Canceled), true},
		// The model may have been working, and been billed, until the timeout.
		{"attempt timeout", timeout.ErrExceeded, false},
		{"deadline", &url.Error{Op: "Post", URL: "u", Err: context.DeadlineExceeded}, false},
		{"decode", errors.New("decode failed"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, resilience.IsOutage(tc.err)) })
	}
}
