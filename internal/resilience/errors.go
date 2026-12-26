package resilience

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/timeout"
)

// HTTPError reports a non-success HTTP status from an upstream API.
// Adapters return it so the retry policy can tell transient failures from
// permanent ones.
type HTTPError struct {
	Op         string
	StatusCode int
	Detail     string // the API's own error message, "" if none
}

const (
	maxErrorBody   = 8 << 10
	maxErrorDetail = 300
)

// NewHTTPError builds an HTTPError from a failed response, reading the reason
// the API gave. It does not close the body.
func NewHTTPError(op string, resp *http.Response) *HTTPError {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return &HTTPError{Op: op, StatusCode: resp.StatusCode, Detail: errorDetail(raw)}
}

// errorDetail extracts the message of a GitHub ({"message","errors"}) or
// Anthropic ({"error":{"message"}}) error, or a short plain-text body (Loki).
func errorDetail(raw []byte) string {
	var doc struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	text := ""
	if err := json.Unmarshal(raw, &doc); err == nil {
		parts := []string{doc.Message, doc.Error.Message}
		for _, e := range doc.Errors {
			parts = append(parts, e.Message)
		}
		text = strings.Join(parts, " ")
	} else if s := strings.TrimSpace(string(raw)); !strings.HasPrefix(s, "<") && !strings.HasPrefix(s, "{") {
		text = s
	}
	text = strings.Join(strings.Fields(strings.ToValidUTF8(text, "")), " ")
	if r := []rune(text); len(r) > maxErrorDetail {
		text = string(r[:maxErrorDetail]) + "…"
	}
	return text
}

func (e *HTTPError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("%s returned %d: %s", e.Op, e.StatusCode, e.Detail)
	}
	return fmt.Sprintf("%s returned %d", e.Op, e.StatusCode)
}

// Is lets a throttled or failing service match ports.ErrUnavailable.
func (e *HTTPError) Is(target error) bool {
	return target == ports.ErrUnavailable && e.transient()
}

func (e *HTTPError) transient() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError
}

// IsRetryable reports whether err is worth retrying: HTTP 429 and 5xx,
// per-attempt timeouts, and transport errors. Everything else — other 4xx,
// decode errors, truncated output — fails fast.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if httpErr, ok := errors.AsType[*HTTPError](err); ok {
		return httpErr.transient()
	}
	if errors.Is(err, timeout.ErrExceeded) {
		return true
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return !errors.Is(err, context.Canceled)
	}
	return false
}

// MarkOutage makes err match ports.ErrUnavailable when the upstream is
// unavailable or throttling. The message and the wrapped errors stay the same.
func MarkOutage(err error) error {
	if errors.Is(err, ports.ErrUnavailable) || !isOutage(err) {
		return err
	}
	return &outageError{err}
}

func isOutage(err error) bool {
	if errors.Is(err, circuitbreaker.ErrOpen) || errors.Is(err, ratelimiter.ErrExceeded) {
		return true
	}
	// A timeout is not an outage: the model may have been working until then.
	return IsRetryable(err) && !IsTimeout(err)
}

type outageError struct{ err error }

func (e *outageError) Error() string   { return e.err.Error() }
func (e *outageError) Unwrap() []error { return []error{e.err, ports.ErrUnavailable} }

// IsTimeout reports an attempt that ran out of time.
func IsTimeout(err error) bool {
	var urlErr *url.Error
	return errors.Is(err, timeout.ErrExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &urlErr) && urlErr.Timeout())
}
