package ciwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/MarioCroSite/tailfix/internal/cilog"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ghtext"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/sanitizer"
)

const (
	commentExcerptLines = 60
	// maxFailures consecutive failed visits end a watch; with the poller's
	// growing waits that is about half an hour at the default interval.
	maxFailures       = 5
	maxCauseInMessage = 60
	giveUpTimeout     = 30 * time.Second
	markerPrefix      = "<!-- tailfix:signature="
	sectionHeading    = "## CI fixes by tailfix"
)

// Config bounds one watch.
type Config struct {
	MaxAttempts  int           // CI fix commits per PR
	StartTimeout time.Duration // no check run by then → give up
	MaxWatch     time.Duration // a watch never runs longer
	LLMAttempts  int           // LLM calls per fix attempt
	BaseBranch   string
}

// Watcher visits CI watches of one repository.
type Watcher struct {
	host  ports.CIHost
	llm   ports.LLMProvider
	index func(context.Context) (*repomap.Index, error)
	cfg   Config
	now   func() time.Time
	log   *slog.Logger
}

// NewWatcher returns a watcher; nil now and log get defaults.
func NewWatcher(host ports.CIHost, llm ports.LLMProvider, index func(context.Context) (*repomap.Index, error), cfg Config, now func() time.Time, log *slog.Logger) *Watcher {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &Watcher{host: host, llm: llm, index: index, cfg: cfg, now: now, log: log}
}

// Visit looks at the watch's PR once and returns the updated watch. On an
// error the watch keeps its attempts and the caller retries on a later poll.
// Failures after the LLM was asked are counted, because every retry pays for
// the same calls again; after maxFailures in a row the watch gives up.
// Outages are not counted: they pass by themselves.
func (w *Watcher) Visit(ctx context.Context, watch domain.CIWatch) (domain.CIWatch, error) {
	askedLLM := false
	updated, err := w.visit(ctx, watch, &askedLLM)
	if err == nil || !askedLLM || ports.IsOutage(err) {
		return updated, err
	}
	updated.Failures++
	if updated.Failures < maxFailures {
		return updated, err
	}
	log := w.log.With("repo", watch.Repo, "pr", watch.PRNumber)
	log.Warn("CI watch keeps failing, giving up", "failures", updated.Failures, "err", err)
	// The visit may have failed because its time ran out.
	giveUpCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), giveUpTimeout)
	defer cancel()
	done, commentErr := w.giveUp(giveUpCtx, updated, fmt.Sprintf("tailfix stopped watching this PR: it could not process the CI failure %d times in a row. "+
		"The tailfix log has the reason.", updated.Failures))
	if commentErr != nil {
		log.Warn("comment on giving up failed", "err", commentErr)
		done.State = domain.WatchGaveUp
	}
	return done, nil
}

