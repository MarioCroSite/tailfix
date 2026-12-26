package ports

import (
	"context"

	"github.com/MarioCroSite/tailfix/internal/domain"
)

// PRTarget publishes a change set as a draft pull request.
type PRTarget interface {
	OpenDraftPR(ctx context.Context, cs domain.ChangeSet) (domain.ItemRef, error)
}
