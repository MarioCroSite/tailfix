package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/MarioCroSite/tailfix/internal/branchname"
	"github.com/MarioCroSite/tailfix/internal/config"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/patch"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/signature"
	"github.com/MarioCroSite/tailfix/internal/usecases/ciwatch"
	"github.com/MarioCroSite/tailfix/internal/usecases/dedup"
	"github.com/MarioCroSite/tailfix/internal/usecases/detect"
	"github.com/MarioCroSite/tailfix/internal/usecases/pipeline"
)

const (
	// maxDeferred bounds events held while a repository tree is unavailable.
	maxDeferred = 1000
	// skipSuppression is how long a skipped signature stays quiet.
	skipSuppression = 5 * time.Minute
	// failureBackoff is how long a signature waits after a failed run; it
	// doubles with every further failure, up to maxFailureBackoff.
	failureBackoff    = time.Hour
	maxFailureBackoff = 24 * time.Hour
	// unavailableBackoff applies when the LLM was down before anything was spent.
	unavailableBackoff = 5 * time.Minute
	// maxEnrichFiles bounds the source files fetched for one incident.
	maxEnrichFiles = 3
	// storeWriteTimeout bounds recording a run's outcome after shutdown began.
	storeWriteTimeout = 10 * time.Second
)

// route is everything tailfix needs to act on one target repository.
type route struct {
	repo    string // "owner/repo", or "default" when no SCM is configured
	target  ports.PRTarget
	fetcher ports.FileFetcher  // nil without SCM
	tracker ports.IssueTracker // nil without SCM
	index   *repomap.Cache     // nil without SCM → heuristic signatures
	checker *dedup.Checker     // nil without SCM → no GitHub dedup
	ci      *ciwatch.Watcher   // nil when CI watching is off or there is no SCM
}

type runFunc func(ctx context.Context, r *route, inc domain.Incident, pub pipeline.Publish) (pipeline.Result, error)

type dispatcherDeps struct {
	det            *detect.Detector
	store          ports.StateStore
	routes         map[string]*route // service → route
	fallback       *route            // services without a target
	ownQuery       map[string]bool   // services read by their own loki_query worker
	naming         func(service string) config.Naming
	minOcc         func(service string) int
	run            runFunc
	now            func() time.Time
	log            *slog.Logger
	maxPipelines   int
	maxRunsPerHour int // 0 = unlimited
}

// dispatcher turns error events into incidents and incidents into PRs or
// issues: route → repository index → signature → detector → dedup → pipeline.
type dispatcher struct {
	dispatcherDeps
	byRepo map[string]*route
	sem    chan struct{}
	wg     sync.WaitGroup

	mu       sync.Mutex
	deferred []domain.LogEvent
	runs     []time.Time // starts within the last hour, oldest first
}

func newDispatcher(deps dispatcherDeps) *dispatcher {
	d := &dispatcher{dispatcherDeps: deps, byRepo: map[string]*route{}, sem: make(chan struct{}, deps.maxPipelines)}
	if d.routes == nil {
		d.routes = map[string]*route{}
	}
	for _, r := range d.routes {
		d.byRepo[r.repo] = r
	}
	d.byRepo[d.fallback.repo] = d.fallback
	return d
}

func (d *dispatcher) routeFor(service string) *route {
	if r, ok := d.routes[service]; ok {
		return r
	}
	return d.fallback
}

// handle signs one error event and feeds it to the detector. Events from
// the default worker for services with their own query are dropped (that
// worker reads them too). If the repository tree cannot be read, the event
// is deferred: a heuristic signature could differ and open a duplicate PR.
func (d *dispatcher) handle(ctx context.Context, e domain.LogEvent, fromDefault bool) {
	if fromDefault && d.ownQuery[e.Service] {
		return
	}
	r := d.routeFor(e.Service)
	var ix *repomap.Index
	if r.index != nil {
		var err error
		if ix, err = r.index.Index(ctx); err != nil {
			d.deferEvent(e, err)
			return
		}
	}
	sig := signature.Compute(e.Service, e.Message, ix)
	d.det.Add(detect.Key{Repo: r.repo, Signature: sig.Key}, d.minOcc(e.Service), sig, e, d.now())
}

func (d *dispatcher) deferEvent(e domain.LogEvent, cause error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.deferred) >= maxDeferred {
		d.deferred = d.deferred[1:]
		d.log.Warn("deferred event buffer full, dropping the oldest event")
	}
	if len(d.deferred) == 0 {
		d.log.Warn("repository tree unavailable, deferring error events", "err", cause)
	}
	d.deferred = append(d.deferred, e)
}

func (d *dispatcher) deferredLen() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.deferred)
}

