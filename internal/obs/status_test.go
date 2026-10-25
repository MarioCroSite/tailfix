package obs_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"tailfix/internal/domain"
	"tailfix/internal/obs"
)

func TestStatusPrinterDetected(t *testing.T) {
	var buf bytes.Buffer
	sp := obs.NewStatusPrinterTo(&buf)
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
	assert.True(t, strings.Contains(out, "user-service"), "should mention service")
	assert.True(t, strings.Contains(out, "75 occurrences"), "should mention occurrences")
	assert.True(t, strings.Contains(out, "3f9a1c"), "should mention the signature")
}

func TestStatusPrinterPlanned(t *testing.T) {
	var buf bytes.Buffer
	sp := obs.NewStatusPrinterTo(&buf)
	sp.Planned("add null check in getUserById()")
	assert.Contains(t, buf.String(), "add null check")
}

func TestStatusPrinterDone(t *testing.T) {
	var buf bytes.Buffer
	sp := obs.NewStatusPrinterTo(&buf)
	sp.Done("https://github.com/org/repo/pull/42")
	assert.Contains(t, buf.String(), "https://github.com/org/repo/pull/42")
}

func TestStatusPrinterFixing(t *testing.T) {
	var buf bytes.Buffer
	sp := obs.NewStatusPrinterTo(&buf)
	sp.Fixing()
	assert.Contains(t, buf.String(), "fix")
}

func TestStatusPrinterSkipped(t *testing.T) {
	var buf bytes.Buffer
	sp := obs.NewStatusPrinterTo(&buf)
	sp.Skipped("inc-1", "not actionable")
	out := buf.String()
	assert.Contains(t, out, "inc-1")
	assert.Contains(t, out, "not actionable")
}

func TestStatusPrinterNilWriter(t *testing.T) {
	sp := obs.NewStatusPrinterTo(nil)
	assert.NotPanics(t, func() {
		sp.Fixing()
		sp.Done("https://example.com/pr/1")
	})
}
