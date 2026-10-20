package sanitizer

import "regexp"

type rule struct {
	re   *regexp.Regexp
	repl string
}

var rules = []rule{
	// "key": "value"  — JSON (must come before key: value to avoid partial match)
	{
		re:   regexp.MustCompile(`(?i)("(?:password|passwd|pwd|token|api[_\-]?key|apikey|secret|credential|private[_\-]?key|client[_\-]?secret)")(\s*:\s*)"([^"]*)"`),
		repl: `${1}${2}"[REDACTED]"`,
	},
	// key=value  — env var / query param / log line
	{
		re:   regexp.MustCompile(`(?i)\b(password|passwd|pwd|token|api[_\-]?key|apikey|secret|credential|private[_\-]?key|client[_\-]?secret)\b(\s*=\s*)(\S+)`),
		repl: "${1}${2}[REDACTED]",
	},
	// key: value  — YAML / structured log
	{
		re:   regexp.MustCompile(`(?i)\b(password|passwd|pwd|token|api[_\-]?key|apikey|secret|credential|private[_\-]?key|client[_\-]?secret)\b(\s*:\s*)(\S+)`),
		repl: "${1}${2}[REDACTED]",
	},
	// Authorization: Bearer/Basic TOKEN
	{
		re:   regexp.MustCompile(`(?i)(Authorization\s*:\s*(?:Bearer|Basic)\s+)([A-Za-z0-9+/._~\-]+=*)`),
		repl: "${1}[REDACTED]",
	},
}

// Redact replaces sensitive values in msg with [REDACTED].
// It matches common patterns: key=value, "key": "value", key: value,
// and Authorization: Bearer/Basic headers. Case-insensitive.
func Redact(msg string) string {
	for _, r := range rules {
		msg = r.re.ReplaceAllString(msg, r.repl)
	}
	return msg
}
