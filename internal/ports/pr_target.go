package ports

import (
	"context"

	"tailfix/internal/domain"
)

type PRTarget interface {
	OpenDraftPR(ctx context.Context, patch domain.Patch) (prURL string, err error)
}
