package pipeline

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/domain"

	"github.com/stretchr/testify/assert"
)

func TestAnalysisRequestIncludesSourceWhenPresent(t *testing.T) {
	inc := domain.Incident{
		Service:     "svc",
		Occurrences: 5,
		Events:      []domain.LogEvent{{Level: "error", Message: "NPE"}},
		SourceFiles: []domain.SourceFile{
			{Path: "src/main/java/com/example/UserService.java", Content: "public class UserService {}"},
		},
	}
	triage := domain.TriageResult{Severity: "high", Summary: "NPE in UserService"}
	req := analysisRequest(inc, triage)
	assert.Contains(t, req.User, "src/main/java/com/example/UserService.java")
	assert.Contains(t, req.User, "public class UserService {}")
}

func TestRemediationRequestIncludesSourceWhenPresent(t *testing.T) {
	inc := domain.Incident{
		Service:     "svc",
		Occurrences: 5,
		Events:      []domain.LogEvent{{Level: "error", Message: "NPE"}},
		SourceFiles: []domain.SourceFile{
			{Path: "src/main/java/com/example/UserService.java", Content: "public class UserService {}"},
		},
	}
	analysis := domain.Analysis{RootCause: "null ptr", Plan: "add null check", AffectedFiles: []string{"UserService.java"}}
	req := remediationRequest(inc, analysis, inc.SourceFiles, nil)
	assert.Contains(t, req.User, "src/main/java/com/example/UserService.java")
	assert.Contains(t, req.User, "public class UserService {}")
	assert.NotContains(t, req.User, "previous patch was rejected")
}

func TestRemediationRequestStatesRules(t *testing.T) {
	req := remediationRequest(domain.Incident{Service: "svc"}, domain.Analysis{}, nil, nil)
	prompt := req.System + "\n" + req.User
	assert.Contains(t, prompt, "old_text")
	assert.Contains(t, prompt, "exactly")
	assert.Contains(t, prompt, "dependencies")
	assert.Contains(t, prompt, "empty edits list")
}

func TestRemediationRequestIncludesDiagnostics(t *testing.T) {
	req := remediationRequest(domain.Incident{Service: "svc"}, domain.Analysis{}, nil,
		[]string{"src/A.java: old_text not found", "patch changes nothing"})
	assert.Contains(t, req.User, "Your previous patch was rejected:\n- src/A.java: old_text not found\n- patch changes nothing")
}

func TestAnalysisRequestNoSourceWhenEmpty(t *testing.T) {
	inc := domain.Incident{Service: "svc", Events: []domain.LogEvent{{Level: "error", Message: "err"}}}
	triage := domain.TriageResult{Severity: "low", Summary: "minor"}
	req := analysisRequest(inc, triage)
	assert.NotContains(t, req.User, "Source files")
}

func TestTriageRequestIncludesOccurrences(t *testing.T) {
	req := triageRequest(domain.Incident{Service: "svc", Pattern: "NPE", Occurrences: 5, ErrorType: "NullPointerException"})
	assert.Contains(t, req.User, "Occurrences: 5")
	assert.Contains(t, req.User, "Error type: NullPointerException")
	assert.NotContains(t, req.User, "Error rate")
}
