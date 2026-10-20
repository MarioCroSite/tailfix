package ports

import (
	"context"

	"tailfix/internal/domain"
)

type LogSource interface {
	Events(ctx context.Context) (<-chan domain.LogEvent, error)
}
