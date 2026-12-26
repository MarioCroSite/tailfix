package loki_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/ingest/loki"
	"github.com/MarioCroSite/tailfix/internal/adapters/state/memory"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ── fake Loki ────────────────────────────────────────────────────────────────

type entry struct {
	stream   map[string]string
	ts       int64
	line     string
	metadata map[string]string // non-nil → 3-element value
}

type request struct {
	start, end int64
	limit      int
	header     http.Header
}

type fakeLoki struct {
	t        *testing.T
	mu       sync.Mutex
	entries  []entry
	requests []request
	failNext int // number of upcoming requests answered with 500
}

func newFakeLoki(t *testing.T) (*fakeLoki, *httptest.Server) {
	t.Helper()
	f := &fakeLoki{t: t}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeLoki) add(es ...entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, es...)
}

func (f *fakeLoki) reqs() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.requests...)
}

// serve implements query_range: start inclusive, end exclusive, forward,
// the `limit` earliest entries, grouped by stream.
func (f *fakeLoki) serve(w http.ResponseWriter, r *http.Request) {
	assert.Equal(f.t, "/loki/api/v1/query_range", r.URL.Path)
	q := r.URL.Query()
	assert.Equal(f.t, "forward", q.Get("direction"))
	start, _ := strconv.ParseInt(q.Get("start"), 10, 64)
	end, _ := strconv.ParseInt(q.Get("end"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))

	f.mu.Lock()
	f.requests = append(f.requests, request{start: start, end: end, limit: limit, header: r.Header.Clone()})
	if f.failNext > 0 {
		f.failNext--
		f.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var hits []entry
	for _, e := range f.entries {
		if e.ts >= start && e.ts < end {
			hits = append(hits, e)
		}
	}
	f.mu.Unlock()

	sort.SliceStable(hits, func(i, j int) bool { return hits[i].ts < hits[j].ts })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	type streamOut struct {
		Stream map[string]string `json:"stream"`
		Values [][]any           `json:"values"`
	}
	var order []string
	byStream := map[string]*streamOut{}
	for _, e := range hits {
		key := fmt.Sprint(e.stream)
		so, ok := byStream[key]
		if !ok {
			so = &streamOut{Stream: e.stream}
			byStream[key] = so
			order = append(order, key)
		}
		v := []any{strconv.FormatInt(e.ts, 10), e.line}
		if e.metadata != nil {
			v = append(v, map[string]any{"structuredMetadata": e.metadata})
		}
		so.Values = append(so.Values, v)
	}
	result := []*streamOut{}
	for _, k := range order {
		result = append(result, byStream[k])
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "success",
		"data":   map[string]any{"resultType": "streams", "result": result},
	})
}

// ── clock and helpers ────────────────────────────────────────────────────────

var base = time.Unix(1700000000, 0)

type clock struct{ ns atomic.Int64 }

func newClock(t time.Time) *clock { c := &clock{}; c.ns.Store(t.UnixNano()); return c }
func (c *clock) now() time.Time   { return time.Unix(0, c.ns.Load()) }
func (c *clock) set(t time.Time)  { c.ns.Store(t.UnixNano()) }

func baseConfig(url string, c *clock) loki.Config {
	return loki.Config{
		URL:          url,
		Query:        `{app="x"}`,
		PollInterval: 20 * time.Millisecond,
		Delay:        2 * time.Second,
		Lookback:     5 * time.Minute,
		MaxCatchup:   time.Hour,
		PageLimit:    1000,
		State:        memory.New(),
		Now:          c.now,
	}
}

func start(t *testing.T, cfg loki.Config) (<-chan domain.LogEvent, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events, err := loki.New(cfg).Events(ctx)
	require.NoError(t, err)
	return events, cancel
}

func collect(t *testing.T, events <-chan domain.LogEvent, n int, within time.Duration) []domain.LogEvent {
	t.Helper()
	var got []domain.LogEvent
	deadline := time.After(within)
	for len(got) < n {
		select {
		case e, ok := <-events:
			if !ok {
				return got
			}
			got = append(got, e)
		case <-deadline:
			return got
		}
	}
	return got
}

