// Package loki reads log entries from Grafana Loki's query_range API without
// losing any: it pages through every range, re-reads a lookback window for
// late entries, persists its cursor, and reassembles multiline stack traces.
package loki

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/logparse"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/resilience"
)

var _ ports.LogSource = (*Source)(nil)

const (
	defaultPageLimit = 1000
	lookbackEvery    = time.Minute
	maxJoinedLines   = 500
	maxJoinGap       = 2 * time.Second
	// maxAcquireBackoff caps the wait between source-lock attempts.
	maxAcquireBackoff = time.Minute
)

// aliveTimeout bounds the source-lock liveness check, so a hung database
// connection cannot stall polling.
var aliveTimeout = 5 * time.Second

// levelLabels never split a stream for multiline joining: a trace header and
// its continuation lines often differ only in these.
var levelLabels = map[string]bool{"level": true, "severity": true, "detected_level": true, "lvl": true}

var serviceLabels = []string{"service", "service_name", "app", "job", "container"}

// Auth holds resolved Loki credentials.
type Auth struct {
	Kind     string // "none" | "basic" | "bearer"
	Username string
	Secret   string // password (basic) or token (bearer)
	Tenant   string // X-Scope-OrgID, optional
}

// Config holds the connection and paging settings of one Loki source.
type Config struct {
	URL, Query   string
	PollInterval time.Duration
	Delay        time.Duration // query up to now-Delay
	Lookback     time.Duration // re-read window for late entries, once per minute
	MaxCatchup   time.Duration // 0 = unlimited
	PageLimit    int
	Auth         Auth
	State        ports.StateStore // required
	Logger       *slog.Logger     // nil = slog.Default()
	Now          func() time.Time // nil = time.Now
	HTTPClient   *http.Client     // nil = 10 s timeout client
}

// Source polls one LogQL query.
type Source struct {
	cfg    Config
	key    string
	client *http.Client
	log    *slog.Logger
	now    func() time.Time
}

// New returns a source; nothing is read until Events is called.
func New(cfg Config) *Source {
	if cfg.PageLimit <= 0 {
		cfg.PageLimit = defaultPageLimit
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second
	}
	s := &Source{cfg: cfg, key: SourceKey(cfg.URL, cfg.Query, cfg.Auth.Tenant), client: cfg.HTTPClient, log: cfg.Logger, now: cfg.Now}
	if s.client == nil {
		s.client = &http.Client{Timeout: 10 * time.Second}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.log = s.log.With("source", s.key, "query", cfg.Query)
	return s
}

// SourceKey identifies a Loki source for cursor storage and locking.
func SourceKey(url, query, tenant string) string {
	sum := sha256.Sum256([]byte(url + "\x00" + query + "\x00" + tenant))
	return hex.EncodeToString(sum[:])[:16]
}

// Events starts polling and returns the stream of log events. It is closed when
// ctx ends.
func (s *Source) Events(ctx context.Context) (<-chan domain.LogEvent, error) {
	if s.cfg.State == nil {
		return nil, errors.New("loki: state store is required")
	}
	ch := make(chan domain.LogEvent, 100)
	go s.run(ctx, ch)
	return ch, nil
}

// reader is the per-run state of one source.
type reader struct {
	*Source
	ch           chan<- domain.LogEvent
	lock         ports.SourceLock
	cursor       time.Time
	startedFrom  time.Time // lookback never re-reads before this, to avoid re-emitting pre-restart entries
	lastLookback time.Time
	seen         map[uint64]int64 // entry key → timestamp ns
	asm          *logparse.Assembler
}

func (s *Source) run(ctx context.Context, ch chan<- domain.LogEvent) {
	defer close(ch)
	r := &reader{Source: s, ch: ch, seen: map[uint64]int64{}, asm: logparse.NewAssembler(maxJoinedLines, maxJoinGap)}
	if !r.acquire(ctx) {
		return
	}
	defer func() { r.lock.Release() }()

	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.emitBestEffort(r.asm.FlushAll())
			return
		case <-ticker.C:
			aliveCtx, cancel := context.WithTimeout(ctx, aliveTimeout)
			err := r.lock.Alive(aliveCtx)
			cancel()
			if err != nil {
				s.log.Warn("loki source lock lost, re-acquiring", "err", err)
				r.lock.Release()
				if !r.acquire(ctx) {
					return
				}
				continue
			}
			r.cycle(ctx)
		}
	}
}

