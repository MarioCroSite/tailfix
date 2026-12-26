package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/state/memory"
	"github.com/MarioCroSite/tailfix/internal/branchname"
	"github.com/MarioCroSite/tailfix/internal/config"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/patch"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/resilience"
	"github.com/MarioCroSite/tailfix/internal/signature"
	"github.com/MarioCroSite/tailfix/internal/usecases/ciwatch"
	"github.com/MarioCroSite/tailfix/internal/usecases/dedup"
	"github.com/MarioCroSite/tailfix/internal/usecases/detect"
	"github.com/MarioCroSite/tailfix/internal/usecases/pipeline"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	userTrace  = "java.lang.NullPointerException: user is null\n\tat com.example.UserService.getUser(UserService.java:42)"
	orderTrace = "java.lang.NullPointerException: order is null\n\tat com.example.OrderService.place(OrderService.java:7)"
)

var repoFiles = []string{
	"src/main/java/com/example/UserService.java",
	"src/main/java/com/example/OrderService.java",
}

// fakeGitHubPorts is a RepoTree + IssueTracker double.
type fakeGitHubPorts struct {
	mu      sync.Mutex
	treeErr error
	scan    []ports.TrackedItem
}

func (f *fakeGitHubPorts) ListFiles(context.Context) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return repoFiles, false, f.treeErr
}

func (f *fakeGitHubPorts) setTreeErr(err error) { f.mu.Lock(); f.treeErr = err; f.mu.Unlock() }

func (f *fakeGitHubPorts) FindBySignature(context.Context, string, string) ([]ports.TrackedItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scan, nil
}

func (f *fakeGitHubPorts) GetItems(context.Context, []int) ([]ports.TrackedItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scan, nil
}

func (f *fakeGitHubPorts) OpenIssue(context.Context, ports.IssueRequest) (domain.ItemRef, error) {
	return domain.ItemRef{}, nil
}

type pipelineCall struct {
	inc domain.Incident
	pub pipeline.Publish
}

type fakeRunner struct {
	mu     sync.Mutex
	calls  []pipelineCall
	result pipeline.Result
	err    error
}

func (f *fakeRunner) run(_ context.Context, _ *route, inc domain.Incident, pub pipeline.Publish) (pipeline.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, pipelineCall{inc, pub})
	return f.result, f.err
}

func (f *fakeRunner) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type dispatchEnv struct {
	d      *dispatcher
	gh     *fakeGitHubPorts
	runner *fakeRunner
	store  *memory.Store
	clock  *testClock
}

func newDispatchEnv(t *testing.T, ownQuery ...string) *dispatchEnv {
	t.Helper()
	clock := &testClock{t: time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)}
	gh := &fakeGitHubPorts{}
	store := memory.New()
	runner := &fakeRunner{}
	tmpl, err := branchname.Parse("{prefix}/{team}-{signature}-{slug}")
	require.NoError(t, err)
	r := &route{
		repo:    "o/r",
		target:  nopTargetForTest{},
		tracker: gh,
		index:   repomap.NewCache(gh, 10*time.Minute, clock.now),
		checker: dedup.NewChecker(gh, store, "o/r", "tailfix", "tailfix:ignore", clock.now),
	}
	own := map[string]bool{}
	for _, s := range ownQuery {
		own[s] = true
	}
	d := newDispatcher(dispatcherDeps{
		det:      detect.New(detect.Config{Window: 5 * time.Minute, CollectFor: 0}),
		store:    store,
		fallback: r,
		ownQuery: own,
		naming: func(string) config.Naming {
			return config.Naming{Template: tmpl, Prefix: "bug", Team: "TAILFIX", Label: "tailfix", IgnoreLabel: "tailfix:ignore"}
		},
		minOcc:       func(string) int { return 1 },
		run:          runner.run,
		now:          clock.now,
		log:          slog.New(slog.DiscardHandler),
		maxPipelines: 5,
	})
	return &dispatchEnv{d: d, gh: gh, runner: runner, store: store, clock: clock}
}

type nopTargetForTest struct{}

func (nopTargetForTest) OpenDraftPR(context.Context, domain.ChangeSet) (domain.ItemRef, error) {
	return domain.ItemRef{}, nil
}

