package ports

import (
	"context"
	"errors"
)

// ErrUnavailable marks an error from a service that is down or throttling.
// Adapters attach it, so use cases need not know HTTP or a retry library.
var ErrUnavailable = errors.New("service unavailable")

// IsOutage reports an error that passes by itself: the service is unavailable
// or the call was cancelled. No answer was produced or billed.
func IsOutage(err error) bool {
	return errors.Is(err, ErrUnavailable) || errors.Is(err, context.Canceled)
}
