// Package pipeline takes one incident from triage to a draft pull request or issue.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ghtext"
	"github.com/MarioCroSite/tailfix/internal/obs"
	"github.com/MarioCroSite/tailfix/internal/patch"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/schema"
)

// Output budgets per stage. They are caps, not targets, and cover the model's
// thinking as well as its short JSON answer: current models always think.
const (
	triageMaxTokens      = 8192
	analysisMaxTokens    = 8192
	remediationMaxTokens = 16000

	// maxTitleRunes keeps titles within GitHub's 256-character limit.
	maxTitleRunes = 250

	defaultRemediationAttempts = 2
)

// Schemas are static — computed once at package init so the hot path pays no cost.
var (
	triageSchema   = schema.MustFor[domain.TriageResult]()
	analysisSchema = schema.MustFor[domain.Analysis]()
	patchSchema    = schema.MustFor[domain.Patch]()
)

// ErrLLMUnavailable means a run ended before any LLM call succeeded because the
// LLM was down or throttling: nothing was spent and it is worth trying soon.
var ErrLLMUnavailable = errors.New("LLM unavailable")

// Pipeline runs incidents against one repository.
type Pipeline struct {
	llm      ports.LLMProvider
	target   ports.PRTarget
	status   ports.StatusReporter
	fetcher  ports.FileFetcher  // nil = only incident source files are editable
	issues   ports.IssueTracker // nil = no issue when the run ends without a PR
	attempts int
	log      *slog.Logger
}

// Publish describes how a run's outcome is published on GitHub.
type Publish struct {
	Branch      string
	TitlePrefix string   // e.g. "[PAY-3f9a1c] "
	Header      string   // previous-item sentence; "" when there is none
	Marker      string   // hidden signature marker, last line of every body
	Labels      []string // added to the PR or issue
	// Recheck runs right before opening a PR; skip=true abandons the PR
	// (e.g. a fast human or another instance opened one meanwhile).
	Recheck func(ctx context.Context) (skip bool, reason string, err error)
}

// Result is what a run produced. LLM or GitHub failures are returned as errors instead.
type Result struct {
	PR      *domain.ItemRef
	Issue   *domain.ItemRef
	Skipped string // why no PR was opened, when none was
}

// Limits for the sample events quoted in an issue body.
const (
	issueSampleEvents = 3
	issueSampleChars  = 4000
)

// Option configures a Pipeline.
type Option func(*Pipeline)

// WithFileFetcher lets the pipeline fetch affected files named by the analysis.
func WithFileFetcher(f ports.FileFetcher) Option {
	return func(p *Pipeline) { p.fetcher = f }
}

// WithRemediationAttempts sets how many remediation calls a run may make.
func WithRemediationAttempts(n int) Option {
	return func(p *Pipeline) {
		if n > 0 {
			p.attempts = n
		}
	}
}

// WithIssueTracker opens a GitHub issue with the analysis when a run ends
// without a PR (not a code fix, or no valid fix found).
func WithIssueTracker(t ports.IssueTracker) Option {
	return func(p *Pipeline) { p.issues = t }
}

// WithLogger replaces the default logger.
func WithLogger(log *slog.Logger) Option {
	return func(p *Pipeline) { p.log = log }
}