func (w *Watcher) visit(ctx context.Context, watch domain.CIWatch, askedLLM *bool) (domain.CIWatch, error) {
	now := w.now()
	watch.CheckedAt = now
	log := w.log.With("repo", watch.Repo, "pr", watch.PRNumber)

	// max_watch ends every watch, including one whose GitHub calls keep failing.
	if now.Sub(watch.StartedAt) > w.cfg.MaxWatch {
		return w.maxWatchReached(ctx, watch)
	}

	pr, err := w.host.GetPR(ctx, watch.PRNumber)
	if err != nil {
		return watch, err
	}
	if handedOver(pr, watch) {
		log.Info("PR is no longer tailfix's draft, stopping")
		watch.State = domain.WatchStopped
		return watch, nil
	}

	checks, err := w.host.Checks(ctx, watch.LastSHA)
	if err != nil {
		return watch, err
	}
	headSince := watch.HeadSince
	if headSince.IsZero() {
		headSince = watch.StartedAt
	}
	if len(checks) == 0 {
		if now.Sub(headSince) > w.cfg.StartTimeout {
			return w.giveUp(ctx, watch, fmt.Sprintf("tailfix stopped watching this PR: no CI check started within %s. "+
				"If your workflows skip draft pull requests, CI will run once the PR is marked ready for review.", w.cfg.StartTimeout))
		}
		return watch, nil
	}
	var pending, failed []ports.CheckResult
	for _, c := range checks {
		switch {
		case !c.Completed:
			pending = append(pending, c)
		case c.Conclusion != "success" && c.Conclusion != "neutral" && c.Conclusion != "skipped":
			failed = append(failed, c)
		}
	}
	if len(pending) > 0 {
		return watch, nil
	}
	if len(failed) == 0 {
		return w.passed(ctx, watch, pr)
	}

	failures, err := w.readFailures(ctx, failed)
	if err != nil {
		return watch, err
	}
	baseFailed, err := w.baseFailures(ctx)
	if err != nil {
		return watch, err
	}
	prFiles, err := w.host.PRFiles(ctx, watch.PRNumber)
	if err != nil {
		return watch, err
	}
	*askedLLM = true
	v, err := Classify(ctx, w.llm, failures, baseFailed, prFiles)
	if err != nil {
		return watch, err
	}

	switch {
	case v.OldBehaviour != "":
		return w.giveUp(ctx, watch, fmt.Sprintf("tailfix stopped: the existing test `%s` asserts the behaviour this PR fixes. "+
			"If the new behaviour is right, please adapt that test by hand — tailfix never changes existing tests.\n\n"+
			"**Cause:** %s", v.OldBehaviour, v.Cause))
	case len(v.Ours) > 0:
		return w.fix(ctx, watch, v, prFiles, now)
	}

	if !watch.RerunDone && rerunnable(v.NotOurs) {
		for _, id := range runIDs(v.NotOurs) {
			if err := w.host.RerunFailedJobs(ctx, id); err != nil {
				return watch, err
			}
		}
		log.Info("re-running failed jobs not caused by tailfix", "checks", checkNames(checksOf(v.NotOurs)))
		watch.RerunDone = true
		watch.Failures = 0
		return watch, nil
	}
	return w.giveUp(ctx, watch, notOursComment(v.NotOurs, baseFailed))
}

// maxWatchReached ends a watch that ran longer than max_watch. If the PR
// cannot even be read, nothing is written (its draft state is unknown).
func (w *Watcher) maxWatchReached(ctx context.Context, watch domain.CIWatch) (domain.CIWatch, error) {
	pr, err := w.host.GetPR(ctx, watch.PRNumber)
	if err != nil {
		w.log.Warn("CI watch exceeded max_watch and the PR cannot be read; giving up silently", "pr", watch.PRNumber, "err", err)
		watch.State = domain.WatchGaveUp
		return watch, nil
	}
	if handedOver(pr, watch) {
		watch.State = domain.WatchStopped
		return watch, nil
	}
	msg := fmt.Sprintf("tailfix stopped watching this PR: CI did not finish within %s.", w.cfg.MaxWatch)
	if checks, err := w.host.Checks(ctx, watch.LastSHA); err == nil {
		var pending []ports.CheckResult
		for _, c := range checks {
			if !c.Completed {
				pending = append(pending, c)
			}
		}
		if len(pending) > 0 {
			msg += " Still pending: " + checkNames(pending) + "."
		}
	}
	return w.giveUp(ctx, watch, msg)
}

// stillOurs re-reads the PR right before tailfix writes to it.
func (w *Watcher) stillOurs(ctx context.Context, watch domain.CIWatch) (bool, error) {
	pr, err := w.host.GetPR(ctx, watch.PRNumber)
	if err != nil {
		return false, err
	}
	return !handedOver(pr, watch), nil
}

// handedOver reports whether the PR is no longer tailfix's to touch.
func handedOver(pr ports.PRState, watch domain.CIWatch) bool {
	return !pr.Draft || !pr.Open || pr.Merged || pr.HeadSHA != watch.LastSHA
}

