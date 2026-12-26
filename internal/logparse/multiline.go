package logparse

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// Line is one log line (or an already-joined entry) belonging to a stream.
type Line struct {
	Stream    string // assembler key, computed by the caller
	Timestamp time.Time
	Text      string
	Labels    map[string]string // carried from the first line of a joined entry
}

var (
	continuationRes = []*regexp.Regexp{
		regexp.MustCompile(`^Caused by: `),
		regexp.MustCompile(`^Suppressed: `),
		regexp.MustCompile(`^\.\.\. \d+ (?:more|common frames omitted)`),
	}
	// exceptionStartRes begin a trace; they continue a pending entry only when
	// that entry is already an error or a trace, never an unrelated INFO line.
	exceptionStartRes = []*regexp.Regexp{
		regexp.MustCompile(`^([\w$]+\.)*[\w$]*(?:Exception|Error|Throwable|Exit|Interrupt|Warning)\b(?:: .*)?$`),
		regexp.MustCompile(`^Traceback \(most recent call last\):`),
		regexp.MustCompile(`^goroutine \d+ \[`),
	}
	goPanicRes = []*regexp.Regexp{
		regexp.MustCompile(`^goroutine \d+ \[`),
		regexp.MustCompile(`^\[signal `),
		regexp.MustCompile(`^created by `),
		regexp.MustCompile(`^[\w./\-*()\[\]]+\(.*\)$`),
	}
)

type pending struct {
	first   Line
	lines   []string
	lastTs  time.Time
	touched bool // extended since the previous EndCycle
	goPanic bool // entry is a Go panic dump, whose frames are not indented
}

// Assembler joins stack-trace continuation lines onto the log line they belong
// to, per stream, so traces shipped one line per entry become one entry again.
// It is not safe for concurrent use.
type Assembler struct {
	maxLines int
	maxGap   time.Duration
	pending  map[string]*pending
}

// NewAssembler returns an assembler that caps joined entries at maxLines and
// only joins a continuation arriving within maxGap of the previous line.
func NewAssembler(maxLines int, maxGap time.Duration) *Assembler {
	return &Assembler{maxLines: maxLines, maxGap: maxGap, pending: map[string]*pending{}}
}

// Push adds a line and returns the entries it completed (zero or one).
func (a *Assembler) Push(l Line) []Line {
	p := a.pending[l.Stream]
	if p != nil && a.isContinuation(p, l) {
		if len(p.lines) < a.maxLines {
			p.lines = append(p.lines, l.Text)
			p.lastTs = l.Timestamp
			p.touched = true
			p.goPanic = p.goPanic || strings.HasPrefix(l.Text, "goroutine ")
			return nil
		}
	}
	var done []Line
	if p != nil {
		done = append(done, p.entry())
	}
	a.pending[l.Stream] = &pending{
		first: l, lines: []string{l.Text}, lastTs: l.Timestamp, touched: true,
		goPanic: strings.HasPrefix(l.Text, "panic:") || strings.HasPrefix(l.Text, "goroutine ") || strings.Contains(l.Text, "\ngoroutine "),
	}
	return done
}

// EndCycle emits the entries that were not extended since the previous call.
// Callers invoke it once per read cycle, so an entry waits at most one cycle
// for further continuation lines.
func (a *Assembler) EndCycle() []Line {
	var done []Line
	for _, stream := range a.streams() {
		p := a.pending[stream]
		if p.touched {
			p.touched = false
			continue
		}
		done = append(done, p.entry())
		delete(a.pending, stream)
	}
	return done
}

// FlushAll emits every pending entry.
func (a *Assembler) FlushAll() []Line {
	var done []Line
	for _, stream := range a.streams() {
		done = append(done, a.pending[stream].entry())
		delete(a.pending, stream)
	}
	return done
}

func (a *Assembler) streams() []string {
	keys := make([]string, 0, len(a.pending))
	for k := range a.pending {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (a *Assembler) isContinuation(p *pending, l Line) bool {
	if l.Timestamp.Sub(p.lastTs) > a.maxGap {
		return false
	}
	text := l.Text
	if text == "" || text[0] == ' ' || text[0] == '\t' {
		return true
	}
	for _, re := range continuationRes {
		if re.MatchString(text) {
			return true
		}
	}
	if len(p.lines) > 1 || IsError(DetectLevel(p.first.Labels, p.first.Text)) {
		for _, re := range exceptionStartRes {
			if re.MatchString(text) {
				return true
			}
		}
	}
	if p.goPanic {
		for _, re := range goPanicRes {
			if re.MatchString(text) {
				return true
			}
		}
	}
	return false
}

func (p *pending) entry() Line {
	out := p.first
	out.Text = strings.Join(p.lines, "\n")
	return out
}

// OldestPending returns the earliest first-line timestamp among pending
// entries, so callers never persist a read position past unemitted data.
func (a *Assembler) OldestPending() (time.Time, bool) {
	var oldest time.Time
	found := false
	for _, p := range a.pending {
		if !found || p.first.Timestamp.Before(oldest) {
			oldest, found = p.first.Timestamp, true
		}
	}
	return oldest, found
}