func waitFor(t *testing.T, cond func() bool, within time.Duration) {
	t.Helper()
	require.Eventually(t, cond, within, 5*time.Millisecond)
}

func ns(t time.Time) int64 { return t.UnixNano() }

func lineEntries(from time.Time, n int, step time.Duration) []entry {
	out := make([]entry, n)
	for i := range out {
		out[i] = entry{stream: map[string]string{"app": "x"}, ts: ns(from.Add(time.Duration(i) * step)), line: fmt.Sprintf("line %05d", i)}
	}
	return out
}

func source(cfg loki.Config) string { return loki.SourceKey(cfg.URL, cfg.Query, cfg.Auth.Tenant) }

// ── tests ────────────────────────────────────────────────────────────────────

func TestPaginatesPastPageLimit(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
	f.add(lineEntries(base.Add(-time.Minute), 2500, time.Millisecond)...)

	events, _ := start(t, cfg)
	got := collect(t, events, 2500, 5*time.Second)
	require.Len(t, got, 2500)
	for i, e := range got {
		assert.Equal(t, fmt.Sprintf("line %05d", i), e.Message)
	}
}

func TestBoundaryTimestampDeduplicated(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	cfg.PageLimit = 2
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
	f.add(lineEntries(base.Add(-time.Minute), 5, time.Millisecond)...)

	events, _ := start(t, cfg)
	got := collect(t, events, 6, 500*time.Millisecond)
	require.Len(t, got, 5, "each entry exactly once")
}

func TestSameTimestampFullPageDoesNotLoop(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
	same := base.Add(-30 * time.Second)
	for i := range 1001 {
		f.add(entry{stream: map[string]string{"app": "x"}, ts: ns(same), line: fmt.Sprintf("dup %04d", i)})
	}

	events, _ := start(t, cfg)
	got := collect(t, events, 1000, 2*time.Second)
	assert.GreaterOrEqual(t, len(got), 1000)
}

func TestRequestErrorDoesNotAdvanceCursor(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	src := source(cfg)
	cursor0 := base.Add(-time.Minute)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), src, cursor0))
	f.failNext = 1
	f.add(lineEntries(base.Add(-30*time.Second), 3, time.Millisecond)...)

	events, _ := start(t, cfg)
	got := collect(t, events, 3, 2*time.Second)
	require.Len(t, got, 3, "entries of the failed range arrive after recovery")

	reqs := f.reqs()
	require.GreaterOrEqual(t, len(reqs), 2)
	assert.Equal(t, ns(cursor0), reqs[0].start)
	assert.Equal(t, ns(cursor0), reqs[1].start, "retry starts from the same cursor")
	stored, _, _ := cfg.State.LoadCursor(context.Background(), src)
	assert.LessOrEqual(t, ns(stored), reqs[len(reqs)-1].end)
}

func TestResumesFromStoredCursor(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	stored := base.Add(-10 * time.Second)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), stored))

	start(t, cfg)
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)
	assert.Equal(t, ns(stored), f.reqs()[0].start)
}

func TestFirstStartBeginsAtNow(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)

	start(t, cfg)
	time.Sleep(60 * time.Millisecond)
	c.set(base.Add(5 * time.Second))
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)
	assert.Equal(t, ns(base), f.reqs()[0].start)
}

func TestCatchupCapped(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-3*time.Hour)))

	start(t, cfg)
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)
	assert.Equal(t, ns(base.Add(-time.Hour)), f.reqs()[0].start)
}

func TestLookbackPicksUpLateEntries(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-10*time.Second)))

	events, _ := start(t, cfg)
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)

	// Three minutes pass; then an entry stamped two minutes ago shows up late.
	c.set(base.Add(3 * time.Minute))
	time.Sleep(60 * time.Millisecond)
	late := entry{stream: map[string]string{"app": "x"}, ts: ns(base.Add(time.Minute)), line: "late"}
	f.add(late)
	// Make sure the regular cursor has already moved past the late entry.
	time.Sleep(60 * time.Millisecond)

	c.set(base.Add(4*time.Minute + time.Second)) // ≥ 1 min since the last lookback
	got := collect(t, events, 2, 500*time.Millisecond)
	require.Len(t, got, 1, "emitted once")
	assert.Equal(t, "late", got[0].Message)
}