func (w *Watcher) fix(ctx context.Context, watch domain.CIWatch, v Verdict, prFiles []ports.PRFile, now time.Time) (domain.CIWatch, error) {
	if watch.Attempts >= w.cfg.MaxAttempts {
		return w.giveUp(ctx, watch, w.failureComment(ctx, watch, v, ""))
	}
	ix, err := w.index(ctx)
	if err != nil {
		return watch, err
	}
	res, err := Fix(ctx, w.llm, w.host, ix, watch, v, prFiles, w.cfg.LLMAttempts)
	if err != nil {
		return watch, err
	}
	if res.Files == nil {
		return w.giveUp(ctx, watch, w.failureComment(ctx, watch, v,
			"No valid follow-up patch could be produced: "+strings.Join(res.Diagnostics, "; ")))
	}

	// The PR may have been handed over while the fix was computed.
	if ours, err := w.stillOurs(ctx, watch); err != nil || !ours {
		if err == nil {
			watch.State = domain.WatchStopped
		}
		return watch, err
	}
	attempt := watch.Attempts + 1
	msg := fmt.Sprintf("fix(ci): tailfix attempt %d/%d — %s", attempt, w.cfg.MaxAttempts, truncate(v.Cause, maxCauseInMessage))
	sha, err := w.host.PushCommit(ctx, watch.Branch, watch.LastSHA, res.Files, ghtext.NeutralizeMentions(msg))
	if errors.Is(err, ports.ErrNotFastForward) {
		watch.State = domain.WatchStopped
		return watch, nil
	}
	if err != nil {
		return watch, err
	}
	watch.History = append(watch.History, domain.CIAttempt{
		Attempt: attempt, At: now, FailedCheck: v.Ours[0].Check.Name, Cause: v.Cause, Change: res.Change, Commit: sha,
	})
	watch.Attempts = attempt
	watch.LastSHA = sha
	watch.HeadSince = now
	watch.RerunDone = false
	watch.Failures = 0
	return watch, nil
}

func (w *Watcher) passed(ctx context.Context, watch domain.CIWatch, _ ports.PRState) (domain.CIWatch, error) {
	if watch.Attempts > 0 {
		// Re-read: the body may have changed and the PR may have been handed over.
		pr, err := w.host.GetPR(ctx, watch.PRNumber)
		if err != nil {
			return watch, err
		}
		if handedOver(pr, watch) {
			watch.State = domain.WatchStopped
			return watch, nil
		}
		if err := w.host.UpdatePRBody(ctx, watch.PRNumber, withSection(pr.Body, ghtext.NeutralizeMentions(fixesSection(watch)))); err != nil {
			return watch, err
		}
	}
	watch.State = domain.WatchPassed
	return watch, nil
}

func (w *Watcher) giveUp(ctx context.Context, watch domain.CIWatch, comment string) (domain.CIWatch, error) {
	if ours, err := w.stillOurs(ctx, watch); err != nil || !ours {
		if err == nil {
			watch.State = domain.WatchStopped
		}
		return watch, err
	}
	if err := w.host.Comment(ctx, watch.PRNumber, ghtext.NeutralizeMentions(comment)); err != nil {
		return watch, err
	}
	watch.State = domain.WatchGaveUp
	return watch, nil
}

func (w *Watcher) readFailures(ctx context.Context, failed []ports.CheckResult) ([]Failure, error) {
	out := make([]Failure, 0, len(failed))
	for _, c := range failed {
		c.Summary = sanitizer.Redact(c.Summary)
		f := Failure{Check: c}
		if c.Actions && c.JobID != 0 {
			raw, err := w.host.JobLog(ctx, c.JobID)
			if err != nil {
				return nil, err
			}
			f.Excerpt = cilog.Excerpt(raw)
		}
		out = append(out, f)
	}
	return out, nil
}

// baseFailures names the checks that also fail on the base branch head.
func (w *Watcher) baseFailures(ctx context.Context) (map[string]bool, error) {
	head, err := w.host.BranchHead(ctx, w.cfg.BaseBranch)
	if err != nil {
		return nil, err
	}
	checks, err := w.host.Checks(ctx, head)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, c := range checks {
		if c.Completed && (c.Conclusion == "failure" || c.Conclusion == "error" || c.Conclusion == "timed_out") {
			out[c.Name] = true
		}
	}
	return out, nil
}

