// Package memory is an in-process ports.StateStore: state lives only as long
// as the process, as before persistent state existed.
package memory

import (
	"context"
	"sync"
	"time"

	"tailfix/internal/ports"
)

// Store is a mutex-guarded in-memory state store.
type Store struct {
	mu      sync.Mutex
	cursors map[string]time.Time
	locks   map[string]chan struct{}
}

func New() *Store {
	return &Store{cursors: map[string]time.Time{}, locks: map[string]chan struct{}{}}
}

func (s *Store) LoadCursor(_ context.Context, source string) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cursors[source]
	return c, ok, nil
}

func (s *Store) SaveCursor(_ context.Context, source string, cursor time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors[source] = cursor
	return nil
}

// AcquireSourceLock uses a one-slot channel per source as a cancellable mutex.
func (s *Store) AcquireSourceLock(ctx context.Context, source string) (ports.SourceLock, error) {
	s.mu.Lock()
	slot, ok := s.locks[source]
	if !ok {
		slot = make(chan struct{}, 1)
		s.locks[source] = slot
	}
	s.mu.Unlock()
	select {
	case slot <- struct{}{}:
		return &lock{slot: slot}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Store) Close() error { return nil }

type lock struct {
	slot chan struct{}
	once sync.Once
}

func (l *lock) Alive(context.Context) error { return nil }

func (l *lock) Release() { l.once.Do(func() { <-l.slot }) }
