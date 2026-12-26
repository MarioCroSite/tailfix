// Package cilog turns raw CI job logs into short, redacted excerpts that are
// safe to show an LLM or a PR comment, and spots infrastructure failures.
package cilog

import (
	"regexp"
	"strings"

	"github.com/MarioCroSite/tailfix/internal/sanitizer"
	"github.com/MarioCroSite/tailfix/internal/stacktrace"
)

const (
	linesBefore = 50
	linesAfter  = 250
	maxLines    = linesBefore + linesAfter
	maxBytes    = 32 * 1024
)

var (
	ansiRe       = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	timestampRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z ?`)
	sourcePathRe = regexp.MustCompile(`[\w./-]+\.(?:java|kt|tsx|ts|jsx|js|py|go)\b`)
	jvmFrameRe   = regexp.MustCompile(`^\s*at\s+[\w$.<>]+\(`)
)

var failureMarkers = []string{
	"error:", "FAIL", "Error:", "Exception", "Traceback", "panic:", "BUILD FAILURE", "npm ERR!", "--- FAIL",
}

var infraSignals = []string{
	"The runner has received a shutdown signal",
	"lost communication with the server",
	"The operation was canceled",
	"No space left on device",
	"ETIMEDOUT",
	"ECONNRESET",
	"Could not resolve host",
	"Connection timed out",
	"rate limit exceeded",
	"503 Service Unavailable",
	"Process completed with exit code 137",
}

// Excerpt strips ANSI codes and timestamps, keeps the lines around the first
// failure marker (or the tail), redacts secrets and caps the size.
func Excerpt(raw string) string {
	all := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	for i, l := range all {
		all[i] = timestampRe.ReplaceAllString(ansiRe.ReplaceAllString(l, ""), "")
	}
	start, end := max(0, len(all)-maxLines), len(all)
	for i, l := range all {
		if hasMarker(l) {
			start = max(0, i-linesBefore)
			end = min(len(all), i+linesAfter)
			break
		}
	}
	text := sanitizer.Redact(strings.Join(all[start:end], "\n"))
	if len(text) > maxBytes {
		text = strings.ToValidUTF8(text[:maxBytes], "")
		if i := strings.LastIndexByte(text, '\n'); i > 0 {
			text = text[:i]
		}
	}
	return text
}

func hasMarker(line string) bool {
	for _, m := range failureMarkers {
		if strings.Contains(line, m) {
			return true
		}
	}
	return false
}

// IsInfrastructure reports signals of runner, network, registry, disk or
// memory trouble rather than a code failure.
func IsInfrastructure(excerpt string) bool {
	for _, s := range infraSignals {
		if strings.Contains(excerpt, s) {
			return true
		}
	}
	return false
}

// FilesMentioned lists source-file paths named in the excerpt (compiler
// errors, failing tests, stack frames) in order. A path that is a suffix of
// one already listed is dropped.
func FilesMentioned(excerpt string) []string {
	var out []string
	add := func(p string) {
		for _, seen := range out {
			if seen == p || strings.HasSuffix(seen, "/"+p) {
				return
			}
		}
		out = append(out, p)
	}
	for line := range strings.SplitSeq(excerpt, "\n") {
		if jvmFrameRe.MatchString(line) {
			for _, f := range stacktrace.Parse("x\n" + line).Frames {
				add(f.File)
			}
			continue
		}
		for _, p := range sourcePathRe.FindAllString(line, -1) {
			add(p)
		}
	}
	return out
}
