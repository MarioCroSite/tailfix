package app

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

// visitor advances one CI watch (ciwatch.Watcher).
type visitor interface {
	Visit(ctx context.Context, w domain.CIWatch) (domain.CIWatch, error)
}

// maxBackoffShift caps the wait between visits at 32 intervals.
const maxBackoffShift = 5

// poller visits active CI watches at most once per interval each, doubling the
// wait for every consecutive failure that cost an LLM call.
type poller struct {
	store    ports.StateStore
	visitors func(repo string) visitor // nil visitor: repo has no CI watching
	interval time.Duration
	sem      chan struct{} // shared with the dispatcher's pipelines
	now      func() time.Time
	log      *slog.Logger
	wg       sync.WaitGroup

	visitTimeout time.Duration // 0 = unbounded

	mu       sync.Mutex
	inFlight map[string]bool // repo#pr being visited by this process
}

func newPoller(store ports.StateStore, visitors func(string) visitor, interval time.Duration, sem chan struct{}, now func() time.Time, log *slog.Logger) *poller {
	return &poller{store: store, visitors: visitors, interval: interval, sem: sem, now: now, log: log, inFlight: map[string]bool{}}
}

func (p *poller) due(w domain.CIWatch, now time.Time) bool {
	return w.CheckedAt.IsZero() || now.Sub(w.CheckedAt) >= p.interval<<min(w.Failures, maxBackoffShift)
}

// tick starts a visit for every watch that is due.
func (p *poller) tick(ctx context.Context) {
	watches, err := p.store.Watches(ctx, domain.WatchWatching)
	if err != nil {
		p.log.Warn("list CI watches", "err", err)
		return
	}
	now := p.now()
	for _, w := range watches {
		if !p.due(w, now) {
			continue
		}
		v := p.visitors(w.Repo)
		if v == nil {
			continue
		}
		key := watchKey(w)
		p.mu.Lock()
		busy := p.inFlight[key]
		p.inFlight[key] = true
		p.mu.Unlock()
		if busy {
			continue
		}
		p.wg.Go(func() {
			defer func() { p.mu.Lock(); delete(p.inFlight, key); p.mu.Unlock() }()
			p.visit(ctx, v, w)
		})
	}
}

func (p *poller) visit(ctx context.Context, v visitor, listed domain.CIWatch) {
	log := p.log.With("repo", listed.Repo, "pr", listed.PRNumber)
	// The slot comes first: it bounds the locks, and so the DB connections they hold.
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-p.sem }()
	release, ok, err := p.store.TryLockSignature(ctx, listed.Repo, "ci-watch:"+strconv.Itoa(listed.PRNumber))
	if err != nil || !ok {
		if err != nil {
			log.Warn("CI watch lock", "err", err)
		}
		return
	}
	defer release()

	// Re-read under the lock: another instance may have advanced the watch
	// since it was listed, and visiting a stale LastSHA would look like a
	// foreign push.
	w, found, err := p.current(ctx, listed)
	if err != nil {
		log.Warn("re-read CI watch", "err", err)
		return
	}
	if !found || !p.due(w, p.now()) {
		return
	}

	visitCtx := ctx
	if p.visitTimeout > 0 {
		var cancelVisit context.CancelFunc
		visitCtx, cancelVisit = context.WithTimeout(ctx, p.visitTimeout)
		defer cancelVisit()
	}
	updated, err := v.Visit(visitCtx, w)
	if err != nil {
		log.Warn("CI watch visit failed, will retry", "err", err)
	}
	// Saved even after a shutdown signal, so a pushed commit is never forgotten.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeWriteTimeout)
	defer cancel()
	if err := p.store.SaveWatch(saveCtx, updated); err != nil {
		log.Error("save CI watch", "err", err)
	}
	if updated.State != w.State {
		log.Info("CI watch finished", "state", updated.State, "attempts", updated.Attempts)
	}
}

func (p *poller) current(ctx context.Context, listed domain.CIWatch) (domain.CIWatch, bool, error) {
	watches, err := p.store.Watches(ctx, domain.WatchWatching)
	if err != nil {
		return domain.CIWatch{}, false, err
	}
	for _, w := range watches {
		if watchKey(w) == watchKey(listed) {
			return w, true, nil
		}
	}
	return domain.CIWatch{}, false, nil
}

func watchKey(w domain.CIWatch) string { return w.Repo + "#" + strconv.Itoa(w.PRNumber) }

// wait blocks until every started visit has finished.
func (p *poller) wait() { p.wg.Wait() }
