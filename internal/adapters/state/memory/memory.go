// Package memory is an in-process ports.StateStore: state lives only as long
// as the process, as before persistent state existed.
package memory

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

// Store is a mutex-guarded in-memory state store.
type Store struct {
	mu          sync.Mutex
	cursors     map[string]time.Time
	locks       map[string]chan struct{}
	items       map[sigKey]map[int]domain.ItemRef
	backoff     map[sigKey]domain.Backoff
	occurrences map[sigKey]occurrence
	sigLocks    map[sigKey]bool
	watches     map[watchKey]domain.CIWatch
}

type watchKey struct {
	repo string
	pr   int
}

type sigKey struct{ repo, sig string }

type occurrence struct {
	first, last time.Time
	total       int64
}

// New returns an empty store.
func New() *Store {
	return &Store{
		cursors: map[string]time.Time{}, locks: map[string]chan struct{}{},
		items: map[sigKey]map[int]domain.ItemRef{}, backoff: map[sigKey]domain.Backoff{},
		occurrences: map[sigKey]occurrence{}, sigLocks: map[sigKey]bool{},
		watches: map[watchKey]domain.CIWatch{},
	}
}

// RecordItem remembers a PR or issue opened for a signature.
func (s *Store) RecordItem(_ context.Context, repo, sig string, item domain.ItemRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sigKey{repo, sig}
	if s.items[k] == nil {
		s.items[k] = map[int]domain.ItemRef{}
	}
	s.items[k][item.Number] = item
	return nil
}

// Items returns the PRs and issues known for a signature.
func (s *Store) Items(_ context.Context, repo, sig string) ([]domain.ItemRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.ItemRef
	for _, it := range s.items[sigKey{repo, sig}] {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// SetBackoff stores how long a signature waits after a failed run.
func (s *Store) SetBackoff(_ context.Context, repo, sig string, b domain.Backoff) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backoff[sigKey{repo, sig}] = b
	return nil
}

// Backoff returns the stored wait of a signature, if any.
func (s *Store) Backoff(_ context.Context, repo, sig string) (domain.Backoff, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.backoff[sigKey{repo, sig}]
	return b, ok, nil
}

// RecordOccurrences adds to the occurrence count of a signature.
func (s *Store) RecordOccurrences(_ context.Context, repo, sig string, n int, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sigKey{repo, sig}
	o, ok := s.occurrences[k]
	if !ok {
		o.first = at
	}
	o.last = at
	o.total += int64(n)
	s.occurrences[k] = o
	return nil
}

// PruneOccurrences deletes counts older than the given time.
func (s *Store) PruneOccurrences(_ context.Context, before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, o := range s.occurrences {
		if o.last.Before(before) {
			delete(s.occurrences, k)
		}
	}
	return nil
}

// TryLockSignature locks a signature without waiting; ok is false when it is taken.
func (s *Store) TryLockSignature(_ context.Context, repo, sig string) (func(), bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sigKey{repo, sig}
	if s.sigLocks[k] {
		return nil, false, nil
	}
	s.sigLocks[k] = true
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.sigLocks, k)
			s.mu.Unlock()
		})
	}, true, nil
}

// LoadCursor returns how far a log source was read.
func (s *Store) LoadCursor(_ context.Context, source string) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cursors[source]
	return c, ok, nil
}

// SaveCursor stores how far a log source was read.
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

// Close releases what the store holds.
func (s *Store) Close() error { return nil }

type lock struct {
	slot chan struct{}
	once sync.Once
}

func (l *lock) Alive(context.Context) error { return nil }

func (l *lock) Release() { l.once.Do(func() { <-l.slot }) }

func cloneWatch(w domain.CIWatch) domain.CIWatch {
	w.History = append([]domain.CIAttempt(nil), w.History...)
	return w
}

// CreateWatchIfAbsent starts watching the CI of a PR; it reports false when a watch exists.
func (s *Store) CreateWatchIfAbsent(_ context.Context, w domain.CIWatch) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := watchKey{w.Repo, w.PRNumber}
	if _, ok := s.watches[k]; ok {
		return false, nil
	}
	s.watches[k] = cloneWatch(w)
	return true, nil
}

// SaveWatch updates a CI watch.
func (s *Store) SaveWatch(_ context.Context, w domain.CIWatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watches[watchKey{w.Repo, w.PRNumber}] = cloneWatch(w)
	return nil
}

// Watches lists the CI watches in a state.
func (s *Store) Watches(_ context.Context, state string) ([]domain.CIWatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.CIWatch
	for _, w := range s.watches {
		if w.State == state {
			out = append(out, cloneWatch(w))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].PRNumber < out[j].PRNumber
	})
	return out, nil
}

// PruneWatches deletes finished watches older than the given time.
func (s *Store) PruneWatches(_ context.Context, before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, w := range s.watches {
		if w.State != domain.WatchWatching && w.CheckedAt.Before(before) {
			delete(s.watches, k)
		}
	}
	return nil
}
