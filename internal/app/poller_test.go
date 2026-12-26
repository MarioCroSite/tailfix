package app

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/state/memory"
	"github.com/MarioCroSite/tailfix/internal/domain"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeVisitor struct {
	mu     sync.Mutex
	visits []domain.CIWatch
}

func (f *fakeVisitor) Visit(_ context.Context, w domain.CIWatch) (domain.CIWatch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.visits = append(f.visits, w)
	w.Attempts++
	return w, nil
}

func (f *fakeVisitor) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.visits) }

func newTestPoller(store *memory.Store, v visitor, clock *testClock) *poller {
	return newPoller(store, func(repo string) visitor {
		if repo == "o/r" {
			return v
		}
		return nil
	}, time.Minute, make(chan struct{}, 5), clock.now, slog.New(slog.DiscardHandler))
}

func TestPollerVisitsDueWatches(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)}
	store := memory.New()
	ctx := context.Background()
	due := domain.CIWatch{Repo: "o/r", PRNumber: 1, State: domain.WatchWatching, CheckedAt: clock.now().Add(-2 * time.Minute)}
	notDue := domain.CIWatch{Repo: "o/r", PRNumber: 2, State: domain.WatchWatching, CheckedAt: clock.now().Add(-10 * time.Second)}
	otherRepo := domain.CIWatch{Repo: "x/y", PRNumber: 3, State: domain.WatchWatching}
	for _, w := range []domain.CIWatch{due, notDue, otherRepo} {
		require.NoError(t, store.SaveWatch(ctx, w))
	}
	v := &fakeVisitor{}
	p := newTestPoller(store, v, clock)
	p.tick(ctx)
	p.wait()
	require.Equal(t, 1, v.count())
	assert.Equal(t, 1, v.visits[0].PRNumber)
	ws, _ := store.Watches(ctx, domain.WatchWatching)
	for _, w := range ws {
		if w.PRNumber == 1 {
			assert.Equal(t, 1, w.Attempts, "the visited watch is saved")
		}
	}
}

func TestPollerResumesStoredWatch(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)}
	store := memory.New()
	require.NoError(t, store.SaveWatch(context.Background(), domain.CIWatch{Repo: "o/r", PRNumber: 7, State: domain.WatchWatching,
		Attempts: 2, History: []domain.CIAttempt{{Attempt: 1}, {Attempt: 2}}}))
	v := &fakeVisitor{}
	p := newTestPoller(store, v, clock)
	p.tick(context.Background())
	p.wait()
	require.Equal(t, 1, v.count())
	assert.Equal(t, 2, v.visits[0].Attempts)
	assert.Len(t, v.visits[0].History, 2)
}

func TestPollerSkipsLockedWatch(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)}
	store := memory.New()
	require.NoError(t, store.SaveWatch(context.Background(), domain.CIWatch{Repo: "o/r", PRNumber: 7, State: domain.WatchWatching}))
	release, ok, err := store.TryLockSignature(context.Background(), "o/r", "ci-watch:7")
	require.NoError(t, err)
	require.True(t, ok)
	defer release()
	v := &fakeVisitor{}
	p := newTestPoller(store, v, clock)
	p.tick(context.Background())
	p.wait()
	assert.Zero(t, v.count())
}

type blockingVisitor struct {
	fakeVisitor
	release chan struct{}
	delay   time.Duration
}

func (b *blockingVisitor) Visit(ctx context.Context, w domain.CIWatch) (domain.CIWatch, error) {
	if b.release != nil {
		<-b.release
	}
	time.Sleep(b.delay)
	return b.fakeVisitor.Visit(ctx, w)
}

func TestPollerDoesNotVisitInFlightWatchTwice(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)}
	store := memory.New()
	require.NoError(t, store.SaveWatch(context.Background(), domain.CIWatch{Repo: "o/r", PRNumber: 7, State: domain.WatchWatching}))
	v := &blockingVisitor{release: make(chan struct{})}
	p := newTestPoller(store, v, clock)
	p.tick(context.Background())
	p.tick(context.Background()) // the first visit is still running
	close(v.release)
	p.wait()
	assert.Equal(t, 1, v.count())
}