func (e *dispatchEnv) send(msg string) {
	e.d.handle(context.Background(), domain.LogEvent{Timestamp: e.clock.now(), Level: "error", Service: "svc", Message: msg}, false)
}

func (e *dispatchEnv) tick() {
	e.d.tick(context.Background())
	e.d.wait()
}

func userSignature(t *testing.T) signature.Signature {
	t.Helper()
	return signature.Compute("svc", userTrace, repomap.NewIndex(repoFiles, false))
}

func TestDispatcherTwoErrorsTwoIncidents(t *testing.T) {
	env := newDispatchEnv(t)
	env.send(userTrace)
	env.send(orderTrace)
	env.tick()
	require.Equal(t, 2, env.runner.count())
	branches := map[string]bool{}
	for _, c := range env.runner.calls {
		branches[c.pub.Branch] = true
		assert.True(t, strings.HasPrefix(c.pub.Branch, "bug/TAILFIX-"+c.inc.SignatureShort+"-nullpointer-"), c.pub.Branch)
		assert.Equal(t, "[TAILFIX-"+c.inc.SignatureShort+"] ", c.pub.TitlePrefix)
		assert.Equal(t, ports.Marker(c.inc.Signature), c.pub.Marker)
		assert.Equal(t, []string{"tailfix"}, c.pub.Labels)
		assert.NotNil(t, c.pub.Recheck)
	}
	assert.Len(t, branches, 2)
}

func TestDispatcherSkipsWhenOpenItem(t *testing.T) {
	env := newDispatchEnv(t)
	env.gh.scan = []ports.TrackedItem{{Ref: domain.ItemRef{Number: 3, IsPR: true}, Open: true}}
	env.send(userTrace)
	env.tick()
	assert.Zero(t, env.runner.count())

	env.clock.add(time.Minute)
	env.send(userTrace)
	env.tick()
	assert.Zero(t, env.runner.count(), "suppressed for 5 minutes after a skip")
}

func TestDispatcherDefersWhenTreeUnavailable(t *testing.T) {
	env := newDispatchEnv(t)
	env.gh.setTreeErr(errors.New("github down"))
	env.send(userTrace)
	env.tick()
	assert.Zero(t, env.runner.count())
	assert.Zero(t, env.d.det.Len(), "no signature is computed while the tree is unavailable")

	env.gh.setTreeErr(nil)
	env.clock.add(31 * time.Second) // past the tree cache's failure back-off
	env.tick()                      // retries deferred events: signature computed, incident due
	env.tick()
	require.Equal(t, 1, env.runner.count())
	assert.Equal(t, "src/main/java/com/example/UserService.java:UserService.getUser", env.runner.calls[0].inc.Location)
	assert.Equal(t, userSignature(t).Key, env.runner.calls[0].inc.Signature)
}

func TestDispatcherDeferredBufferBounded(t *testing.T) {
	env := newDispatchEnv(t)
	env.gh.setTreeErr(errors.New("github down"))
	for range maxDeferred + 10 {
		env.send(userTrace)
	}
	assert.Equal(t, maxDeferred, env.d.deferredLen())
}

func TestDispatcherSignatureLockSkipsSecondRun(t *testing.T) {
	env := newDispatchEnv(t)
	release, ok, err := env.store.TryLockSignature(context.Background(), "o/r", userSignature(t).Key)
	require.NoError(t, err)
	require.True(t, ok)
	defer release()
	env.send(userTrace)
	env.tick()
	assert.Zero(t, env.runner.count())
}

func TestDispatcherBackoffOnError(t *testing.T) {
	env := newDispatchEnv(t)
	env.runner.err = errors.New("llm overloaded")
	env.send(userTrace)
	env.tick()
	require.Equal(t, 1, env.runner.count())
	b, found, err := env.store.Backoff(context.Background(), "o/r", userSignature(t).Key)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, env.clock.now().Add(time.Hour), b.Until)

	env.runner.err = nil
	env.clock.add(10 * time.Minute)
	env.send(userTrace)
	env.tick()
	assert.Equal(t, 1, env.runner.count(), "no run during backoff")
}

