package repomap_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/repomap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resolve(t *testing.T, ix *repomap.Index, p string) (string, bool) {
	t.Helper()
	return ix.Resolve(p)
}

func TestResolveGoAbsolutePath(t *testing.T) {
	ix := repomap.NewIndex([]string{"internal/http/handler.go", "cmd/main.go"}, false)
	got, ok := resolve(t, ix, "/app/internal/http/handler.go")
	assert.True(t, ok)
	assert.Equal(t, "internal/http/handler.go", got)
}

func TestResolveJVMPackagePath(t *testing.T) {
	ix := repomap.NewIndex([]string{"services/user/src/main/java/com/acme/user/UserService.java"}, false)
	got, ok := resolve(t, ix, "com/acme/user/UserService.java")
	assert.True(t, ok)
	assert.Equal(t, "services/user/src/main/java/com/acme/user/UserService.java", got)
}

func TestResolveLongestSuffixWins(t *testing.T) {
	ix := repomap.NewIndex([]string{"a/x/util.go", "b/y/util.go"}, false)
	got, ok := resolve(t, ix, "/app/a/x/util.go")
	assert.True(t, ok)
	assert.Equal(t, "a/x/util.go", got)
}

func TestResolveAmbiguousSkipped(t *testing.T) {
	ix := repomap.NewIndex([]string{"a/util.go", "b/util.go"}, false)
	_, ok := resolve(t, ix, "/app/util.go")
	assert.False(t, ok)
}

func TestResolveNotInRepo(t *testing.T) {
	ix := repomap.NewIndex([]string{"node_modules/x/index.js", "src/app.ts"}, false)
	_, ok := resolve(t, ix, "/usr/local/go/src/net/http/server.go")
	assert.False(t, ok)
	_, ok = resolve(t, ix, "/app/node_modules/x/index.js")
	assert.False(t, ok, "vendored")
}

func TestResolveTruncatedUsesHeuristic(t *testing.T) {
	got, ok := repomap.NewIndex(nil, true).Resolve("/app/src/cart.ts")
	assert.True(t, ok)
	assert.Equal(t, "src/cart.ts", got)

	var nilIndex *repomap.Index
	got, ok = nilIndex.Resolve("file:///app/lib/x.js")
	assert.True(t, ok)
	assert.Equal(t, "app/lib/x.js", got)

	_, ok = nilIndex.Resolve("/app/node_modules/x/index.js")
	assert.False(t, ok, "vendored even in heuristic mode")
}

func TestIsVendored(t *testing.T) {
	assert.True(t, repomap.IsVendored("/app/.venv/lib/x.py"))
	assert.True(t, repomap.IsVendored("/usr/lib/python3/site-packages/x.py"))
	assert.False(t, repomap.IsVendored("src/vendors.ts"))
}

type fakeTree struct {
	calls int
	err   error
	paths []string
}

func (f *fakeTree) ListFiles(context.Context) ([]string, bool, error) {
	f.calls++
	return f.paths, false, f.err
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestCacheTTL(t *testing.T) {
	tree := &fakeTree{paths: []string{"a.go"}}
	c := &clock{t: time.Unix(0, 0)}
	cache := repomap.NewCache(tree, 10*time.Minute, c.now)
	_, err := cache.Index(context.Background())
	require.NoError(t, err)
	c.t = c.t.Add(9 * time.Minute)
	_, _ = cache.Index(context.Background())
	assert.Equal(t, 1, tree.calls)
	c.t = c.t.Add(2 * time.Minute)
	_, _ = cache.Index(context.Background())
	assert.Equal(t, 2, tree.calls)
}

func TestCacheErrorKeepsNothingStale(t *testing.T) {
	tree := &fakeTree{err: errors.New("down")}
	cache := repomap.NewCache(tree, 10*time.Minute, (&clock{t: time.Unix(0, 0)}).now)
	ix, err := cache.Index(context.Background())
	assert.Error(t, err)
	assert.Nil(t, ix)
}

func TestCacheErrorAfterSuccessServesStaleUntilTTLx3(t *testing.T) {
	tree := &fakeTree{paths: []string{"a/b.go"}}
	c := &clock{t: time.Unix(0, 0)}
	cache := repomap.NewCache(tree, 10*time.Minute, c.now)
	_, err := cache.Index(context.Background())
	require.NoError(t, err)

	tree.err = errors.New("down")
	c.t = c.t.Add(25 * time.Minute)
	ix, err := cache.Index(context.Background())
	require.NoError(t, err)
	got, ok := ix.Resolve("/x/a/b.go")
	assert.True(t, ok)
	assert.Equal(t, "a/b.go", got)

	c.t = c.t.Add(10 * time.Minute) // 35 min > 3×TTL
	_, err = cache.Index(context.Background())
	assert.Error(t, err)
}

func TestCacheBacksOffAfterFailure(t *testing.T) {
	tree := &fakeTree{err: errors.New("down")}
	c := &clock{t: time.Unix(0, 0)}
	cache := repomap.NewCache(tree, 10*time.Minute, c.now)
	for range 5 {
		_, err := cache.Index(context.Background())
		assert.Error(t, err)
	}
	assert.Equal(t, 1, tree.calls, "a failed listing is not retried on every call")
	c.t = c.t.Add(31 * time.Second)
	_, _ = cache.Index(context.Background())
	assert.Equal(t, 2, tree.calls)
}

func TestCacheStaleIndexDoesNotRetryEveryCall(t *testing.T) {
	tree := &fakeTree{paths: []string{"a/b.go"}}
	c := &clock{t: time.Unix(0, 0)}
	cache := repomap.NewCache(tree, 10*time.Minute, c.now)
	_, err := cache.Index(context.Background())
	require.NoError(t, err)
	tree.err = errors.New("down")
	c.t = c.t.Add(11 * time.Minute)
	for range 5 {
		ix, err := cache.Index(context.Background())
		require.NoError(t, err)
		require.NotNil(t, ix)
	}
	assert.Equal(t, 2, tree.calls)
}

func TestResolveRejectsFileNameOnlyMatch(t *testing.T) {
	ix := repomap.NewIndex([]string{"internal/api/context.go", "json/decoder.py", "main.go"}, false)
	_, ok := ix.Resolve("/go/pkg/mod/github.com/gin-gonic/gin@v1.9.1/context.go")
	assert.False(t, ok, "Go module cache is third-party code")
	_, ok = ix.Resolve("/usr/local/lib/python3.12/json/decoder.py")
	assert.False(t, ok, "Python stdlib is not your code")
	_, ok = ix.Resolve("/srv/lib/other/context.go")
	assert.False(t, ok, "a bare file-name match is not enough")
	got, ok := ix.Resolve("/app/main.go")
	assert.True(t, ok, "a root-level repo file may match by name")
	assert.Equal(t, "main.go", got)
}