func TestQueriesUpToNowMinusDelay(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-10*time.Second)))

	start(t, cfg)
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)
	assert.Equal(t, ns(base.Add(-2*time.Second)), f.reqs()[0].end)
}

func TestAuthHeaders(t *testing.T) {
	cases := []struct {
		name       string
		auth       loki.Auth
		wantAuth   string
		wantTenant string
	}{
		{"none", loki.Auth{Kind: "none"}, "", ""},
		{"basic", loki.Auth{Kind: "basic", Username: "user", Secret: "pw"}, "Basic dXNlcjpwdw==", ""},
		{"bearer", loki.Auth{Kind: "bearer", Secret: "tok"}, "Bearer tok", ""},
		{"tenant", loki.Auth{Kind: "none", Tenant: "acme"}, "", "acme"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newFakeLoki(t)
			c := newClock(base)
			cfg := baseConfig(srv.URL, c)
			cfg.Auth = tc.auth
			require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-10*time.Second)))

			start(t, cfg)
			waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)
			h := f.reqs()[0].header
			assert.Equal(t, tc.wantAuth, h.Get("Authorization"))
			assert.Equal(t, tc.wantTenant, h.Get("X-Scope-OrgID"))
			assert.Equal(t, "categorize-labels", h.Get("X-Loki-Response-Encoding-Flags"))
		})
	}
}

func TestParsesTwoAndThreeElementValues(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
	f.add(
		entry{stream: map[string]string{"app": "x"}, ts: ns(base.Add(-30 * time.Second)), line: "two"},
		entry{stream: map[string]string{"app": "x"}, ts: ns(base.Add(-29 * time.Second)), line: "three", metadata: map[string]string{"trace_id": "t1"}},
	)

	events, _ := start(t, cfg)
	got := collect(t, events, 2, 2*time.Second)
	require.Len(t, got, 2)
	assert.Equal(t, "two", got[0].Message)
	assert.Equal(t, "three", got[1].Message)
	assert.Equal(t, "t1", got[1].Labels["trace_id"])
}

func TestServiceLabelOrder(t *testing.T) {
	cases := []struct {
		stream map[string]string
		want   string
	}{
		{map[string]string{"service_name": "a", "app": "b"}, "a"},
		{map[string]string{"service": "s", "service_name": "a"}, "s"},
		{map[string]string{"job": "j"}, "j"},
		{map[string]string{"container": "c"}, "c"},
		{map[string]string{"other": "o"}, "unknown"},
	}
	for _, tc := range cases {
		f, srv := newFakeLoki(t)
		c := newClock(base)
		cfg := baseConfig(srv.URL, c)
		require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
		f.add(entry{stream: tc.stream, ts: ns(base.Add(-30 * time.Second)), line: "x"})

		events, cancel := start(t, cfg)
		got := collect(t, events, 1, 2*time.Second)
		require.Len(t, got, 1)
		assert.Equal(t, tc.want, got[0].Service, "%v", tc.stream)
		cancel()
	}
}

func TestLevelDetectedFromBody(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
	f.add(entry{stream: map[string]string{"app": "x"}, ts: ns(base.Add(-30 * time.Second)), line: `{"level":"error","msg":"boom"}`})

	events, _ := start(t, cfg)
	got := collect(t, events, 1, 2*time.Second)
	require.Len(t, got, 1)
	assert.Equal(t, "error", got[0].Level)
}