func TestDispatcherDefaultWorkerDropsTargetQueryServices(t *testing.T) {
	env := newDispatchEnv(t, "svc")
	env.d.handle(context.Background(), domain.LogEvent{Timestamp: env.clock.now(), Level: "error", Service: "svc", Message: userTrace}, true)
	assert.Zero(t, env.d.det.Len())
	env.d.handle(context.Background(), domain.LogEvent{Timestamp: env.clock.now(), Level: "error", Service: "svc", Message: userTrace}, false)
	assert.Equal(t, 1, env.d.det.Len(), "the service's own worker is not dropped")
}

func TestDispatcherRecordsItems(t *testing.T) {
	env := newDispatchEnv(t)
	env.runner.result = pipeline.Result{PR: &domain.ItemRef{Number: 12, URL: "u", IsPR: true}}
	env.send(userTrace)
	env.tick()
	items, err := env.store.Items(context.Background(), "o/r", userSignature(t).Key)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, 12, items[0].Number)
}

func TestDispatcherBranchAttemptSuffix(t *testing.T) {
	env := newDispatchEnv(t)
	env.gh.scan = []ports.TrackedItem{{Ref: domain.ItemRef{Number: 4, IsPR: true}, Merged: true}}
	env.send(userTrace)
	env.tick()
	require.Equal(t, 1, env.runner.count())
	c := env.runner.calls[0]
	assert.True(t, strings.HasSuffix(c.pub.Branch, "-2"), c.pub.Branch)
	assert.Equal(t, "This error (TAILFIX-"+c.inc.SignatureShort+") occurred again after #4 was merged.", c.pub.Header)
}

func TestPreviousHeader(t *testing.T) {
	assert.Empty(t, previousHeader("PAY-1", nil))
	assert.Equal(t, "This error (PAY-1) occurred again after #4 was closed without merging.",
		previousHeader("PAY-1", &ports.TrackedItem{Ref: domain.ItemRef{Number: 4, IsPR: true}}))
	assert.Equal(t, "This error (PAY-1) occurred again after #5 was closed.",
		previousHeader("PAY-1", &ports.TrackedItem{Ref: domain.ItemRef{Number: 5}}))
}

func TestDispatcherEnrichesFromFrames(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.fallback.fetcher = staticFetcher{"src/main/java/com/example/UserService.java": "class UserService {}"}
	env.send(userTrace)
	env.tick()
	require.Equal(t, 1, env.runner.count())
	require.Len(t, env.runner.calls[0].inc.SourceFiles, 1)
	assert.Equal(t, "class UserService {}", env.runner.calls[0].inc.SourceFiles[0].Content)
}

type staticFetcher map[string]string

func (s staticFetcher) FetchFile(_ context.Context, path string) (string, error) {
	if c, ok := s[path]; ok {
		return c, nil
	}
	return "", ports.ErrFileNotFound
}

// concurrencyStore counts signature locks held at once and, like PostgreSQL,
// rejects writes on a cancelled context.
type concurrencyStore struct {
	*memory.Store
	mu        sync.Mutex
	active    int
	maxActive int
}

func (c *concurrencyStore) TryLockSignature(ctx context.Context, repo, sig string) (func(), bool, error) {
	release, ok, err := c.Store.TryLockSignature(ctx, repo, sig)
	if !ok || err != nil {
		return release, ok, err
	}
	c.mu.Lock()
	c.active++
	c.maxActive = max(c.maxActive, c.active)
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.active--
		c.mu.Unlock()
		release()
	}, true, nil
}

func (c *concurrencyStore) RecordItem(ctx context.Context, repo, sig string, item domain.ItemRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Store.RecordItem(ctx, repo, sig, item)
}

func (c *concurrencyStore) SetBackoff(ctx context.Context, repo, sig string, b domain.Backoff) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Store.SetBackoff(ctx, repo, sig, b)
}

