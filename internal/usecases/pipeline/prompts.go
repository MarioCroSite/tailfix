package pipeline

import (
	"fmt"
	"strings"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

func triageRequest(inc domain.Incident) ports.LLMRequest {
	return ports.LLMRequest{
		System: "You are an SRE triage agent. Classify whether this incident warrants automated remediation and estimate its severity.",
		User: fmt.Sprintf("Service: %s\nError type: %s\nError pattern: %s\nSummary: %s\nOccurrences: %d\nEvent count: %d",
			inc.Service,
			inc.ErrorType,
			inc.Pattern,
			inc.Summary,
			inc.Occurrences,
			len(inc.Events),
		),
	}
}

func analysisRequest(inc domain.Incident, triage domain.TriageResult) ports.LLMRequest {
	return ports.LLMRequest{
		System: "You are an SRE root-cause analysis agent. Identify the root cause, affected files, and a one-sentence fix plan.",
		User: fmt.Sprintf("Severity: %s\nSummary: %s\nService: %s\nError pattern: %s\n%s",
			triage.Severity,
			triage.Summary,
			inc.Service,
			inc.Pattern,
			sourceContext(inc.SourceFiles),
		),
	}
}

const remediationSystem = `You are an SRE remediation agent. Generate a minimal code patch that fixes the root cause.

Return search/replace edits:
- Each edit names a file from the source files below, an old_text and a new_text.
- old_text must be copied exactly from the file, including whitespace, and must match exactly one location.
- Edit only the files listed below; never create new files.
- Never add dependencies or change build, CI, dependency or configuration files.
- Never modify or delete existing test code. You may add a test for the fixed case only by inserting whole new lines into an existing test file.
- If the fix requires such a change, or cannot be made in the listed files, return an empty edits list.`

// remediationRequest builds the remediation prompt over the editable files.
// prevDiagnostics carries the reasons the previous attempt was rejected.
func remediationRequest(inc domain.Incident, analysis domain.Analysis, files []domain.SourceFile, prevDiagnostics []string) ports.LLMRequest {
	user := fmt.Sprintf("Root cause: %s\nPlan: %s\nAffected files: %s\nService: %s%s",
		analysis.RootCause,
		analysis.Plan,
		strings.Join(analysis.AffectedFiles, ", "),
		inc.Service,
		sourceContext(files),
	)
	if len(prevDiagnostics) > 0 {
		user += "\n\nYour previous patch was rejected:\n- " + strings.Join(prevDiagnostics, "\n- ")
	}
	return ports.LLMRequest{System: remediationSystem, User: user}
}

func sourceContext(files []domain.SourceFile) string {
	if len(files) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\nSource files:\n")
	for _, f := range files {
		fmt.Fprintf(&sb, "\n### %s\n```\n%s\n```\n", f.Path, f.Content)
	}
	return sb.String()
}