// tick retries deferred events and dispatches every incident that is due.
func (d *dispatcher) tick(ctx context.Context) {
	d.mu.Lock()
	pending := d.deferred
	d.deferred = nil
	d.mu.Unlock()
	for _, e := range pending {
		d.handle(ctx, e, false)
	}
	for _, inc := range d.det.Due(d.now()) {
		r := d.byRepo[inc.Repo]
		if r == nil {
			r = d.fallback
		}
		d.wg.Go(func() {
			d.process(ctx, r, inc)
		})
	}
}

// wait blocks until every dispatched incident has finished.
func (d *dispatcher) wait() { d.wg.Wait() }

func (d *dispatcher) process(ctx context.Context, r *route, inc domain.Incident) {
	log := d.log.With("incident_id", inc.ID, "signature", inc.SignatureShort, "repo", inc.Repo)
	key := detect.Key{Repo: inc.Repo, Signature: inc.Signature}
	releaseUntil := d.now() // when the detector may fire this signature again

	defer func() { d.det.Release(key, releaseUntil) }()

	// Take the pipeline slot before any store or GitHub work: it bounds the
	// signature locks, and so the database connections they hold.
	select {
	case d.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-d.sem }()
	now := d.now() // after queueing, which can take minutes
	releaseUntil = now

	if err := d.store.RecordOccurrences(ctx, inc.Repo, inc.Signature, inc.Occurrences, now); err != nil {
		log.Warn("record occurrences", "err", err)
	}

	unlock, ok, err := d.store.TryLockSignature(ctx, inc.Repo, inc.Signature)
	if err != nil || !ok {
		if err != nil {
			log.Warn("signature lock", "err", err)
		} else {
			log.Info("signature is being handled elsewhere, skipping")
		}
		releaseUntil = now.Add(skipSuppression)
		return
	}
	defer unlock()

	previous, found, err := d.store.Backoff(ctx, inc.Repo, inc.Signature)
	if err != nil {
		log.Warn("read backoff", "err", err)
	} else if found && now.Before(previous.Until) {
		log.Info("signature in backoff after a failure, skipping", "until", previous.Until)
		releaseUntil = previous.Until
		return
	}

	decision := dedup.Decision{Proceed: true, Attempt: 1}
	if r.checker != nil {
		if decision, err = r.checker.Check(ctx, inc.Signature); err != nil {
			log.Error("dedup check failed, backing off", "err", err)
			// Nothing was spent, so the failure count stays as it is.
			releaseUntil = d.setBackoff(ctx, inc, domain.Backoff{Until: now.Add(failureBackoff), Failures: previous.Failures})
			return
		}
		if !decision.Proceed {
			log.Info("skipping: already handled on GitHub", "reason", decision.Reason)
			releaseUntil = now.Add(skipSuppression)
			return
		}
	}

	if ok, until := d.startRun(now); !ok {
		log.Warn("pipeline.max_runs_per_hour reached, skipping; the error is handled if it occurs again later", "until", until)
		releaseUntil = until
		return
	}

	inc.SourceFiles = enrich(ctx, inc.Frames, r.fetcher)
	pub := d.publish(r, inc, decision, now)

	res, err := d.run(ctx, r, inc, pub)
	// The run may outlive a shutdown signal; record its outcome regardless.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeWriteTimeout)
	defer cancel()
	if err != nil {
		log.Error("pipeline error, backing off", "err", err)
		if errors.Is(err, pipeline.ErrLLMUnavailable) {
			d.refundRun(now)
		}
		releaseUntil = d.setBackoff(writeCtx, inc, nextBackoff(previous, err, now))
		return
	}
	if previous.Failures > 0 {
		d.setBackoff(writeCtx, inc, domain.Backoff{Until: now})
	}
	for _, ref := range []*domain.ItemRef{res.PR, res.Issue} {
		if ref == nil {
			continue
		}
		if err := d.store.RecordItem(writeCtx, inc.Repo, inc.Signature, *ref); err != nil {
			log.Warn("record item", "err", err)
		}
	}
	if res.PR != nil && r.ci != nil && res.PR.HeadSHA != "" {
		watch := domain.CIWatch{
			Repo: inc.Repo, PRNumber: res.PR.Number, Signature: inc.Signature, Branch: pub.Branch,
			LastSHA: res.PR.HeadSHA, State: domain.WatchWatching, StartedAt: now, HeadSince: now,
		}
		if _, err := d.store.CreateWatchIfAbsent(writeCtx, watch); err != nil {
			log.Warn("create CI watch", "err", err)
		}
	}
	if r.checker == nil {
		// Without GitHub dedup nothing else stops an immediate re-run.
		releaseUntil = now.Add(skipSuppression)
	}
}