// acquire blocks until this process owns the source, then loads its cursor.
// Acquisition errors (e.g. the database is restarting) are retried with
// backoff; it returns false only when ctx ends.
func (r *reader) acquire(ctx context.Context) bool {
	backoff := r.cfg.PollInterval
	for {
		lock, err := r.cfg.State.AcquireSourceLock(ctx, r.key)
		if err == nil {
			r.lock = lock
			break
		}
		if ctx.Err() != nil {
			return false
		}
		r.log.Error("acquire loki source lock, retrying", "err", err, "retry_in", backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return false
		}
		backoff = min(backoff*2, maxAcquireBackoff)
	}
	now := r.now()
	cursor, found, err := r.cfg.State.LoadCursor(ctx, r.key)
	if err != nil {
		r.log.Error("load loki cursor, starting from now", "err", err)
	}
	if !found || err != nil {
		cursor = now
	}
	r.cursor = cursor
	r.startedFrom = cursor
	r.lastLookback = now
	return true
}

// cycle reads [start, now-Delay) completely and advances the cursor only if
// every page was read.
func (r *reader) cycle(ctx context.Context) {
	now := r.now()
	end := now.Add(-r.cfg.Delay)
	if r.cfg.MaxCatchup > 0 && r.cursor.Before(now.Add(-r.cfg.MaxCatchup)) {
		skipTo := now.Add(-r.cfg.MaxCatchup)
		r.log.Warn("loki cursor too far behind, skipping ahead", "from", r.cursor, "to", skipTo)
		r.cursor = skipTo
		r.startedFrom = maxTime(r.startedFrom, skipTo)
	}
	start := r.cursor
	lookback := r.cfg.Lookback > 0 && now.Sub(r.lastLookback) >= lookbackEvery
	if lookback {
		start = minTime(start, maxTime(end.Add(-r.cfg.Lookback), r.startedFrom))
	}
	if end.After(start) {
		if err := r.readRange(ctx, start, end); err != nil {
			if ctx.Err() == nil {
				r.log.Warn("loki read failed, will retry from the same cursor", "err", err)
			}
			return
		}
	}
	if lookback {
		r.lastLookback = now
	}
	// Runs even when there was nothing new to read, so a pending entry waits
	// at most one cycle for continuation lines.
	r.emit(ctx, r.asm.EndCycle())
	// Never persist past an entry still waiting for continuation lines: after a
	// restart it is re-read; within this run the seen-set drops the re-read.
	next := end
	if oldest, ok := r.asm.OldestPending(); ok && oldest.Before(next) {
		next = oldest
	}
	if next.After(r.cursor) {
		r.cursor = next
		if err := r.cfg.State.SaveCursor(ctx, r.key, r.cursor); err != nil {
			r.log.Error("save loki cursor", "err", err)
		}
	}
	r.prune(end)
}

func (r *reader) readRange(ctx context.Context, start, end time.Time) error {
	pageStart := start.UnixNano()
	endNs := end.UnixNano()
	for {
		lines, count, maxTs, err := r.fetch(ctx, pageStart, endNs)
		if err != nil {
			return err
		}
		for _, l := range lines {
			r.emit(ctx, r.asm.Push(l))
		}
		if count < r.cfg.PageLimit {
			return nil
		}
		if maxTs <= pageStart {
			// A full page within one nanosecond: entries beyond the page limit at
			// that instant cannot be paged to; skip ahead rather than loop.
			r.log.Warn("more than page_limit entries share one timestamp; some are skipped", "ts", pageStart, "page_limit", r.cfg.PageLimit)
			pageStart++
			continue
		}
		pageStart = maxTs
	}
}

