package pipeline

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"tailfix/internal/domain"
)

func TestAnalysisRequestIncludesSourceWhenPresent(t *testing.T) {
	inc := domain.Incident{
		Service:   "svc",
		ErrorRate: 0.8,
		Events:    []domain.LogEvent{{Level: "error", Message: "NPE"}},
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
		Service:   "svc",
		ErrorRate: 0.8,
		Events:    []domain.LogEvent{{Level: "error", Message: "NPE"}},
		SourceFiles: []domain.SourceFile{
			{Path: "src/main/java/com/example/UserService.java", Content: "public class UserService {}"},
		},
	}
	analysis := domain.Analysis{RootCause: "null ptr", Plan: "add null check", AffectedFiles: []string{"UserService.java"}}
	req := remediationRequest(inc, analysis)
	assert.Contains(t, req.User, "src/main/java/com/example/UserService.java")
	assert.Contains(t, req.User, "public class UserService {}")
}

func TestAnalysisRequestNoSourceWhenEmpty(t *testing.T) {
	inc := domain.Incident{Service: "svc", Events: []domain.LogEvent{{Level: "error", Message: "err"}}}
	triage := domain.TriageResult{Severity: "low", Summary: "minor"}
	req := analysisRequest(inc, triage)
	assert.NotContains(t, req.User, "Source files")
}
