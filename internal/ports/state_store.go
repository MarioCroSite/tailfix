package ports

import (
	"context"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
)

// StateStore keeps tailfix's own state across restarts. GitHub stays the source
// of truth for PR state; this store holds only what tailfix itself produces.
type StateStore interface {
	LoadCursor(ctx context.Context, source string) (cursor time.Time, found bool, err error)
	SaveCursor(ctx context.Context, source string, cursor time.Time) error
	// AcquireSourceLock blocks until this process owns source or ctx ends.
	AcquireSourceLock(ctx context.Context, source string) (SourceLock, error)
	Close() error

	// Signature state, keyed by target repo and signature key.
	RecordItem(ctx context.Context, repo, sig string, item domain.ItemRef) error
	Items(ctx context.Context, repo, sig string) ([]domain.ItemRef, error) // ascending Number
	SetBackoff(ctx context.Context, repo, sig string, b domain.Backoff) error
	Backoff(ctx context.Context, repo, sig string) (b domain.Backoff, found bool, err error)
	RecordOccurrences(ctx context.Context, repo, sig string, n int, at time.Time) error
	PruneOccurrences(ctx context.Context, before time.Time) error
	// TryLockSignature is non-blocking; ok=false means another holder has it.
	TryLockSignature(ctx context.Context, repo, sig string) (release func(), ok bool, err error)

	// CI watches, keyed by repo and PR number.
	CreateWatchIfAbsent(ctx context.Context, w domain.CIWatch) (created bool, err error)
	SaveWatch(ctx context.Context, w domain.CIWatch) error
	Watches(ctx context.Context, state string) ([]domain.CIWatch, error)
	// PruneWatches deletes terminal watches last checked before the given time.
	PruneWatches(ctx context.Context, before time.Time) error
}

// SourceLock is exclusive ownership of one log source across tailfix instances.
type SourceLock interface {
	// Alive returns an error once ownership is lost; the holder must stop
	// reading the source and re-acquire the lock.
	Alive(ctx context.Context) error
	Release()
}