type lokiResponse struct {
	Data struct {
		Result []struct {
			Stream map[string]string   `json:"stream"`
			Values [][]json.RawMessage `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

type entryMeta struct {
	StructuredMetadata map[string]string `json:"structuredMetadata"`
	Parsed             map[string]string `json:"parsed"`
}

// fetch returns the page's not-yet-seen lines in timestamp order, the raw entry
// count, and the largest timestamp on the page.
func (r *reader) fetch(ctx context.Context, startNs, endNs int64) ([]logparse.Line, int, int64, error) {
	page, err := r.queryRange(ctx, startNs, endNs)
	if err != nil {
		return nil, 0, 0, err
	}
	var lines []logparse.Line
	count := 0
	var maxTs int64
	for _, stream := range page.Data.Result {
		key := streamKey(stream.Stream)
		for _, v := range stream.Values {
			if len(v) < 2 {
				continue
			}
			count++
			ts, text, ok := parseEntry(v)
			if !ok {
				continue
			}
			maxTs = max(maxTs, ts)
			id := entryID(key, ts, text)
			if _, dup := r.seen[id]; dup {
				continue
			}
			r.seen[id] = ts
			lines = append(lines, logparse.Line{Stream: key, Timestamp: time.Unix(0, ts), Text: text, Labels: entryLabels(stream.Stream, v)})
		}
	}
	// Loki groups results by stream; several Loki streams can share one
	// assembler key, so restore global time order before joining.
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].Timestamp.Before(lines[j].Timestamp) })
	return lines, count, maxTs, nil
}

func (r *reader) queryRange(ctx context.Context, startNs, endNs int64) (lokiResponse, error) {
	u, err := url.Parse(strings.TrimRight(r.cfg.URL, "/") + "/loki/api/v1/query_range")
	if err != nil {
		return lokiResponse{}, fmt.Errorf("parse loki url: %w", err)
	}
	q := u.Query()
	q.Set("query", r.cfg.Query)
	q.Set("start", strconv.FormatInt(startNs, 10))
	q.Set("end", strconv.FormatInt(endNs, 10))
	q.Set("direction", "forward")
	q.Set("limit", strconv.Itoa(r.cfg.PageLimit))
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return lokiResponse{}, fmt.Errorf("build request: %w", err)
	}
	r.setHeaders(req)
	resp, err := r.client.Do(req)
	if err != nil {
		return lokiResponse{}, fmt.Errorf("loki request: %w", resilience.MarkOutage(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return lokiResponse{}, resilience.NewHTTPError("loki query_range", resp)
	}
	var page lokiResponse
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return lokiResponse{}, fmt.Errorf("decode loki response: %w", err)
	}
	return page, nil
}

// parseEntry reads the timestamp and text of a [timestamp, line, metadata?] entry.
func parseEntry(v []json.RawMessage) (ts int64, text string, ok bool) {
	var tsStr string
	if json.Unmarshal(v[0], &tsStr) != nil || json.Unmarshal(v[1], &text) != nil {
		return 0, "", false
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	return ts, text, err == nil
}

// entryLabels merges the stream's labels with the entry's own metadata.
func entryLabels(stream map[string]string, v []json.RawMessage) map[string]string {
	labels := maps.Clone(stream)
	if labels == nil {
		labels = map[string]string{}
	}
	var meta entryMeta
	if len(v) > 2 && json.Unmarshal(v[2], &meta) == nil {
		maps.Copy(labels, meta.StructuredMetadata)
		maps.Copy(labels, meta.Parsed)
	}
	return labels
}

func (r *reader) setHeaders(req *http.Request) {
	req.Header.Set("X-Loki-Response-Encoding-Flags", "categorize-labels")
	switch r.cfg.Auth.Kind {
	case "basic":
		creds := base64.StdEncoding.EncodeToString([]byte(r.cfg.Auth.Username + ":" + r.cfg.Auth.Secret))
		req.Header.Set("Authorization", "Basic "+creds)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+r.cfg.Auth.Secret)
	}
	if r.cfg.Auth.Tenant != "" {
		req.Header.Set("X-Scope-OrgID", r.cfg.Auth.Tenant)
	}
}

// prune drops seen-set entries that can no longer be re-read.
func (r *reader) prune(end time.Time) {
	cutoff := end.Add(-r.cfg.Lookback - r.cfg.PollInterval).UnixNano()
	for id, ts := range r.seen {
		if ts < cutoff {
			delete(r.seen, id)
		}
	}
}

func (r *reader) emit(ctx context.Context, lines []logparse.Line) {
	for _, l := range lines {
		select {
		case r.ch <- toEvent(l):
		case <-ctx.Done():
			return
		}
	}
}

// emitBestEffort is used on shutdown, when the consumer may already be gone.
func (r *reader) emitBestEffort(lines []logparse.Line) {
	for _, l := range lines {
		select {
		case r.ch <- toEvent(l):
		default:
			return
		}
	}
}

func toEvent(l logparse.Line) domain.LogEvent {
	svc := "unknown"
	for _, k := range serviceLabels {
		if v := l.Labels[k]; v != "" {
			svc = v
			break
		}
	}
	msg := logparse.Message(l.Text)
	level := logparse.DetectLevel(l.Labels, l.Text)
	if !logparse.IsError(level) && logparse.HasStackTrace(msg) {
		level = logparse.LevelError // the trace was escaped inside a structured entry
	}
	return domain.LogEvent{
		Timestamp: l.Timestamp,
		Level:     level,
		Service:   svc,
		Message:   msg,
		Labels:    l.Labels,
	}
}

func streamKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if !levelLabels[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(',')
	}
	return b.String()
}

func entryID(stream string, ts int64, line string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(stream))
	h.Write([]byte{0})
	h.Write([]byte(strconv.FormatInt(ts, 10)))
	h.Write([]byte{0})
	h.Write([]byte(line))
	return h.Sum64()
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
