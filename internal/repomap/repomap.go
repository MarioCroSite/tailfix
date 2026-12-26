// Package repomap resolves file paths found in stack traces onto the files of
// the target repository, so tailfix knows which frames are the user's code.
package repomap

import (
	"context"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/MarioCroSite/tailfix/internal/ports"
)

var vendoredSegments = map[string]bool{
	"node_modules": true, "vendor": true, "site-packages": true, "dist-packages": true,
	".venv": true, "venv": true, "__pycache__": true,
}

var vendoredPrefixes = []string{"/usr/local/go/", "/usr/lib/", "/usr/local/lib/"}

// IsVendored reports whether a path belongs to third-party or runtime code.
func IsVendored(p string) bool {
	for _, prefix := range vendoredPrefixes {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	// The Go module cache ($GOPATH/pkg/mod) holds third-party sources.
	if strings.Contains(p, "/pkg/mod/") || strings.HasPrefix(p, "pkg/mod/") {
		return true
	}
	for seg := range strings.SplitSeq(p, "/") {
		if vendoredSegments[seg] {
			return true
		}
	}
	return false
}

// Index holds the repository's file paths, grouped by file name.
type Index struct {
	heuristic bool
	byName    map[string][]string
}

// NewIndex builds an index; a truncated listing cannot be trusted to be
// complete, so it resolves with the path heuristic instead.
func NewIndex(paths []string, truncated bool) *Index {
	ix := &Index{heuristic: truncated, byName: map[string][]string{}}
	for _, p := range paths {
		name := path.Base(p)
		ix.byName[name] = append(ix.byName[name], p)
	}
	return ix
}

// Resolve maps a trace path to a repository path by the longest common
// suffix of path segments. Ties, misses and vendored paths return false.
// A nil or truncated index falls back to a deterministic heuristic.
func (ix *Index) Resolve(tracePath string) (string, bool) {
	p := strings.TrimPrefix(tracePath, "file://")
	if IsVendored(p) {
		return "", false
	}
	if ix == nil || ix.heuristic {
		return heuristic(p), true
	}
	want := segments(p)
	if len(want) == 0 {
		return "", false
	}
	best, bestLen, tie := "", 0, false
	for _, candidate := range ix.byName[want[len(want)-1]] {
		have := segments(candidate)
		n := commonSuffix(want, have)
		// A bare file-name match is too weak when both paths have directories:
		// /srv/lib/other/context.go is not internal/api/context.go.
		if n < 2 && len(want) >= 2 && len(have) >= 2 {
			continue
		}
		switch {
		case n > bestLen:
			best, bestLen, tie = candidate, n, false
		case n == bestLen:
			tie = true
		}
	}
	if bestLen == 0 || tie || IsVendored(best) {
		return "", false
	}
	return best, true
}

func heuristic(p string) string {
	if i := strings.Index(p, "src/"); i >= 0 {
		return p[i:]
	}
	return strings.TrimLeft(p, "/")
}

func segments(p string) []string {
	var out []string
	for s := range strings.SplitSeq(p, "/") {
		if s != "" && s != "." {
			out = append(out, s)
		}
	}
	return out
}

func commonSuffix(a, b []string) int {
	n := 0
	for n < len(a) && n < len(b) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return n
}

// failureRetry is how long a failed listing is remembered before GitHub is
// asked again, so an outage does not turn every event into an API call.
const failureRetry = 30 * time.Second

// listTimeout bounds one tree listing, which runs under the cache lock.
const listTimeout = 10 * time.Second

// staleFactor is how many TTLs an old index may still be served while the
// tree cannot be refreshed, keeping signatures stable through short outages.
const staleFactor = 3

// Cache refreshes an Index from a RepoTree at most once per TTL.
type Cache struct {
	tree        ports.RepoTree
	ttl         time.Duration
	now         func() time.Time
	mu          sync.Mutex
	index       *Index
	fetched     time.Time
	lastFailure time.Time
	lastErr     error
}

// NewCache returns a cache that re-reads the tree after ttl; a nil now means time.Now.
func NewCache(tree ports.RepoTree, ttl time.Duration, now func() time.Time) *Cache {
	if now == nil {
		now = time.Now
	}
	return &Cache{tree: tree, ttl: ttl, now: now}
}

// Index returns a fresh-enough index. It errors when the tree cannot be read
// and no index younger than staleFactor×TTL exists — callers must then defer
// rather than fall back to the heuristic, which could change signatures.
func (c *Cache) Index(ctx context.Context) (*Index, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.index != nil && now.Sub(c.fetched) < c.ttl {
		return c.index, nil
	}
	stale := func(err error) (*Index, error) {
		if c.index != nil && now.Sub(c.fetched) < staleFactor*c.ttl {
			return c.index, nil
		}
		return nil, err
	}
	if !c.lastFailure.IsZero() && now.Sub(c.lastFailure) < failureRetry {
		return stale(c.lastErr)
	}
	listCtx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	paths, truncated, err := c.tree.ListFiles(listCtx)
	if err != nil {
		c.lastFailure, c.lastErr = now, err
		return stale(err)
	}
	c.index = NewIndex(paths, truncated)
	c.fetched = now
	c.lastFailure, c.lastErr = time.Time{}, nil
	return c.index, nil
}
