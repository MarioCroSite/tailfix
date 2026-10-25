package ports

import (
	"context"
	"time"

	"tailfix/internal/domain"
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
	SetBackoff(ctx context.Context, repo, sig string, until time.Time) error
	Backoff(ctx context.Context, repo, sig string) (until time.Time, found bool, err error)
	RecordOccurrences(ctx context.Context, repo, sig string, n int, at time.Time) error
	PruneOccurrences(ctx context.Context, before time.Time) error
	// TryLockSignature is non-blocking; ok=false means another holder has it.
	TryLockSignature(ctx context.Context, repo, sig string) (release func(), ok bool, err error)
}

// SourceLock is exclusive ownership of one log source across tailfix instances.
type SourceLock interface {
	// Alive returns an error once ownership is lost; the holder must stop
	// reading the source and re-acquire the lock.
	Alive(ctx context.Context) error
	Release()
}
