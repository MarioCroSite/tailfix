package ciwatch

import (
	"fmt"
	"strings"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

const classifySystem = `You are a CI triage agent. A draft pull request that fixes a production error has failing CI checks. Decide whether the failures are caused by the pull request's change.

Answer:
- caused_by_change: true when the change itself breaks the build or tests; false for flaky tests, unrelated failures or environment problems.
- cause: one sentence naming the failing test or compiler error and why it fails.
- test_expects_old_behaviour: when an existing test fails because it deliberately asserts the behaviour the pull request fixes (for example it expects an exception for null), name that test as Class.method; otherwise leave it empty.`

const fixSystem = `You are an SRE remediation agent. Your earlier pull request broke CI. Generate a minimal follow-up patch that makes the failing checks pass without undoing the original fix.

Return search/replace edits:
- Each edit names a file from the source files below, an old_text and a new_text.
- old_text must be copied exactly from the file, including whitespace, and must match exactly one location.
- Edit only the files listed below; never create new files.
- Never add dependencies or change build, CI, dependency or configuration files.
- Never modify or delete existing test code. You may add a test only by inserting whole new lines into an existing test file.
- Do not repeat an approach listed under previous attempts.
- pr_title: one short line describing the change.`

const suggestSystem = `You are an SRE assistant. tailfix could not get CI green on its draft pull request. In two or three sentences, tell the human reviewer what is left to do and where to look.`

func failuresText(failures []Failure) string {
	var sb strings.Builder
	for _, f := range failures {
		fmt.Fprintf(&sb, "\n### Check %q (%s)\n", f.Check.Name, f.Check.Conclusion)
		if f.Excerpt != "" {
			fmt.Fprintf(&sb, "```\n%s\n```\n", f.Excerpt)
		} else if f.Check.Summary != "" {
			fmt.Fprintf(&sb, "%s\n", f.Check.Summary)
		}
	}
	return sb.String()
}

func prFilesText(files []ports.PRFile) string {
	var sb strings.Builder
	for _, f := range files {
		fmt.Fprintf(&sb, "\n### %s\n```diff\n%s\n```\n", f.Path, f.Patch)
	}
	return sb.String()
}

func historyText(history []domain.CIAttempt) string {
	if len(history) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\nPrevious attempts (do not repeat these):\n")
	for _, h := range history {
		fmt.Fprintf(&sb, "- attempt %d: %s → %s\n", h.Attempt, h.Cause, h.Change)
	}
	return sb.String()
}

func sourcesText(files []domain.SourceFile) string {
	var sb strings.Builder
	sb.WriteString("\n\nSource files:\n")
	for _, f := range files {
		fmt.Fprintf(&sb, "\n### %s\n```\n%s\n```\n", f.Path, f.Content)
	}
	return sb.String()
}
