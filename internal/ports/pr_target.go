package ports

import (
	"context"

	"tailfix/internal/domain"
)

type PRTarget interface {
	OpenDraftPR(ctx context.Context, cs domain.ChangeSet) (prURL string, err error)
}