// nextBackoff decides how long a signature waits after a failed run. Failures
// that need a human, such as a missing token permission, wait ever longer
// because every retry pays for the same analysis; outages pass by themselves.
func nextBackoff(previous domain.Backoff, err error, now time.Time) domain.Backoff {
	switch {
	case errors.Is(err, pipeline.ErrLLMUnavailable):
		return domain.Backoff{Until: now.Add(unavailableBackoff), Failures: previous.Failures}
	case ports.IsOutage(err):
		return domain.Backoff{Until: now.Add(failureBackoff), Failures: previous.Failures}
	}
	wait := min(failureBackoff<<min(previous.Failures, 10), maxFailureBackoff)
	return domain.Backoff{Until: now.Add(wait), Failures: previous.Failures + 1}
}

// startRun claims one of the maxRunsPerHour runs, or reports when the next one
// becomes free.
func (d *dispatcher) startRun(now time.Time) (ok bool, until time.Time) {
	if d.maxRunsPerHour <= 0 {
		return true, time.Time{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for len(d.runs) > 0 && now.Sub(d.runs[0]) >= time.Hour {
		d.runs = d.runs[1:]
	}
	if len(d.runs) >= d.maxRunsPerHour {
		return false, d.runs[0].Add(time.Hour)
	}
	d.runs = append(d.runs, now)
	return true, time.Time{}
}

// refundRun gives back a run that started at the given time and spent nothing.
func (d *dispatcher) refundRun(started time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if i := slices.IndexFunc(d.runs, started.Equal); i >= 0 {
		d.runs = slices.Delete(d.runs, i, i+1)
	}
}

func (d *dispatcher) setBackoff(ctx context.Context, inc domain.Incident, b domain.Backoff) time.Time {
	if err := d.store.SetBackoff(ctx, inc.Repo, inc.Signature, b); err != nil {
		d.log.Warn("store backoff", "err", err, "signature", inc.SignatureShort)
	}
	return b.Until
}

// publish describes the branch, title, body framing and labels for a run.
func (d *dispatcher) publish(r *route, inc domain.Incident, decision dedup.Decision, now time.Time) pipeline.Publish {
	n := d.naming(inc.Service)
	vars := branchname.Vars{Prefix: n.Prefix, Team: n.Team, Signature: inc.SignatureShort, Slug: inc.Slug, Service: inc.Service, Date: now}
	branch, err := n.Template.Render(vars, decision.Attempt)
	if err != nil {
		// e.g. a slug that makes the configured template an invalid ref.
		branch = fmt.Sprintf("%s/%s-%s", n.Prefix, n.Team, inc.SignatureShort)
		if decision.Attempt > 1 {
			branch += fmt.Sprintf("-%d", decision.Attempt)
		}
		d.log.Warn("branch template render failed, using fallback", "err", err, "branch", branch)
	}
	code := n.Team + "-" + inc.SignatureShort
	pub := pipeline.Publish{
		Branch:      branch,
		TitlePrefix: "[" + code + "] ",
		Header:      previousHeader(code, decision.Previous),
		Marker:      ports.Marker(inc.Signature),
		Labels:      []string{n.Label},
	}
	if r.checker != nil {
		pub.Recheck = func(ctx context.Context) (bool, string, error) {
			fresh, err := r.checker.Fresh(ctx, inc.Signature)
			if err != nil {
				return false, "", err
			}
			return !fresh.Proceed, fresh.Reason, nil
		}
	}
	return pub
}

// previousHeader is the first line of a new PR or issue body when the error
// was handled before.
func previousHeader(code string, prev *ports.TrackedItem) string {
	if prev == nil {
		return ""
	}
	how := "was closed."
	if prev.Ref.IsPR {
		how = "was closed without merging."
		if prev.Merged {
			how = "was merged."
		}
	}
	return fmt.Sprintf("This error (%s) occurred again after #%d %s", code, prev.Ref.Number, how)
}

// enrich fetches up to maxEnrichFiles in-repo files from the stack trace.
// Errors and files over the size budget are skipped: enrichment is best-effort.
func enrich(ctx context.Context, frames []string, fetcher ports.FileFetcher) []domain.SourceFile {
	if fetcher == nil {
		return nil
	}
	var out []domain.SourceFile
	var budget patch.Budget
	for _, path := range frames {
		if len(out) == maxEnrichFiles {
			break
		}
		content, err := fetcher.FetchFile(ctx, path)
		if err != nil || !budget.Take(content) {
			continue
		}
		out = append(out, domain.SourceFile{Path: path, Content: content})
	}
	return out
}
