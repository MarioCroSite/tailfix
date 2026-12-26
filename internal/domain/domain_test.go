package domain_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogEventFields(t *testing.T) {
	e := domain.LogEvent{
		Timestamp: time.Now(),
		Level:     "error",
		Service:   "user-service",
		Message:   "NullPointerException",
		Labels:    map[string]string{"env": "prod"},
	}
	assert.Equal(t, "error", e.Level)
	assert.Equal(t, "user-service", e.Service)
	assert.Equal(t, "prod", e.Labels["env"])
}

func TestIncidentFields(t *testing.T) {
	now := time.Now()
	inc := domain.Incident{
		ID:          "inc-001",
		Service:     "user-service",
		StartedAt:   now,
		Events:      []domain.LogEvent{{Level: "error"}},
		Occurrences: 3,
	}
	assert.Equal(t, "inc-001", inc.ID)
	assert.Equal(t, 3, inc.Occurrences)
	assert.Len(t, inc.Events, 1)
}

func TestJSONTags(t *testing.T) {
	tr := domain.TriageResult{Actionable: true, Severity: "high", Summary: "test"}
	assert.True(t, tr.Actionable)

	an := domain.Analysis{RootCause: "rc", AffectedFiles: []string{"a.java"}, Plan: "fix it"}
	assert.Equal(t, "rc", an.RootCause)

	b, err := json.Marshal(domain.Patch{
		Edits:   []domain.FileEdit{{Path: "a.java", OldText: "old", NewText: "new"}},
		PRTitle: "fix: test",
		PRBody:  "body",
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"edits":[{"path":"a.java","old_text":"old","new_text":"new"}],"pr_title":"fix: test","pr_body":"body"}`, string(b))
}
