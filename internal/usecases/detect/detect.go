// Package detect turns a stream of error events into incidents, one per
// distinct error signature and target repository.
package detect

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/signature"
)

const (
	defaultMaxEvents = 20
	maxPatternRunes  = 120
	// maxWindowEvents bounds memory for a signature that floods the window.
	maxWindowEvents = 1000
)

// Config says how long errors are counted and collected.
type Config struct {
	Window     time.Duration // per-signature sliding window
	CollectFor time.Duration // delay between reaching the threshold and firing
	MaxEvents  int           // events kept on an incident (default 20)
}

// Key identifies one error in one repository.
type Key struct {
	Repo      string
	Signature string
}

type state struct {
	sig             signature.Signature
	service         string
	events          []domain.LogEvent // within Window of the newest event
	occurrences     int               // since the previous incident was built
	lastEvent       time.Time
	readyAt         time.Time // zero = threshold not reached
	held            bool      // a pipeline is running for this key
	suppressedUntil time.Time
}

// Detector groups error events by Key. It is safe for concurrent use.
type Detector struct {
	cfg  Config
	mu   sync.Mutex
	keys map[Key]*state
}

// New returns an empty detector.
func New(cfg Config) *Detector {
	if cfg.MaxEvents <= 0 {
		cfg.MaxEvents = defaultMaxEvents
	}
	return &Detector{cfg: cfg, keys: map[Key]*state{}}
}

// Add records an error event that arrived at now. Once minOccurrences events of
// k fall within the window, k fires CollectFor later unless it is held or
// suppressed. The delay starts at arrival: logs can be shipped late, and the
// rest of the burst is then still on its way.
func (d *Detector) Add(k Key, minOccurrences int, sig signature.Signature, e domain.LogEvent, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.keys[k]
	if st == nil {
		st = &state{}
		d.keys[k] = st
	}
	st.sig, st.service = sig, e.Service
	st.occurrences++
	st.lastEvent = e.Timestamp
	st.events = append(st.events, e)
	cutoff := e.Timestamp.Add(-d.cfg.Window)
	kept := st.events[:0]
	for _, ev := range st.events {
		if !ev.Timestamp.Before(cutoff) {
			kept = append(kept, ev)
		}
	}
	if len(kept) > maxWindowEvents {
		kept = kept[len(kept)-maxWindowEvents:]
	}
	st.events = kept

	if st.held || !st.readyAt.IsZero() || e.Timestamp.Before(st.suppressedUntil) {
		return
	}
	if len(st.events) >= minOccurrences {
		st.readyAt = now.Add(d.cfg.CollectFor)
	}
}

// Due returns the incidents ready at now and holds their keys until Release.
// It also evicts keys idle for longer than the window.
func (d *Detector) Due(now time.Time) []domain.Incident {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []domain.Incident
	for k, st := range d.keys {
		switch {
		case st.held:
		case !st.readyAt.IsZero() && !now.Before(st.readyAt):
			out = append(out, d.build(k, st, now))
			st.held = true
			st.readyAt = time.Time{}
			st.occurrences = 0
			st.events = nil
		case st.readyAt.IsZero() && now.Sub(st.lastEvent) > d.cfg.Window && !now.Before(st.suppressedUntil):
			delete(d.keys, k)
		}
	}
	return out
}

// Release ends the hold on k; it may fire again from until onwards.
func (d *Detector) Release(k Key, until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if st := d.keys[k]; st != nil {
		st.held = false
		st.suppressedUntil = until
	}
}

// Len reports how many keys are tracked.
func (d *Detector) Len() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.keys)
}

func (d *Detector) build(k Key, st *state, now time.Time) domain.Incident {
	events := st.events
	if len(events) > d.cfg.MaxEvents {
		events = events[len(events)-d.cfg.MaxEvents:]
	}
	events = append([]domain.LogEvent(nil), events...)
	errType := st.sig.ErrorType
	if errType == "" {
		errType = "error"
	}
	location := ""
	if st.sig.File != "" {
		location = st.sig.File + ":" + st.sig.Function
	}
	inc := domain.Incident{
		ID:             signature.IncidentID(st.sig, now),
		Service:        st.service,
		Events:         events,
		Summary:        fmt.Sprintf("%d occurrences of %s in %s", st.occurrences, errType, st.service),
		Repo:           k.Repo,
		Signature:      st.sig.Key,
		SignatureShort: st.sig.Short,
		Slug:           st.sig.Slug,
		ErrorType:      st.sig.ErrorType,
		Location:       location,
		Occurrences:    st.occurrences,
		Frames:         append([]string(nil), st.sig.Frames...),
	}
	if len(events) > 0 {
		inc.StartedAt = events[0].Timestamp
		inc.Pattern = firstLine(events[len(events)-1].Message)
	}
	if inc.Pattern == "" {
		inc.Pattern = "unknown error pattern"
	}
	return inc
}

func firstLine(msg string) string {
	msg = strings.TrimSpace(msg)
	if i := strings.IndexByte(msg, '\n'); i > 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if r := []rune(msg); len(r) > maxPatternRunes {
		msg = string(r[:maxPatternRunes])
	}
	return msg
}
