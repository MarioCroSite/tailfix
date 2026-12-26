package terminal_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/status/terminal"
	"github.com/MarioCroSite/tailfix/internal/domain"

	"github.com/stretchr/testify/assert"
)

func TestReporterDetected(t *testing.T) {
	var buf bytes.Buffer
	sp := terminal.New(&buf)
	inc := domain.Incident{
		ID:      "inc-1",
		Service: "user-service",
		Events: []domain.LogEvent{
			{Timestamp: time.Now(), Level: "error", Message: "NullPointerException"},
		},
		Occurrences:    75,
		SignatureShort: "3f9a1c",
	}
	sp.Detected(inc)
	out := buf.String()
	assert.Contains(t, out, "user-service", "should mention service")
	assert.Contains(t, out, "75 occurrences", "should mention occurrences")
	assert.Contains(t, out, "3f9a1c", "should mention the signature")
}

func TestReporterPlanned(t *testing.T) {
	var buf bytes.Buffer
	sp := terminal.New(&buf)
	sp.Planned("add null check in getUserById()")
	assert.Contains(t, buf.String(), "add null check")
}

func TestReporterDone(t *testing.T) {
	var buf bytes.Buffer
	sp := terminal.New(&buf)
	sp.Done("https://github.com/org/repo/pull/42")
	assert.Contains(t, buf.String(), "https://github.com/org/repo/pull/42")
}

func TestReporterFixing(t *testing.T) {
	var buf bytes.Buffer
	sp := terminal.New(&buf)
	sp.Fixing()
	assert.Contains(t, buf.String(), "fix")
}

func TestReporterSkipped(t *testing.T) {
	var buf bytes.Buffer
	sp := terminal.New(&buf)
	sp.Skipped("inc-1", "not actionable")
	out := buf.String()
	assert.Contains(t, out, "inc-1")
	assert.Contains(t, out, "not actionable")
}

func TestReporterNilWriter(t *testing.T) {
	sp := terminal.New(nil)
	assert.NotPanics(t, func() {
		sp.Fixing()
		sp.Done("https://example.com/pr/1")
	})
}