func TestMultilineAcrossEntriesJoined(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	cfg := baseConfig(srv.URL, c)
	require.NoError(t, cfg.State.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
	t0 := base.Add(-30 * time.Second)
	cont := map[string]string{"app": "x", "detected_level": "unknown"}
	f.add(
		entry{stream: map[string]string{"app": "x", "detected_level": "error"}, ts: ns(t0), line: "2026-10-25 ERROR 1 --- [x] c.a.UserService : Failed"},
		entry{stream: cont, ts: ns(t0.Add(time.Millisecond)), line: "java.lang.NullPointerException: null"},
		entry{stream: cont, ts: ns(t0.Add(2 * time.Millisecond)), line: "\tat com.acme.UserService.find(UserService.java:42)"},
		entry{stream: cont, ts: ns(t0.Add(3 * time.Millisecond)), line: "\tat com.acme.Api.get(Api.java:7)"},
	)

	events, _ := start(t, cfg)
	got := collect(t, events, 1, 2*time.Second)
	require.Len(t, got, 1)
	assert.Equal(t, "2026-10-25 ERROR 1 --- [x] c.a.UserService : Failed\n"+
		"java.lang.NullPointerException: null\n"+
		"\tat com.acme.UserService.find(UserService.java:42)\n"+
		"\tat com.acme.Api.get(Api.java:7)", got[0].Message)
	assert.Equal(t, "error", got[0].Level)
}

// taggingTransport marks every request with the name of the source that sent it.
type taggingTransport struct{ name string }

func (tt taggingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Test-Source", tt.name)
	return http.DefaultTransport.RoundTrip(r)
}

func TestSourceLockBlocksSecondSource(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	store := memory.New()
	cfgA := baseConfig(srv.URL, c)
	cfgA.State = store
	cfgA.HTTPClient = &http.Client{Transport: taggingTransport{"a"}}
	require.NoError(t, store.SaveCursor(context.Background(), source(cfgA), base.Add(-10*time.Second)))
	cfgB := cfgA
	cfgB.HTTPClient = &http.Client{Transport: taggingTransport{"b"}}

	_, cancelA := start(t, cfgA)
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)
	start(t, cfgB)
	time.Sleep(200 * time.Millisecond)
	for _, r := range f.reqs() {
		assert.Equal(t, "a", r.header.Get("X-Test-Source"), "standby must not poll")
	}

	cancelA()
	c.set(base.Add(5 * time.Second)) // give the new owner a fresh range to read
	waitFor(t, func() bool {
		rs := f.reqs()
		return rs[len(rs)-1].header.Get("X-Test-Source") == "b"
	}, time.Second)
}

func TestSourceKeyStable(t *testing.T) {
	a := loki.SourceKey("http://loki:3100", `{app="x"}`, "")
	assert.Equal(t, a, loki.SourceKey("http://loki:3100", `{app="x"}`, ""))
	assert.NotEqual(t, a, loki.SourceKey("http://loki:3100", `{app="x"}`, "acme"))
	assert.Len(t, a, 16)
}

func TestEventsRequiresState(t *testing.T) {
	_, err := loki.New(loki.Config{URL: "http://x", Query: "{}"}).Events(context.Background())
	assert.Error(t, err)
}

// flakyStore wraps a memory store: its lock can report loss, acquisition can
// fail a number of times, and every saved cursor is recorded.
type flakyStore struct {
	*memory.Store
	mu          sync.Mutex
	acquireFail int  // upcoming AcquireSourceLock calls that fail
	aliveFail   int  // upcoming Alive calls that fail
	aliveHang   bool // Alive blocks until its ctx ends
	acquires    int
	saves       []time.Time
}

func (f *flakyStore) AcquireSourceLock(ctx context.Context, source string) (ports.SourceLock, error) {
	f.mu.Lock()
	f.acquires++
	if f.acquireFail > 0 {
		f.acquireFail--
		f.mu.Unlock()
		return nil, errors.New("database unreachable")
	}
	f.mu.Unlock()
	l, err := f.Store.AcquireSourceLock(ctx, source)
	if err != nil {
		return nil, err
	}
	return &flakyLock{SourceLock: l, store: f}, nil
}

func (f *flakyStore) SaveCursor(ctx context.Context, source string, c time.Time) error {
	f.mu.Lock()
	f.saves = append(f.saves, c)
	f.mu.Unlock()
	return f.Store.SaveCursor(ctx, source, c)
}

func (f *flakyStore) acquireCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.acquires }

type flakyLock struct {
	ports.SourceLock
	store *flakyStore
}

func (l *flakyLock) Alive(ctx context.Context) error {
	l.store.mu.Lock()
	hang := l.store.aliveHang
	l.store.aliveHang = false
	fail := l.store.aliveFail > 0
	if fail {
		l.store.aliveFail--
	}
	l.store.mu.Unlock()
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if fail {
		return errors.New("connection lost")
	}
	return nil
}

