package detect

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"tailfix/internal/domain"
)

type Config struct {
	Window                 time.Duration
	MinEvents              int
	ErrorRateThreshold     float64
	CriticalBurstThreshold int
}

func DefaultConfig() Config {
	return Config{
		Window:                 60 * time.Second,
		MinEvents:              5,
		ErrorRateThreshold:     0.5,
		CriticalBurstThreshold: 3,
	}
}

type Detector struct {
	cfg    Config
	mu     sync.Mutex
	events []domain.LogEvent
	seq    int
}

func New(cfg Config) *Detector {
	return &Detector{cfg: cfg}
}

// Add appends a log event and returns (Incident, true) if a threshold is crossed.
// The window is reset after firing to avoid re-triggering on the same burst.
func (d *Detector) Add(e domain.LogEvent) (domain.Incident, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	cutoff := e.Timestamp.Add(-d.cfg.Window)

	d.events = append(d.events, e)

	kept := d.events[:0]
	for _, ev := range d.events {
		if !ev.Timestamp.Before(cutoff) {
			kept = append(kept, ev)
		}
	}
	d.events = kept

	if len(d.events) < d.cfg.MinEvents {
		return domain.Incident{}, false
	}

	errCount := 0
	critCount := 0
	for _, ev := range d.events {
		if ev.Level == "error" || ev.Level == "critical" {
			errCount++
		}
		if ev.Level == "critical" {
			critCount++
		}
	}

	errorRate := float64(errCount) / float64(len(d.events))
	if errorRate < d.cfg.ErrorRateThreshold && critCount < d.cfg.CriticalBurstThreshold {
		return domain.Incident{}, false
	}

	d.seq++
	inc := domain.Incident{
		ID:        fmt.Sprintf("inc-%d", d.seq),
		Service:   e.Service,
		StartedAt: d.events[0].Timestamp,
		Events:    append([]domain.LogEvent{}, d.events...),
		ErrorRate: errorRate,
		Pattern:   extractPattern(d.events),
		Summary:   fmt.Sprintf("%d events in %s (%.0f%% errors)", len(d.events), e.Service, errorRate*100),
	}

	d.events = d.events[:0]
	return inc, true
}

const maxPatternRunes = 120

// extractPattern returns the first line of the most recent error-level message
// (falling back to the most recent non-empty message), capped at 120 runes.
// This is the safe synthetic signal sent to the LLM instead of raw log bodies.
func extractPattern(events []domain.LogEvent) string {
	if p := latestFirstLine(events, isErrorLevel); p != "" {
		return p
	}
	if p := latestFirstLine(events, func(string) bool { return true }); p != "" {
		return p
	}
	return "unknown error pattern"
}

func isErrorLevel(level string) bool {
	return level == "error" || level == "critical"
}

func latestFirstLine(events []domain.LogEvent, levelOK func(string) bool) string {
	for i := len(events) - 1; i >= 0; i-- {
		if !levelOK(events[i].Level) {
			continue
		}
		msg := strings.TrimSpace(events[i].Message)
		if msg == "" {
			continue
		}
		if idx := strings.IndexByte(msg, '\n'); idx > 0 {
			msg = strings.TrimSpace(msg[:idx])
		}
		if runes := []rune(msg); len(runes) > maxPatternRunes {
			msg = string(runes[:maxPatternRunes])
		}
		return msg
	}
	return ""
}