func TestPollerTakesSlotBeforeLock(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)}
	cs := &concurrencyStore{Store: memory.New()}
	for pr := 1; pr <= 3; pr++ {
		require.NoError(t, cs.SaveWatch(context.Background(), domain.CIWatch{Repo: "o/r", PRNumber: pr, State: domain.WatchWatching}))
	}
	v := &blockingVisitor{delay: 30 * time.Millisecond}
	p := newPoller(cs, func(string) visitor { return v }, time.Minute, make(chan struct{}, 1), clock.now, slog.New(slog.DiscardHandler))
	p.tick(context.Background())
	p.wait()
	assert.Equal(t, 3, v.count())
	assert.Equal(t, 1, cs.maxActive, "watch locks (DB connections) are taken only inside a slot")
}

// staleListStore returns an outdated watch list on the first call, as if
// another instance advanced the watch between listing and locking.
type staleListStore struct {
	*memory.Store
	mu    sync.Mutex
	stale []domain.CIWatch
}

func (s *staleListStore) Watches(ctx context.Context, state string) ([]domain.CIWatch, error) {
	s.mu.Lock()
	stale := s.stale
	s.stale = nil
	s.mu.Unlock()
	if stale != nil {
		return stale, nil
	}
	return s.Store.Watches(ctx, state)
}

func TestPollerRereadsWatchAfterLock(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)}
	store := &staleListStore{Store: memory.New(),
		stale: []domain.CIWatch{{Repo: "o/r", PRNumber: 7, State: domain.WatchWatching, LastSHA: "old"}}}
	require.NoError(t, store.SaveWatch(context.Background(), domain.CIWatch{Repo: "o/r", PRNumber: 7, State: domain.WatchWatching, LastSHA: "new"}))
	v := &fakeVisitor{}
	p := newPoller(store, func(string) visitor { return v }, time.Minute, make(chan struct{}, 5), clock.now, slog.New(slog.DiscardHandler))
	p.tick(context.Background())
	p.wait()
	require.Equal(t, 1, v.count())
	assert.Equal(t, "new", v.visits[0].LastSHA)
}

func TestPollerBacksOffAfterFailures(t *testing.T) {
	now := time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)
	cases := []struct {
		failures int
		checked  time.Duration // ago
		want     int
	}{{0, time.Minute, 1}, {1, time.Minute, 0}, {1, 2 * time.Minute, 1}, {4, 15 * time.Minute, 0}, {4, 16 * time.Minute, 1}}
	for _, tc := range cases {
		store := memory.New()
		require.NoError(t, store.SaveWatch(context.Background(), domain.CIWatch{Repo: "o/r", PRNumber: 7, State: domain.WatchWatching,
			Failures: tc.failures, CheckedAt: now.Add(-tc.checked)}))
		v := &fakeVisitor{}
		p := newTestPoller(store, v, &testClock{t: now})
		p.tick(context.Background())
		p.wait()
		assert.Equal(t, tc.want, v.count(), "%d failures, checked %s ago", tc.failures, tc.checked)
	}
}

type deadlineVisitor struct {
	fakeVisitor
	hasDeadline bool
}

func (d *deadlineVisitor) Visit(ctx context.Context, w domain.CIWatch) (domain.CIWatch, error) {
	_, d.hasDeadline = ctx.Deadline()
	return d.fakeVisitor.Visit(ctx, w)
}

func TestPollerBoundsAVisit(t *testing.T) {
	store := memory.New()
	require.NoError(t, store.SaveWatch(context.Background(), domain.CIWatch{Repo: "o/r", PRNumber: 7, State: domain.WatchWatching}))
	v := &deadlineVisitor{}
	p := newTestPoller(store, v, &testClock{t: time.Now()})
	p.visitTimeout = time.Minute
	p.tick(context.Background())
	p.wait()
	require.Equal(t, 1, v.count())
	assert.True(t, v.hasDeadline, "a visit holds a pipeline slot and must end")
}
