package ports

import (
	"context"
	"time"
)

// StateStore keeps tailfix's own state across restarts. GitHub stays the source
// of truth for PR state; this store holds only what tailfix itself produces.
type StateStore interface {
	LoadCursor(ctx context.Context, source string) (cursor time.Time, found bool, err error)
	SaveCursor(ctx context.Context, source string, cursor time.Time) error
	// AcquireSourceLock blocks until this process owns source or ctx ends.
	AcquireSourceLock(ctx context.Context, source string) (SourceLock, error)
	Close() error
}

// SourceLock is exclusive ownership of one log source across tailfix instances.
type SourceLock interface {
	// Alive returns an error once ownership is lost; the holder must stop
	// reading the source and re-acquire the lock.
	Alive(ctx context.Context) error
	Release()
}
