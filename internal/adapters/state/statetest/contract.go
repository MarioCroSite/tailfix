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

	t.Run("LockAliveWhileHeld", func(t *testing.T) {
		s := newStore(t)
		lock, err := s.AcquireSourceLock(ctx, source(t))
		require.NoError(t, err)
		defer lock.Release()
		assert.NoError(t, lock.Alive(ctx))
	})
}
