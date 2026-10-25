package detect_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/domain"
	"tailfix/internal/usecases/detect"
)

func makeEvent(t time.Time, level, service string) domain.LogEvent {
	return domain.LogEvent{Timestamp: t, Level: level, Service: service, Message: "test"}
}

func TestNoFireBelowMinEvents(t *testing.T) {
	d := detect.New(detect.Config{
		Window:                 60 * time.Second,
		MinEvents:              5,
		ErrorRateThreshold:     0.5,
		CriticalBurstThreshold: 3,
	})
	now := time.Now()
	for i := 0; i < 4; i++ {
		_, fired := d.Add(makeEvent(now, "error", "svc"))
		assert.False(t, fired, "should not fire below min events")
	}
}

func TestFiresOnHighErrorRate(t *testing.T) {
	d := detect.New(detect.Config{
		Window:                 60 * time.Second,
		MinEvents:              5,
		ErrorRateThreshold:     0.5,
		CriticalBurstThreshold: 10,
	})
	now := time.Now()
	for i := 0; i < 5; i++ {
		_, fired := d.Add(makeEvent(now, "info", "svc"))
		assert.False(t, fired)
	}
	var inc domain.Incident
	var fired bool
	for i := 0; i < 5; i++ {
		inc, fired = d.Add(makeEvent(now, "error", "svc"))
	}
	require.True(t, fired)
	assert.Equal(t, "svc", inc.Service)
	assert.Greater(t, inc.ErrorRate, 0.5-1e-9)
}

func TestFiresOnCriticalBurst(t *testing.T) {
	d := detect.New(detect.Config{
		Window:                 60 * time.Second,
		MinEvents:              5,
		ErrorRateThreshold:     0.99,
		CriticalBurstThreshold: 3,
	})
	now := time.Now()
	for i := 0; i < 5; i++ {
		d.Add(makeEvent(now, "info", "svc"))
	}
	var inc domain.Incident
	var fired bool
	for i := 0; i < 3; i++ {
		inc, fired = d.Add(makeEvent(now, "critical", "svc"))
	}
	require.True(t, fired)
	assert.NotEmpty(t, inc.ID)
}

func TestWindowPrunesOldEvents(t *testing.T) {
	d := detect.New(detect.Config{
		Window:                 10 * time.Second,
		MinEvents:              5,
		ErrorRateThreshold:     0.5,
		CriticalBurstThreshold: 10,
	})
	old := time.Now().Add(-20 * time.Second)
	now := time.Now()

	for i := 0; i < 10; i++ {
		d.Add(makeEvent(old, "error", "svc"))
	}
	_, fired := d.Add(makeEvent(now, "info", "svc"))
	assert.False(t, fired, "old events should be pruned")
}

func TestResetsAfterFiring(t *testing.T) {
	cfg := detect.Config{
		Window:                 60 * time.Second,
		MinEvents:              5,
		ErrorRateThreshold:     0.5,
		CriticalBurstThreshold: 10,
	}
	d := detect.New(cfg)
	now := time.Now()

	for i := 0; i < 5; i++ {
		d.Add(makeEvent(now, "error", "svc"))
	}
	_, fired := d.Add(makeEvent(now, "error", "svc"))
	assert.False(t, fired, "detector should reset after firing")
}

func TestIncidentHasPatternAndSummary(t *testing.T) {
	d := detect.New(detect.Config{MinEvents: 2, Window: time.Minute, ErrorRateThreshold: 0.5})
	now := time.Now()
	d.Add(domain.LogEvent{Timestamp: now, Level: "error", Service: "svc", Message: "NullPointerException: cannot be null"})
	inc, fired := d.Add(domain.LogEvent{Timestamp: now.Add(time.Second), Level: "error", Service: "svc", Message: "NullPointerException: cannot be null"})
	require.True(t, fired)
	assert.NotEmpty(t, inc.Pattern)
	assert.NotEmpty(t, inc.Summary)
}

