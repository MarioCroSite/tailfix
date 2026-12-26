// Package dedup decides whether an error signature needs a new PR or issue,
// from the state of the tailfix items already on GitHub.
package dedup

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/MarioCroSite/tailfix/internal/ports"
)

// skipCacheTTL bounds GitHub calls while an error keeps recurring.
const skipCacheTTL = 5 * time.Minute

// Decision is the outcome for one signature.
type Decision struct {
	Proceed  bool
	Reason   string             // why it was skipped
	Attempt  int                // len(items)+1 when proceeding
	Previous *ports.TrackedItem // most recent item, nil if none
}

// Decide applies the agreed rules: an ignore label on any item silences the
// signature; an open latest item (PR or issue) means skip; otherwise proceed,
// numbering the attempt after the items that came before.
func Decide(items []ports.TrackedItem, ignoreLabel string) Decision {
	var latest *ports.TrackedItem
	for i := range items {
		it := &items[i]
		if slices.Contains(it.Labels, ignoreLabel) {
			return Decision{Reason: fmt.Sprintf("ignored via label %q on #%d", ignoreLabel, it.Ref.Number)}
		}
		if latest == nil || it.Ref.Number > latest.Ref.Number {
			latest = it
		}
	}
	if latest != nil && latest.Open {
		kind := "issue"
		if latest.Ref.IsPR {
			kind = "PR"
		}
		return Decision{Reason: fmt.Sprintf("open %s #%d", kind, latest.Ref.Number)}
	}
	d := Decision{Proceed: true, Attempt: len(items) + 1}
	if latest != nil {
		prev := *latest
		d.Previous = &prev
	}
	return d
}

// Checker looks up a signature's items (state store mapping first, label
// scan as fallback) and caches skip decisions briefly.
type Checker struct {
	tracker     ports.IssueTracker
	store       ports.StateStore
	repo        string
	label       string
	ignoreLabel string
	now         func() time.Time

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	d       Decision
	expires time.Time
}

// NewChecker returns a checker for one repository; a nil now means time.Now.
func NewChecker(t ports.IssueTracker, s ports.StateStore, repo, label, ignoreLabel string, now func() time.Time) *Checker {
	if now == nil {
		now = time.Now
	}
	return &Checker{tracker: t, store: s, repo: repo, label: label, ignoreLabel: ignoreLabel, now: now, cache: map[string]cached{}}
}

// Check returns the decision, served from cache for recent skips.
func (c *Checker) Check(ctx context.Context, sigKey string) (Decision, error) {
	c.mu.Lock()
	if e, ok := c.cache[sigKey]; ok && c.now().Before(e.expires) {
		c.mu.Unlock()
		return e.d, nil
	}
	c.mu.Unlock()
	return c.Fresh(ctx, sigKey)
}

// Fresh bypasses the cache; used right before opening a PR or issue.
func (c *Checker) Fresh(ctx context.Context, sigKey string) (Decision, error) {
	items, err := c.items(ctx, sigKey)
	if err != nil {
		return Decision{}, err
	}
	d := Decide(items, c.ignoreLabel)
	c.mu.Lock()
	if d.Proceed {
		delete(c.cache, sigKey)
	} else {
		c.cache[sigKey] = cached{d: d, expires: c.now().Add(skipCacheTTL)}
	}
	c.mu.Unlock()
	return d, nil
}

func (c *Checker) items(ctx context.Context, sigKey string) ([]ports.TrackedItem, error) {
	known, err := c.store.Items(ctx, c.repo, sigKey)
	if err != nil {
		return nil, fmt.Errorf("dedup: stored items: %w", err)
	}
	if len(known) > 0 {
		numbers := make([]int, 0, len(known))
		for _, k := range known {
			numbers = append(numbers, k.Number)
		}
		items, err := c.tracker.GetItems(ctx, numbers)
		if err != nil {
			return nil, fmt.Errorf("dedup: get items: %w", err)
		}
		// Stored items deleted on GitHub fall through to the label scan.
		if len(items) > 0 {
			return items, nil
		}
	}
	items, err := c.tracker.FindBySignature(ctx, c.label, sigKey)
	if err != nil {
		return nil, fmt.Errorf("dedup: label scan: %w", err)
	}
	for _, it := range items {
		if err := c.store.RecordItem(ctx, c.repo, sigKey, it.Ref); err != nil {
			return nil, fmt.Errorf("dedup: record item: %w", err)
		}
	}
	return items, nil
}
