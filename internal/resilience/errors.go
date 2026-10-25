package resilience

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/failsafe-go/failsafe-go/timeout"
)

// HTTPError reports a non-success HTTP status from an upstream API.
// Adapters return it so the retry policy can tell transient failures from
// permanent ones.
type HTTPError struct {
	Op         string
	StatusCode int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s returned %d", e.Op, e.StatusCode)
}

// IsRetryable reports whether err is worth retrying: HTTP 429 and 5xx,
// per-attempt timeouts, and transport errors. Everything else — other 4xx,
// decode errors, truncated output — fails fast.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == 429 || httpErr.StatusCode >= 500
	}
	if errors.Is(err, timeout.ErrExceeded) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return !errors.Is(err, context.Canceled)
	}
	return false
}