func TestExtractPatternFromMultilineMessage(t *testing.T) {
	d := detect.New(detect.Config{MinEvents: 2, Window: time.Minute, ErrorRateThreshold: 0.5})
	now := time.Now()
	d.Add(domain.LogEvent{
		Timestamp: now,
		Level:     "error",
		Service:   "svc",
		Message: `NullPointerException: cannot be null
  at com.example.Service.process(Service.java:42)
  at com.example.Main.main(Main.java:10)`,
	})
	inc, fired := d.Add(domain.LogEvent{
		Timestamp: now.Add(time.Second),
		Level:     "error",
		Service:   "svc",
		Message: `NullPointerException: cannot be null
  at com.example.Service.process(Service.java:42)`,
	})
	require.True(t, fired)
	assert.Equal(t, "NullPointerException: cannot be null", inc.Pattern)
}

func TestExtractPatternTruncatesLongLines(t *testing.T) {
	d := detect.New(detect.Config{MinEvents: 2, Window: time.Minute, ErrorRateThreshold: 0.5})
	now := time.Now()
	longMsg := "Error: " + string(make([]byte, 200))
	d.Add(domain.LogEvent{Timestamp: now, Level: "error", Service: "svc", Message: longMsg})
	inc, fired := d.Add(domain.LogEvent{Timestamp: now.Add(time.Second), Level: "error", Service: "svc", Message: longMsg})
	require.True(t, fired)
	assert.Equal(t, 120, len(inc.Pattern))
}

func TestExtractPatternHandlesEmptyMessages(t *testing.T) {
	d := detect.New(detect.Config{MinEvents: 2, Window: time.Minute, ErrorRateThreshold: 0.5})
	now := time.Now()
	d.Add(domain.LogEvent{Timestamp: now, Level: "error", Service: "svc", Message: ""})
	inc, fired := d.Add(domain.LogEvent{Timestamp: now.Add(time.Second), Level: "error", Service: "svc", Message: "actual error"})
	require.True(t, fired)
	assert.Equal(t, "actual error", inc.Pattern)
}

func TestExtractPatternAllEmptyMessages(t *testing.T) {
	d := detect.New(detect.Config{MinEvents: 2, Window: time.Minute, ErrorRateThreshold: 0.5})
	now := time.Now()
	d.Add(domain.LogEvent{Timestamp: now, Level: "error", Service: "svc", Message: "   "})
	inc, fired := d.Add(domain.LogEvent{Timestamp: now.Add(time.Second), Level: "error", Service: "svc", Message: "  \n  "})
	require.True(t, fired)
	assert.Equal(t, "unknown error pattern", inc.Pattern)
}

func fireTwo(t *testing.T, first, second domain.LogEvent) domain.Incident {
	t.Helper()
	d := detect.New(detect.Config{MinEvents: 2, Window: time.Minute, ErrorRateThreshold: 0.5})
	now := time.Now()
	first.Timestamp, second.Timestamp = now, now.Add(time.Second)
	d.Add(first)
	inc, fired := d.Add(second)
	require.True(t, fired)
	return inc
}

func TestPatternCapsMultilineFirstLine(t *testing.T) {
	msg := strings.Repeat("x", 300) + "\n\tat com.example.A.f(A.java:1)"
	inc := fireTwo(t,
		domain.LogEvent{Level: "error", Service: "svc", Message: msg},
		domain.LogEvent{Level: "error", Service: "svc", Message: msg})
	assert.Equal(t, 120, len(inc.Pattern))
}

func TestPatternPrefersErrorLevel(t *testing.T) {
	inc := fireTwo(t,
		domain.LogEvent{Level: "error", Service: "svc", Message: "NullPointerException at A"},
		domain.LogEvent{Level: "info", Service: "svc", Message: "request ok"})
	assert.Equal(t, "NullPointerException at A", inc.Pattern)
}

func TestPatternRuneSafe(t *testing.T) {
	msg := strings.Repeat("č", 130)
	inc := fireTwo(t,
		domain.LogEvent{Level: "error", Service: "svc", Message: msg},
		domain.LogEvent{Level: "error", Service: "svc", Message: msg})
	assert.True(t, utf8.ValidString(inc.Pattern))
	assert.Equal(t, 120, utf8.RuneCountInString(inc.Pattern))
}
