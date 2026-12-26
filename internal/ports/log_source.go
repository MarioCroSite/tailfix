package ports

import (
	"context"

	"github.com/MarioCroSite/tailfix/internal/domain"
)

// LogSource streams log events until ctx ends.
type LogSource interface {
	Events(ctx context.Context) (<-chan domain.LogEvent, error)
}
