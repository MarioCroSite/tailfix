package dedup_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/state/memory"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/usecases/dedup"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pr(n int, open, merged bool, labels ...string) ports.TrackedItem {
	return ports.TrackedItem{Ref: domain.ItemRef{Number: n, URL: "u", IsPR: true}, Open: open, Merged: merged, Labels: labels}
}

func issue(n int, open bool, labels ...string) ports.TrackedItem {
	return ports.TrackedItem{Ref: domain.ItemRef{Number: n, URL: "u"}, Open: open, Labels: labels}
}

func TestDecideTable(t *testing.T) {
	cases := []struct {
		name     string
		items    []ports.TrackedItem
		proceed  bool
		attempt  int
		previous int
	}{
		{"none", nil, true, 1, 0},
		{"open PR", []ports.TrackedItem{pr(1, true, false)}, false, 0, 0},
		{"merged PR", []ports.TrackedItem{pr(1, false, true)}, true, 2, 1},
		{"closed unmerged PR", []ports.TrackedItem{pr(1, false, false)}, true, 2, 1},
		{"open issue", []ports.TrackedItem{issue(1, true)}, false, 0, 0},
		{"closed issue", []ports.TrackedItem{issue(1, false)}, true, 2, 1},
		{"closed PR then open issue", []ports.TrackedItem{pr(3, false, false), issue(5, true)}, false, 0, 0},
		{"ignore label on an old item", []ports.TrackedItem{pr(2, false, false, "tailfix", "tailfix:ignore"), pr(4, false, true)}, false, 0, 0},
		{"three closed", []ports.TrackedItem{pr(5, false, true), issue(2, false), pr(9, false, false)}, true, 4, 9},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := dedup.Decide(tc.items, "tailfix:ignore")
			assert.Equal(t, tc.proceed, d.Proceed)
			if !tc.proceed {
				assert.NotEmpty(t, d.Reason)
				return
			}
			assert.Equal(t, tc.attempt, d.Attempt)
			if tc.previous == 0 {
				assert.Nil(t, d.Previous)
			} else {
				require.NotNil(t, d.Previous)
				assert.Equal(t, tc.previous, d.Previous.Ref.Number)
			}
		})
	}
}

type fakeTracker struct {
	byNumber  map[int]ports.TrackedItem
	scan      []ports.TrackedItem
	err       error
	getCalls  int
	scanCalls int
}

func (f *fakeTracker) FindBySignature(context.Context, string, string) ([]ports.TrackedItem, error) {
	f.scanCalls++
	return f.scan, f.err
}

func (f *fakeTracker) GetItems(_ context.Context, numbers []int) ([]ports.TrackedItem, error) {
	f.getCalls++
	if f.err != nil {
		return nil, f.err
	}
	var out []ports.TrackedItem
	for _, n := range numbers {
		if it, ok := f.byNumber[n]; ok {
			out = append(out, it)
		}
	}
	return out, nil
}

func (f *fakeTracker) OpenIssue(context.Context, ports.IssueRequest) (domain.ItemRef, error) {
	return domain.ItemRef{}, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newChecker(tr *fakeTracker, store ports.StateStore, c *clock) *dedup.Checker {
	return dedup.NewChecker(tr, store, "o/r", "tailfix", "tailfix:ignore", c.now)
}

func TestCheckerUsesStoredMappingWithoutLabel(t *testing.T) {
	store := memory.New()
	require.NoError(t, store.RecordItem(context.Background(), "o/r", "sig", domain.ItemRef{Number: 7, IsPR: true}))
	tr := &fakeTracker{byNumber: map[int]ports.TrackedItem{7: pr(7, true, false)}}
	d, err := newChecker(tr, store, &clock{}).Check(context.Background(), "sig")
	require.NoError(t, err)
	assert.False(t, d.Proceed)
	assert.Zero(t, tr.scanCalls)
}

func TestCheckerFallsBackToLabelScanAndRecords(t *testing.T) {
	store := memory.New()
	tr := &fakeTracker{scan: []ports.TrackedItem{pr(4, false, true)}}
	d, err := newChecker(tr, store, &clock{}).Check(context.Background(), "sig")
	require.NoError(t, err)
	assert.True(t, d.Proceed)
	assert.Equal(t, 2, d.Attempt)
	items, _ := store.Items(context.Background(), "o/r", "sig")
	require.Len(t, items, 1)
	assert.Equal(t, 4, items[0].Number)
}

func TestCheckerCachesSkip(t *testing.T) {
	store := memory.New()
	tr := &fakeTracker{scan: []ports.TrackedItem{pr(1, true, false)}, byNumber: map[int]ports.TrackedItem{1: pr(1, true, false)}}
	c := &clock{t: time.Unix(0, 0)}
	ch := newChecker(tr, store, c)
	_, err := ch.Check(context.Background(), "sig")
	require.NoError(t, err)
	_, err = ch.Check(context.Background(), "sig")
	require.NoError(t, err)
	assert.Equal(t, 1, tr.scanCalls+tr.getCalls)
	c.t = c.t.Add(6 * time.Minute)
	_, err = ch.Check(context.Background(), "sig")
	require.NoError(t, err)
	assert.Equal(t, 2, tr.scanCalls+tr.getCalls)
}

func TestCheckerDoesNotCacheProceed(t *testing.T) {
	tr := &fakeTracker{}
	ch := newChecker(tr, memory.New(), &clock{})
	_, _ = ch.Check(context.Background(), "sig")
	_, _ = ch.Check(context.Background(), "sig")
	assert.Equal(t, 2, tr.scanCalls)
}

func TestCheckerFreshBypassesCache(t *testing.T) {
	tr := &fakeTracker{scan: []ports.TrackedItem{pr(1, true, false)}, byNumber: map[int]ports.TrackedItem{1: pr(1, true, false)}}
	ch := newChecker(tr, memory.New(), &clock{})
	_, _ = ch.Check(context.Background(), "sig")
	d, err := ch.Fresh(context.Background(), "sig")
	require.NoError(t, err)
	assert.False(t, d.Proceed)
	assert.Equal(t, 2, tr.scanCalls+tr.getCalls)
}

func TestCheckerPropagatesErrors(t *testing.T) {
	tr := &fakeTracker{err: errors.New("github down")}
	ch := newChecker(tr, memory.New(), &clock{})
	_, err := ch.Check(context.Background(), "sig")
	require.Error(t, err)
	tr.err = nil
	d, err := ch.Check(context.Background(), "sig")
	require.NoError(t, err)
	assert.True(t, d.Proceed, "errors are not cached")
}

func TestCheckerRescansWhenStoredItemsAreGone(t *testing.T) {
	store := memory.New()
	require.NoError(t, store.RecordItem(context.Background(), "o/r", "sig", domain.ItemRef{Number: 3, IsPR: true}))
	tr := &fakeTracker{scan: []ports.TrackedItem{pr(8, true, false)}}
	d, err := newChecker(tr, store, &clock{}).Check(context.Background(), "sig")
	require.NoError(t, err)
	assert.False(t, d.Proceed, "#3 was deleted on GitHub; the scan finds the open #8")
	assert.Equal(t, 1, tr.scanCalls)
}
