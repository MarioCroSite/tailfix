package pipeline

import (
	"fmt"
	"strings"

	"tailfix/internal/domain"
	"tailfix/internal/ports"
)

func triageRequest(inc domain.Incident) ports.LLMRequest {
	return ports.LLMRequest{
		System: "You are an SRE triage agent. Classify whether this incident warrants automated remediation and estimate its severity.",
		User: fmt.Sprintf("Service: %s\nError pattern: %s\nSummary: %s\nError rate: %.0f%%\nEvent count: %d",
			inc.Service,
			inc.Pattern,
			inc.Summary,
			inc.ErrorRate*100,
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
			sourceContext(inc),
		),
	}
}

func remediationRequest(inc domain.Incident, analysis domain.Analysis) ports.LLMRequest {
	return ports.LLMRequest{
		System: "You are an SRE remediation agent. Generate a minimal code patch that fixes the root cause.",
		User: fmt.Sprintf("Root cause: %s\nPlan: %s\nAffected files: %s\nService: %s%s",
			analysis.RootCause,
			analysis.Plan,
			strings.Join(analysis.AffectedFiles, ", "),
			inc.Service,
			sourceContext(inc),
		),
	}
}

func sourceContext(inc domain.Incident) string {
	if len(inc.SourceFiles) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\nSource files:\n")
	for _, f := range inc.SourceFiles {
		fmt.Fprintf(&sb, "\n### %s\n```\n%s\n```\n", f.Path, f.Content)
	}
	return sb.String()
}