func TestDispatcherBoundsConcurrentSignatureLocks(t *testing.T) {
	env := newDispatchEnv(t)
	cs := &concurrencyStore{Store: env.store}
	env.d.store = cs
	env.d.sem = make(chan struct{}, 1)
	slow := env.runner.run
	env.d.run = func(ctx context.Context, r *route, inc domain.Incident, pub pipeline.Publish) (pipeline.Result, error) {
		time.Sleep(50 * time.Millisecond)
		return slow(ctx, r, inc, pub)
	}
	env.send(userTrace)
	env.send(orderTrace)
	env.tick()
	assert.Equal(t, 2, env.runner.count())
	assert.Equal(t, 1, cs.maxActive, "locks (and their DB connections) are taken only inside the pipeline slot")
}

func TestDispatcherRecordsAfterShutdownSignal(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.store = &concurrencyStore{Store: env.store}
	ctx, cancel := context.WithCancel(context.Background())
	env.d.run = func(context.Context, *route, domain.Incident, pipeline.Publish) (pipeline.Result, error) {
		cancel() // SIGTERM arrives while the run is in flight
		return pipeline.Result{PR: &domain.ItemRef{Number: 12, IsPR: true}}, nil
	}
	env.send(userTrace)
	env.d.tick(ctx)
	env.d.wait()
	items, err := env.store.Items(context.Background(), "o/r", userSignature(t).Key)
	require.NoError(t, err)
	require.Len(t, items, 1, "a PR opened during shutdown is still recorded")
}

func TestDispatcherBackoffSurvivesShutdownSignal(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.store = &concurrencyStore{Store: env.store}
	ctx, cancel := context.WithCancel(context.Background())
	env.d.run = func(context.Context, *route, domain.Incident, pipeline.Publish) (pipeline.Result, error) {
		cancel()
		return pipeline.Result{}, errors.New("llm overloaded")
	}
	env.send(userTrace)
	env.d.tick(ctx)
	env.d.wait()
	_, found, err := env.store.Backoff(context.Background(), "o/r", userSignature(t).Key)
	require.NoError(t, err)
	assert.True(t, found)
}

func TestDispatcherCreatesWatchForPR(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.fallback.ci = ciwatch.NewWatcher(nil, nil, nil, ciwatch.Config{}, nil, nil)
	env.runner.result = pipeline.Result{PR: &domain.ItemRef{Number: 12, IsPR: true, HeadSHA: "c1"}}
	env.send(userTrace)
	env.tick()
	ws, err := env.store.Watches(context.Background(), domain.WatchWatching)
	require.NoError(t, err)
	require.Len(t, ws, 1)
	assert.Equal(t, 12, ws[0].PRNumber)
	assert.Equal(t, "c1", ws[0].LastSHA)
	assert.Equal(t, userSignature(t).Key, ws[0].Signature)
	assert.True(t, strings.HasPrefix(ws[0].Branch, "bug/TAILFIX-"))
	assert.Equal(t, env.clock.now(), ws[0].StartedAt)
}

func TestDispatcherNoWatchForIssueOrWithoutCI(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.fallback.ci = ciwatch.NewWatcher(nil, nil, nil, ciwatch.Config{}, nil, nil)
	env.runner.result = pipeline.Result{Issue: &domain.ItemRef{Number: 13}}
	env.send(userTrace)
	env.tick()

	env2 := newDispatchEnv(t)
	env2.runner.result = pipeline.Result{PR: &domain.ItemRef{Number: 14, IsPR: true, HeadSHA: "c1"}}
	env2.send(userTrace)
	env2.tick()

	for _, e := range []*dispatchEnv{env, env2} {
		ws, err := e.store.Watches(context.Background(), domain.WatchWatching)
		require.NoError(t, err)
		assert.Empty(t, ws)
	}
}

func TestDispatcherRoutesServiceToItsTarget(t *testing.T) {
	env := newDispatchEnv(t)
	own := &route{repo: "acme/payments", target: nopTargetForTest{}}
	env.d.routes["payments"] = own
	env.d.byRepo[own.repo] = own
	env.d.handle(context.Background(), domain.LogEvent{Timestamp: env.clock.now(), Level: "error", Service: "payments", Message: userTrace}, false)
	env.tick()
	require.Equal(t, 1, env.runner.count())
	assert.Equal(t, "acme/payments", env.runner.calls[0].inc.Repo)
}