// New returns a pipeline; without options it opens no issues.
func New(provider ports.LLMProvider, target ports.PRTarget, status ports.StatusReporter, opts ...Option) *Pipeline {
	p := &Pipeline{
		llm:      provider,
		target:   target,
		status:   status,
		attempts: defaultRemediationAttempts,
		log:      slog.Default(),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Run handles one incident. A run without a pull request is not an error; the
// result says why.
func (p *Pipeline) Run(ctx context.Context, inc domain.Incident, pub Publish) (Result, error) {
	ctx = obs.WithFlowID(ctx, "flow-"+inc.ID)
	log := obs.LoggerFrom(ctx, p.log)

	p.status.Detected(inc)
	log.Info("pipeline started", "incident_id", inc.ID, "service", inc.Service, "signature", inc.SignatureShort)

	triage, err := p.triage(ctx, inc)
	if err != nil {
		if ports.IsOutage(err) {
			err = fmt.Errorf("%w: %w", ErrLLMUnavailable, err)
		}
		return Result{}, fmt.Errorf("triage: %w", err)
	}
	if !triage.Actionable {
		p.status.Skipped(inc.ID, triage.Summary)
		log.Info("pipeline skipped", "reason", triage.Summary)
		return p.noFix(ctx, inc, pub, notACodeFix, triage.Summary, "", triage.Summary)
	}

	analysis, err := p.analyse(ctx, inc, triage)
	if err != nil {
		return Result{}, fmt.Errorf("analysis: %w", err)
	}
	p.status.Planned(analysis.Plan)
	log.Info("pipeline analysis complete", "plan", analysis.Plan)

	files := p.editableFiles(ctx, inc, analysis)
	if len(files) == 0 {
		reason := "no editable source files: " + analysis.RootCause + " — " + analysis.Plan
		p.status.Skipped(inc.ID, reason)
		log.Info("pipeline skipped", "reason", reason)
		return p.noFix(ctx, inc, pub, notACodeFix, analysis.RootCause, analysis.Plan, reason)
	}

	p.status.Fixing()
	cs, outcome, err := p.remediate(ctx, inc, analysis, files)
	if err != nil {
		return Result{}, err
	}
	switch outcome {
	case noEdits:
		return p.noFix(ctx, inc, pub, notACodeFix, analysis.RootCause, analysis.Plan, "no source fix: "+analysis.RootCause)
	case exhausted:
		return p.noFix(ctx, inc, pub, noValidFix, analysis.RootCause, analysis.Plan, "remediation failed")
	}

	if pub.Recheck != nil {
		skip, reason, err := pub.Recheck(ctx)
		if err != nil {
			return Result{}, fmt.Errorf("re-check before opening PR: %w", err)
		}
		if skip {
			log.Info("pipeline skipped before opening PR", "reason", reason)
			return Result{Skipped: reason}, nil
		}
	}
	cs.Branch = pub.Branch
	cs.Labels = pub.Labels
	cs.PRTitle = ghtext.NeutralizeMentions(titleLine(pub.TitlePrefix + cs.PRTitle))
	cs.PRBody = joinParagraphs(pub.Header, ghtext.NeutralizeMentions(cs.PRBody), pub.Marker)

	pr, err := p.target.OpenDraftPR(ctx, cs)
	if err != nil {
		return Result{}, fmt.Errorf("open PR: %w", err)
	}
	p.status.Done(pr.URL)
	log.Info("pipeline done", "pr_url", pr.URL)
	return Result{PR: &pr}, nil
}

type noFixKind int

const (
	notACodeFix noFixKind = iota
	noValidFix
)

// noFix ends a run without a PR, opening an issue with the analysis when an
// issue tracker is configured.
func (p *Pipeline) noFix(ctx context.Context, inc domain.Incident, pub Publish, kind noFixKind, rootCause, action, reason string) (Result, error) {
	if p.issues == nil {
		return Result{Skipped: reason}, nil
	}
	title := "Not a code fix: "
	verdict := fmt.Sprintf("tailfix analysed this error (seen %d×) and concluded it is not fixable in source code.", inc.Occurrences)
	if kind == noValidFix {
		title = "No valid fix found: "
		verdict = fmt.Sprintf("tailfix analysed this error (seen %d×) but could not produce a valid fix within %d attempts.", inc.Occurrences, p.attempts)
	}
	if action == "" {
		action = "—"
	}
	body := joinParagraphs(
		pub.Header,
		verdict,
		"**Root cause:** "+rootCause,
		"**Suggested action:** "+action,
		sampleEvents(inc.Events),
		pub.Marker,
	)
	ref, err := p.issues.OpenIssue(ctx, ports.IssueRequest{
		Title: ghtext.NeutralizeMentions(titleLine(pub.TitlePrefix + title + inc.Pattern)),
		Body:  ghtext.NeutralizeMentions(body), Labels: pub.Labels,
	})
	if err != nil {
		return Result{}, fmt.Errorf("open issue: %w", err)
	}
	obs.LoggerFrom(ctx, p.log).Info("pipeline opened issue", "issue_url", ref.URL, "reason", reason)
	return Result{Issue: &ref, Skipped: reason}, nil
}

// sampleEvents quotes the newest few (already redacted) events, bounded in size.
func sampleEvents(events []domain.LogEvent) string {
	if len(events) == 0 {
		return ""
	}
	if len(events) > issueSampleEvents {
		events = events[len(events)-issueSampleEvents:]
	}
	var b strings.Builder
	for _, e := range events {
		b.WriteString(e.Message)
		b.WriteString("\n")
	}
	text := b.String()
	if len(text) > issueSampleChars {
		text = strings.ToValidUTF8(text[:issueSampleChars], "") + "\n…\n"
	}
	// A log line must not be able to close the fence.
	text = strings.ReplaceAll(text, "~~~", "~ ~ ~")
	return "**Sample events:**\n~~~\n" + text + "~~~"
}

// titleLine folds a title onto one line and bounds its length.
func titleLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxTitleRunes {
		s = string(r[:maxTitleRunes-1]) + "…"
	}
	return s
}

func joinParagraphs(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}

// editableFiles returns the files the patch may modify: incident source files
// plus affected files from the analysis, restricted to editable source paths
// and to the size budget of one prompt.
func (p *Pipeline) editableFiles(ctx context.Context, inc domain.Incident, analysis domain.Analysis) []domain.SourceFile {
	var files []domain.SourceFile
	seen := map[string]bool{}
	var budget patch.Budget
	fits := func(f domain.SourceFile) bool {
		if budget.Take(f.Content) {
			return true
		}
		obs.LoggerFrom(ctx, p.log).Warn("source file left out: too large for the prompt", "path", f.Path, "bytes", len(f.Content))
		return false
	}
	for _, f := range inc.SourceFiles {
		f.Path = patch.NormalizePath(f.Path)
		if seen[f.Path] || patch.CheckPath(f.Path) != nil || !utf8.ValidString(f.Content) {
			continue
		}
		seen[f.Path] = true
		if fits(f) {
			files = append(files, f)
		}
	}
	if p.fetcher == nil {
		return files
	}
	for _, raw := range analysis.AffectedFiles {
		path := patch.NormalizePath(raw)
		if seen[path] || patch.CheckPath(path) != nil {
			continue
		}
		seen[path] = true
		content, err := p.fetcher.FetchFile(ctx, path)
		if err != nil {
			if !errors.Is(err, ports.ErrFileNotFound) {
				obs.LoggerFrom(ctx, p.log).Warn("fetch affected file", "path", path, "err", err)
			}
			continue
		}
		// Non-UTF-8 files (e.g. Latin-1 sources) would be corrupted by JSON encoding.
		if !utf8.ValidString(content) {
			continue
		}
		if f := (domain.SourceFile{Path: path, Content: content}); fits(f) {
			files = append(files, f)
		}
	}
	return files
}

type remediationOutcome int

const (
	patched   remediationOutcome = iota
	noEdits                      // the model found no source fix
	exhausted                    // no valid patch within p.attempts
)

// remediate asks the LLM for edits and validates them, feeding diagnostics
// back for up to p.attempts calls. Errors are reserved for failed LLM calls.
func (p *Pipeline) remediate(ctx context.Context, inc domain.Incident, analysis domain.Analysis, files []domain.SourceFile) (domain.ChangeSet, remediationOutcome, error) {
	log := obs.LoggerFrom(ctx, p.log)
	originals := make(map[string]string, len(files))
	for _, f := range files {
		originals[f.Path] = f.Content
	}

	var diags []string
	for attempt := 1; attempt <= p.attempts; attempt++ {
		req := remediationRequest(inc, analysis, files, diags)
		resp, err := p.llm.Complete(ctx, ports.LLMRequest{
			System:     req.System,
			User:       req.User,
			Schema:     patchSchema,
			SchemaName: "Patch",
			MaxTokens:  remediationMaxTokens,
		})
		if errors.Is(err, ports.ErrOutputTruncated) {
			diags = []string{"response was truncated: return fewer, smaller edits"}
			log.Warn("remediation attempt rejected", "attempt", attempt, "diagnostics", diags)
			continue
		}
		if err != nil {
			return domain.ChangeSet{}, patched, fmt.Errorf("remediation: %w", err)
		}

		var pt domain.Patch
		if err := resp.Decode(&pt); err != nil {
			diags = []string{"response was not valid JSON for the Patch schema: " + err.Error()}
			log.Warn("remediation attempt rejected", "attempt", attempt, "diagnostics", diags)
			continue
		}
		if len(pt.Edits) == 0 {
			reason := "no source fix: " + analysis.RootCause + " — " + analysis.Plan
			p.status.Skipped(inc.ID, reason)
			log.Info("pipeline skipped", "reason", reason)
			return domain.ChangeSet{}, noEdits, nil
		}

		changed, vDiags := patch.Validate(originals, pt.Edits)
		if len(vDiags) > 0 {
			diags = vDiags
			log.Warn("remediation attempt rejected", "attempt", attempt, "diagnostics", diags)
			continue
		}
		title := strings.TrimSpace(pt.PRTitle)
		if title == "" {
			title = "fix: tailfix remediation for " + inc.ID
		}
		return domain.ChangeSet{IncidentID: inc.ID, Files: changed, PRTitle: title, PRBody: pt.PRBody}, patched, nil
	}

	summary := strings.Join(diags, "; ")
	p.status.Skipped(inc.ID, "remediation failed: "+summary)
	log.Warn("remediation failed", "attempts", p.attempts, "diagnostics", summary)
	return domain.ChangeSet{}, exhausted, nil
}

func (p *Pipeline) triage(ctx context.Context, inc domain.Incident) (domain.TriageResult, error) {
	req := triageRequest(inc)
	resp, err := p.llm.Complete(ctx, ports.LLMRequest{
		System:     req.System,
		User:       req.User,
		Schema:     triageSchema,
		SchemaName: "TriageResult",
		MaxTokens:  triageMaxTokens,
	})
	if err != nil {
		return domain.TriageResult{}, err
	}
	var tr domain.TriageResult
	if err := resp.Decode(&tr); err != nil {
		return domain.TriageResult{}, fmt.Errorf("parse triage response: %w", err)
	}
	return tr, nil
}

func (p *Pipeline) analyse(ctx context.Context, inc domain.Incident, triage domain.TriageResult) (domain.Analysis, error) {
	req := analysisRequest(inc, triage)
	resp, err := p.llm.Complete(ctx, ports.LLMRequest{
		System:     req.System,
		User:       req.User,
		Schema:     analysisSchema,
		SchemaName: "Analysis",
		MaxTokens:  analysisMaxTokens,
	})
	if err != nil {
		return domain.Analysis{}, err
	}
	var an domain.Analysis
	if err := resp.Decode(&an); err != nil {
		return domain.Analysis{}, fmt.Errorf("parse analysis response: %w", err)
	}
	return an, nil
}