// failureComment explains what failed, what tailfix tried and what is left.
func (w *Watcher) failureComment(ctx context.Context, watch domain.CIWatch, v Verdict, note string) string {
	var sb strings.Builder
	sb.WriteString("tailfix could not get CI green on this PR.\n\n")
	last := v.Ours
	if len(last) == 0 {
		last = v.NotOurs
	}
	if len(last) > 0 {
		fmt.Fprintf(&sb, "**Last failure:** `%s` — %s\n", last[0].Check.Name, v.Cause)
	}
	if len(watch.History) > 0 {
		sb.WriteString("**Attempts:**\n")
		for _, h := range watch.History {
			fmt.Fprintf(&sb, "%d. %s → %s (%s)\n", h.Attempt, h.Cause, h.Change, shortSHA(h.Commit))
		}
	}
	if note != "" {
		fmt.Fprintf(&sb, "\n%s\n", note)
	}
	if advice, err := Suggest(ctx, w.llm, watch, v); err == nil && advice != "" {
		fmt.Fprintf(&sb, "\n**What is left for you:** %s\n", advice)
	} else if err != nil {
		w.log.Warn("CI give-up suggestion failed", "err", err)
	}
	if len(last) > 0 && last[0].Excerpt != "" {
		excerpt := firstLines(last[0].Excerpt, commentExcerptLines)
		fence := codeFence(excerpt)
		fmt.Fprintf(&sb, "\n<details><summary>Log excerpt</summary>\n\n%s\n%s\n%s\n</details>\n", fence, excerpt, fence)
	}
	return sb.String()
}

func notOursComment(failures []Failure, baseFailed map[string]bool) string {
	var sb strings.Builder
	sb.WriteString("tailfix did not change this PR further: the remaining CI failures are not caused by it.\n\n")
	for _, f := range failures {
		reason := "unrelated to this change"
		switch {
		case baseFailed[f.Check.Name]:
			reason = "fails on the base branch too"
		case f.Check.Conclusion == "cancelled" || f.Check.Conclusion == "timed_out" || cilog.IsInfrastructure(f.Excerpt):
			reason = "infrastructure problem"
		}
		fmt.Fprintf(&sb, "- `%s` — %s\n", f.Check.Name, reason)
	}
	sb.WriteString("\nRe-running the failed jobs did not help, or they cannot be re-run by tailfix.")
	return sb.String()
}

func fixesSection(watch domain.CIWatch) string {
	var sb strings.Builder
	sb.WriteString(sectionHeading + "\n")
	for _, h := range watch.History {
		fmt.Fprintf(&sb, "- Attempt %d (%s): `%s` failed — %s. Changed: %s.\n", h.Attempt, shortSHA(h.Commit), h.FailedCheck, h.Cause, h.Change)
	}
	fmt.Fprintf(&sb, "\nCI passed on %s.", shortSHA(watch.LastSHA))
	return sb.String()
}

// withSection inserts section before the signature marker, which must stay
// the body's last line for dedup.
func withSection(body, section string) string {
	i := strings.LastIndex(body, markerPrefix)
	if i < 0 {
		return strings.TrimRight(body, "\n") + "\n\n" + section
	}
	return strings.TrimRight(body[:i], "\n") + "\n\n" + section + "\n\n" + body[i:]
}

func rerunnable(failures []Failure) bool {
	for _, f := range failures {
		if f.Check.Actions && f.Check.RunID != 0 {
			return true
		}
	}
	return false
}

func runIDs(failures []Failure) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, f := range failures {
		if f.Check.Actions && f.Check.RunID != 0 && !seen[f.Check.RunID] {
			seen[f.Check.RunID] = true
			out = append(out, f.Check.RunID)
		}
	}
	return out
}

func checksOf(failures []Failure) []ports.CheckResult {
	out := make([]ports.CheckResult, 0, len(failures))
	for _, f := range failures {
		out = append(out, f.Check)
	}
	return out
}

func checkNames(checks []ports.CheckResult) string {
	names := make([]string, 0, len(checks))
	for _, c := range checks {
		names = append(names, "`"+c.Name+"`")
	}
	return strings.Join(names, ", ")
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// codeFence returns a Markdown fence longer than any backtick run in s, so
// log text cannot close it.
func codeFence(s string) string {
	fence := "```"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	return fence
}

func firstLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}
