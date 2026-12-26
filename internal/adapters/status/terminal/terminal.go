// Package terminal reports pipeline progress as short lines for a human.
package terminal

import (
	"fmt"
	"io"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

var _ ports.StatusReporter = (*Reporter)(nil)

// Reporter implements ports.StatusReporter.
type Reporter struct {
	w io.Writer
}

// New returns a Reporter writing to w; a nil w discards everything.
func New(w io.Writer) *Reporter {
	if w == nil {
		w = io.Discard
	}
	return &Reporter{w: w}
}

// Detected reports a new incident.
func (s *Reporter) Detected(inc domain.Incident) {
	s.printf("🔴 Error detected [%s]: %s in %s (%d occurrences)\n",
		inc.SignatureShort, inc.Pattern, inc.Service, inc.Occurrences)
}

// Planned reports the plan for a fix.
func (s *Reporter) Planned(plan string) {
	s.printf("📋 Plan: %s\n", plan)
}

// Fixing reports that a fix is being written.
func (s *Reporter) Fixing() {
	s.printf("🔧 Working on fix...\n")
}

// Done reports the draft pull request.
func (s *Reporter) Done(prURL string) {
	s.printf("✅ Done! Draft PR: %s\n", prURL)
}

// Skipped reports why no pull request was opened.
func (s *Reporter) Skipped(incID, reason string) {
	s.printf("⏭️  Skipped %s: %s\n", incID, reason)
}

// printf ignores write errors: losing a status line must not stop a run.
func (s *Reporter) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(s.w, format, args...)
}
