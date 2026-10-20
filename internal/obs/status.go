package obs

import (
	"fmt"
	"io"
	"os"

	"tailfix/internal/domain"
)

type StatusPrinter struct {
	w io.Writer
}

func NewStatusPrinter() *StatusPrinter {
	return &StatusPrinter{w: os.Stdout}
}

// NewStatusPrinterTo creates a StatusPrinter writing to w — used in tests.
func NewStatusPrinterTo(w io.Writer) *StatusPrinter {
	if w == nil {
		w = io.Discard
	}
	return &StatusPrinter{w: w}
}

func (s *StatusPrinter) Detected(inc domain.Incident) {
	fmt.Fprintf(s.w, "🔴 Error detected: %s in %s (%.0f%% error rate, %d events)\n",
		inc.Pattern, inc.Service, inc.ErrorRate*100, len(inc.Events))
}

func (s *StatusPrinter) Planned(plan string) {
	fmt.Fprintf(s.w, "📋 Plan: %s\n", plan)
}

func (s *StatusPrinter) Fixing() {
	fmt.Fprintln(s.w, "🔧 Working on fix...")
}

func (s *StatusPrinter) Done(prURL string) {
	fmt.Fprintf(s.w, "✅ Done! Draft PR: %s\n", prURL)
}

func (s *StatusPrinter) Skipped(incID, reason string) {
	fmt.Fprintf(s.w, "⏭️  Skipped %s: %s\n", incID, reason)
}
