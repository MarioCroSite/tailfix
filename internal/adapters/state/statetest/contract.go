// Package statetest holds the behaviour every ports.StateStore must have, so
// the memory and PostgreSQL adapters are tested against the same contract.
package statetest

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Run executes the contract against stores built by newStore. Source names are
// unique per run so a shared database can be reused across runs.
func Run(t *testing.T, newStore func(t *testing.T) ports.StateStore) {
	t.Helper()
	ctx := context.Background()
	source := func(t *testing.T) string { return fmt.Sprintf("%s-%d", t.Name(), rand.Int64()) } //nolint:gosec // unique test names

	t.Run("CursorNotFound", func(t *testing.T) {
		s := newStore(t)
		_, found, err := s.LoadCursor(ctx, source(t))
		require.NoError(t, err)
		assert.False(t, found)
	})

	t.Run("CursorRoundTripNanoseconds", func(t *testing.T) {
		s := newStore(t)
		src := source(t)
		want := time.Unix(0, 1700000000123456789)
		require.NoError(t, s.SaveCursor(ctx, src, want))
		got, found, err := s.LoadCursor(ctx, src)
		require.NoError(t, err)
		require.True(t, found)
		assert.True(t, want.Equal(got))
		assert.Equal(t, want.UnixNano(), got.UnixNano())
	})

	t.Run("CursorOverwrite", func(t *testing.T) {
		s := newStore(t)
		src := source(t)
		require.NoError(t, s.SaveCursor(ctx, src, time.Unix(1, 0)))
		require.NoError(t, s.SaveCursor(ctx, src, time.Unix(2, 0)))
		got, _, err := s.LoadCursor(ctx, src)
		require.NoError(t, err)
		assert.Equal(t, int64(2), got.Unix())
	})

	t.Run("CursorsIsolatedBySource", func(t *testing.T) {
		s := newStore(t)
		a, b := source(t)+"a", source(t)+"b"
		require.NoError(t, s.SaveCursor(ctx, a, time.Unix(10, 0)))
		require.NoError(t, s.SaveCursor(ctx, b, time.Unix(20, 0)))
		gotA, _, _ := s.LoadCursor(ctx, a)
		gotB, _, _ := s.LoadCursor(ctx, b)
		assert.Equal(t, int64(10), gotA.Unix())
		assert.Equal(t, int64(20), gotB.Unix())
	})

	t.Run("LockExclusive", func(t *testing.T) {
		s := newStore(t)
		src := source(t)
		lock, err := s.AcquireSourceLock(ctx, src)
		require.NoError(t, err)

		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		_, err = s.AcquireSourceLock(short, src)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		lock.Release()
		within, cancel2 := context.WithTimeout(ctx, time.Second)
		defer cancel2()
		again, err := s.AcquireSourceLock(within, src)
		require.NoError(t, err)
		again.Release()
	})

	t.Run("ItemsRoundTrip", func(t *testing.T) {
		s := newStore(t)
		repo, sig := source(t), "sig"
		require.NoError(t, s.RecordItem(ctx, repo, sig, domain.ItemRef{Number: 5, URL: "u5", IsPR: false}))
		require.NoError(t, s.RecordItem(ctx, repo, sig, domain.ItemRef{Number: 3, URL: "u3", IsPR: true}))
		require.NoError(t, s.RecordItem(ctx, repo, sig, domain.ItemRef{Number: 3, URL: "u3", IsPR: true}))
		items, err := s.Items(ctx, repo, sig)
		require.NoError(t, err)
		assert.Equal(t, []domain.ItemRef{{Number: 3, URL: "u3", IsPR: true}, {Number: 5, URL: "u5", IsPR: false}}, items)
	})

	t.Run("ItemsIsolated", func(t *testing.T) {
		s := newStore(t)
		repo := source(t)
		require.NoError(t, s.RecordItem(ctx, repo, "a", domain.ItemRef{Number: 1, URL: "u", IsPR: true}))
		items, err := s.Items(ctx, repo, "b")
		require.NoError(t, err)
		assert.Empty(t, items)
		items, err = s.Items(ctx, repo+"x", "a")
		require.NoError(t, err)
		assert.Empty(t, items)
	})

	t.Run("BackoffRoundTrip", func(t *testing.T) {
		s := newStore(t)
		repo := source(t)
		_, found, err := s.Backoff(ctx, repo, "sig")
		require.NoError(t, err)
		assert.False(t, found)
		until := time.Unix(0, 1700000000123456789)
		require.NoError(t, s.SetBackoff(ctx, repo, "sig", domain.Backoff{Until: until, Failures: 3}))
		got, found, err := s.Backoff(ctx, repo, "sig")
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, until.UnixNano(), got.Until.UnixNano())
		assert.Equal(t, 3, got.Failures)
		require.NoError(t, s.SetBackoff(ctx, repo, "sig", domain.Backoff{Until: until}))
		got, _, err = s.Backoff(ctx, repo, "sig")
		require.NoError(t, err)
		assert.Zero(t, got.Failures)
	})

	t.Run("OccurrencesAccumulate", func(t *testing.T) {
		s := newStore(t)
		repo := source(t)
		require.NoError(t, s.RecordOccurrences(ctx, repo, "sig", 2, time.Unix(100, 0)))
		require.NoError(t, s.RecordOccurrences(ctx, repo, "sig", 3, time.Unix(200, 0)))
		require.NoError(t, s.PruneOccurrences(ctx, time.Unix(150, 0)))
		require.NoError(t, s.PruneOccurrences(ctx, time.Unix(300, 0)))
		require.NoError(t, s.RecordOccurrences(ctx, repo, "sig", 1, time.Unix(400, 0)))
	})

	t.Run("TryLockExclusive", func(t *testing.T) {
		s := newStore(t)
		repo := source(t)
		release, ok, err := s.TryLockSignature(ctx, repo, "sig")
		require.NoError(t, err)
		require.True(t, ok)
		_, ok2, err := s.TryLockSignature(ctx, repo, "sig")
		require.NoError(t, err)
		assert.False(t, ok2)
		release()
		release3, ok3, err := s.TryLockSignature(ctx, repo, "sig")
		require.NoError(t, err)
		assert.True(t, ok3)
		release3()
	})

	watch := func(repo string) domain.CIWatch {
		started := time.Date(2026, 10, 25, 21, 5, 2, 123456000, time.UTC)
		return domain.CIWatch{
			Repo: repo, PRNumber: 57, Signature: "3f9a1c7d20be4e81", Branch: "bug/PAY-3f9a1c-x-2",
			LastSHA: "e4d91a0", Attempts: 1, Failures: 2, RerunDone: true, State: domain.WatchWatching,
			StartedAt: started, HeadSince: started.Add(7 * time.Minute), CheckedAt: started.Add(14 * time.Minute),
			History: []domain.CIAttempt{
				{Attempt: 1, At: started.Add(6 * time.Minute), FailedCheck: "build / test", Cause: "c1", Change: "ch1", Commit: "e4d91a0"},
				{Attempt: 2, At: started.Add(9 * time.Minute), FailedCheck: "lint", Cause: "c2", Change: "ch2", Commit: "f00"},
			},
		}
	}
	findWatch := func(t *testing.T, s ports.StateStore, state, repo string) (domain.CIWatch, bool) {
		t.Helper()
		ws, err := s.Watches(ctx, state)
		require.NoError(t, err)
		for _, w := range ws {
			if w.Repo == repo {
				return w, true
			}
		}
		return domain.CIWatch{}, false
	}
	assertSameWatch := func(t *testing.T, want, got domain.CIWatch) {
		t.Helper()
		assert.WithinDuration(t, want.StartedAt, got.StartedAt, time.Millisecond)
		assert.WithinDuration(t, want.CheckedAt, got.CheckedAt, time.Millisecond)
		assert.WithinDuration(t, want.HeadSince, got.HeadSince, time.Millisecond)
		require.Len(t, got.History, len(want.History))
		for i := range want.History {
			assert.WithinDuration(t, want.History[i].At, got.History[i].At, time.Millisecond)
			got.History[i].At = want.History[i].At
		}
		got.StartedAt, got.CheckedAt, got.HeadSince = want.StartedAt, want.CheckedAt, want.HeadSince
		assert.Equal(t, want, got)
	}

	t.Run("WatchRoundTrip", func(t *testing.T) {
		s := newStore(t)
		w := watch(source(t))
		created, err := s.CreateWatchIfAbsent(ctx, w)
		require.NoError(t, err)
		assert.True(t, created)
		got, ok := findWatch(t, s, domain.WatchWatching, w.Repo)
		require.True(t, ok)
		assertSameWatch(t, w, got)
	})

	t.Run("CreateIfAbsentKeepsExisting", func(t *testing.T) {
		s := newStore(t)
		w := watch(source(t))
		_, err := s.CreateWatchIfAbsent(ctx, w)
		require.NoError(t, err)
		other := w
		other.LastSHA, other.Attempts, other.History = "zzz", 0, nil
		created, err := s.CreateWatchIfAbsent(ctx, other)
		require.NoError(t, err)
		assert.False(t, created)
		got, _ := findWatch(t, s, domain.WatchWatching, w.Repo)
		assert.Equal(t, "e4d91a0", got.LastSHA)
		assert.Len(t, got.History, 2)
	})

	t.Run("SaveWatchUpdates", func(t *testing.T) {
		s := newStore(t)
		w := watch(source(t))
		_, err := s.CreateWatchIfAbsent(ctx, w)
		require.NoError(t, err)
		w.Attempts, w.Failures, w.State = 3, 5, domain.WatchGaveUp
		w.History = append(w.History, domain.CIAttempt{Attempt: 3, At: w.StartedAt, Cause: "c3"})
		require.NoError(t, s.SaveWatch(ctx, w))
		_, stillWatching := findWatch(t, s, domain.WatchWatching, w.Repo)
		assert.False(t, stillWatching)
		got, ok := findWatch(t, s, domain.WatchGaveUp, w.Repo)
		require.True(t, ok)
		assert.Equal(t, 3, got.Attempts)
		assert.Equal(t, 5, got.Failures)
		assert.Len(t, got.History, 3)
	})

	t.Run("PruneWatches", func(t *testing.T) {
		s := newStore(t)
		old := watch(source(t))
		old.State, old.CheckedAt = domain.WatchPassed, time.Unix(1000, 0)
		active := watch(source(t) + "b")
		active.CheckedAt = time.Unix(1000, 0)
		require.NoError(t, s.SaveWatch(ctx, old))
		require.NoError(t, s.SaveWatch(ctx, active))
		require.NoError(t, s.PruneWatches(ctx, time.Unix(2000, 0)))
		_, oldLeft := findWatch(t, s, domain.WatchPassed, old.Repo)
		assert.False(t, oldLeft)
		_, activeLeft := findWatch(t, s, domain.WatchWatching, active.Repo)
		assert.True(t, activeLeft, "active watches are never pruned")
	})

	t.Run("LockAliveWhileHeld", func(t *testing.T) {
		s := newStore(t)
		lock, err := s.AcquireSourceLock(ctx, source(t))
		require.NoError(t, err)
		defer lock.Release()
		assert.NoError(t, lock.Alive(ctx))
	})
}