func TestLockLossPausesThenResumesPolling(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	store := &flakyStore{Store: memory.New()}
	cfg := baseConfig(srv.URL, c)
	cfg.State = store
	require.NoError(t, store.SaveCursor(context.Background(), source(cfg), base.Add(-10*time.Second)))

	events, _ := start(t, cfg)
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)

	// The database blips: the lock is lost and the next three acquisitions fail.
	store.mu.Lock()
	store.aliveFail = 1
	store.acquireFail = 3
	store.mu.Unlock()
	waitFor(t, func() bool { return store.acquireCount() >= 5 }, 3*time.Second)

	// Ingest must resume: a new entry is still delivered.
	c.set(base.Add(time.Minute))
	f.add(entry{stream: map[string]string{"app": "x"}, ts: ns(base.Add(30 * time.Second)), line: "after blip"})
	got := collect(t, events, 1, 3*time.Second)
	require.Len(t, got, 1)
	assert.Equal(t, "after blip", got[0].Message)
}

func TestHangingAliveDoesNotStallPolling(t *testing.T) {
	defer loki.SetAliveTimeout(50 * time.Millisecond)()
	f, srv := newFakeLoki(t)
	c := newClock(base)
	store := &flakyStore{Store: memory.New()}
	cfg := baseConfig(srv.URL, c)
	cfg.State = store
	require.NoError(t, store.SaveCursor(context.Background(), source(cfg), base.Add(-10*time.Second)))

	events, _ := start(t, cfg)
	waitFor(t, func() bool { return len(f.reqs()) > 0 }, time.Second)
	store.mu.Lock()
	store.aliveHang = true
	store.mu.Unlock()

	c.set(base.Add(time.Minute))
	f.add(entry{stream: map[string]string{"app": "x"}, ts: ns(base.Add(30 * time.Second)), line: "still polling"})
	got := collect(t, events, 1, 2*time.Second)
	require.Len(t, got, 1)
}

func TestCursorNotSavedPastPendingEntry(t *testing.T) {
	f, srv := newFakeLoki(t)
	c := newClock(base)
	store := &flakyStore{Store: memory.New()}
	cfg := baseConfig(srv.URL, c)
	cfg.State = store
	require.NoError(t, store.Store.SaveCursor(context.Background(), source(cfg), base.Add(-time.Minute)))
	header := base.Add(-30 * time.Second)
	f.add(entry{stream: map[string]string{"app": "x"}, ts: ns(header), line: "ERROR boom"})

	events, _ := start(t, cfg)
	got := collect(t, events, 1, 2*time.Second)
	require.Len(t, got, 1)

	store.mu.Lock()
	defer store.mu.Unlock()
	require.NotEmpty(t, store.saves)
	assert.False(t, store.saves[0].After(header), "first save %v must not pass the pending entry at %v", store.saves[0], header)
}

// Without unwrapping, every JSON error of a service normalises to the same
// signature and only the first distinct error is ever handled.
func TestStructuredLogsAreUnwrapped(t *testing.T) {
	f, srv := newFakeLoki(t)
	t0 := time.Now().Add(-time.Minute)
	c := newClock(t0)
	f.add(
		entry{stream: map[string]string{"app": "a"}, ts: ns(t0.Add(time.Second)), line: `{"level":"error","msg":"db down"}`},
		entry{stream: map[string]string{"app": "b"}, ts: ns(t0.Add(2 * time.Second)),
			line: `{"level":"info","msg":"boom","stack":"TypeError: x\n    at add (/app/src/cart.ts:1:2)"}`},
	)
	cfg := baseConfig(srv.URL+"/", c)
	events, _ := start(t, cfg)
	time.Sleep(50 * time.Millisecond)
	c.set(t0.Add(30 * time.Second))
	got := collect(t, events, 2, 3*time.Second)
	assert.Equal(t, "db down", got[0].Message)
	assert.Equal(t, "error", got[0].Level)
	assert.Equal(t, "boom\nTypeError: x\n    at add (/app/src/cart.ts:1:2)", got[1].Message)
	assert.Equal(t, "error", got[1].Level, "a stack trace is an error even when logged at info")
}
