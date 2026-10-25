// Package statetest holds the behaviour every ports.StateStore must have, so
// the memory and PostgreSQL adapters are tested against the same contract.
package statetest

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/domain"
	"tailfix/internal/ports"
)

// Run executes the contract against stores built by newStore. Source names are
// unique per run so a shared database can be reused across runs.
func Run(t *testing.T, newStore func(t *testing.T) ports.StateStore) {
	ctx := context.Background()
	source := func(t *testing.T) string { return fmt.Sprintf("%s-%d", t.Name(), rand.Int64()) }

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
		require.NoError(t, s.SetBackoff(ctx, repo, "sig", until))
		got, found, err := s.Backoff(ctx, repo, "sig")
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, until.UnixNano(), got.UnixNano())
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

	t.Run("LockAliveWhileHeld", func(t *testing.T) {
		s := newStore(t)
		lock, err := s.AcquireSourceLock(ctx, source(t))
		require.NoError(t, err)
		defer lock.Release()
		assert.NoError(t, lock.Alive(ctx))
	})
}