func (e *dispatchEnv) backoff(t *testing.T) domain.Backoff {
	t.Helper()
	b, _, err := e.store.Backoff(context.Background(), "o/r", userSignature(t).Key)
	require.NoError(t, err)
	return b
}

// A permanent problem (e.g. a missing token permission) must not pay for the
// same analysis every hour.
func TestDispatcherBackoffGrowsUpToADay(t *testing.T) {
	env := newDispatchEnv(t)
	env.runner.err = errors.New("open PR: 403")
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 24, 24} {
		env.send(userTrace)
		env.tick()
		require.Equal(t, i+1, env.runner.count())
		assert.Equal(t, want*time.Hour, env.backoff(t).Until.Sub(env.clock.now()))
		env.clock.add(want * time.Hour)
	}
	env.runner.err = nil
	env.send(userTrace)
	env.tick()
	assert.Zero(t, env.backoff(t).Failures, "a successful run starts over")
}

func TestDispatcherRetriesSoonWhenLLMWasUnavailable(t *testing.T) {
	env := newDispatchEnv(t)
	env.runner.err = fmt.Errorf("triage: %w", pipeline.ErrLLMUnavailable)
	env.send(userTrace)
	env.tick()
	b := env.backoff(t)
	assert.Equal(t, 5*time.Minute, b.Until.Sub(env.clock.now()))
	assert.Zero(t, b.Failures)
}

// GitHub going down after the analysis was paid for is not a reason to pay
// again within minutes, nor to wait ever longer.
func TestDispatcherOutageAfterAnalysisWaitsAnHour(t *testing.T) {
	env := newDispatchEnv(t)
	env.runner.err = fmt.Errorf("open PR: %w", &resilience.HTTPError{Op: "github", StatusCode: 502})
	for range 2 {
		env.send(userTrace)
		env.tick()
		assert.Equal(t, time.Hour, env.backoff(t).Until.Sub(env.clock.now()))
		env.clock.add(time.Hour)
	}
}

func TestDispatcherLimitsRunsPerHour(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.maxRunsPerHour = 1
	env.send(userTrace)
	env.tick()
	env.clock.add(10 * time.Minute)
	env.send(orderTrace)
	env.tick()
	require.Equal(t, 1, env.runner.count(), "the second error waits")

	env.clock.add(49 * time.Minute)
	env.send(orderTrace)
	env.tick()
	require.Equal(t, 1, env.runner.count())
	env.clock.add(time.Minute)
	env.send(orderTrace)
	env.tick()
	assert.Equal(t, 2, env.runner.count(), "it runs once the hour has passed")
}

func TestDispatcherUnavailableLLMDoesNotUseTheHourlyLimit(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.maxRunsPerHour = 1
	env.runner.err = pipeline.ErrLLMUnavailable
	env.send(userTrace)
	env.tick()
	env.runner.err = nil
	env.send(orderTrace)
	env.tick()
	assert.Equal(t, 2, env.runner.count())
}

func TestEnrichSkipsHugeFiles(t *testing.T) {
	files := enrich(context.Background(), []string{"big.go", "a.go"}, staticFetcher{"big.go": strings.Repeat("x", patch.MaxFileBytes+1), "a.go": "x"})
	require.Len(t, files, 1)
	assert.Equal(t, "a.go", files[0].Path)
}

// An incident may queue for a pipeline slot for minutes; the hourly limit
// counts from when it really starts.
func TestDispatcherCountsARunFromItsStart(t *testing.T) {
	env := newDispatchEnv(t)
	env.d.maxRunsPerHour = 1
	env.d.sem = make(chan struct{}, 1)
	env.d.sem <- struct{}{}
	env.send(userTrace)
	env.d.tick(context.Background())
	time.Sleep(50 * time.Millisecond) // the incident is now queued
	env.clock.add(30 * time.Minute)
	<-env.d.sem
	env.d.wait()
	require.Equal(t, 1, env.runner.count())

	env.clock.add(40 * time.Minute)
	env.send(orderTrace)
	env.tick()
	assert.Equal(t, 1, env.runner.count(), "only 40 minutes since the first run started")
}
