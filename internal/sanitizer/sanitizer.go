// Package sanitizer removes credentials from text before it is stored, sent
// to an LLM or published on GitHub.
package sanitizer

import "regexp"

const redacted = "[REDACTED]"

// secretKey matches a key naming a secret, including prefixed and camelCase
// forms such as DB_PASSWORD, AWS_SECRET_ACCESS_KEY and accessToken.
const secretKey = `[\w.\-]*(?:password|passwd|pwd|passphrase|token|secret|credentials?|(?:api|private|access|secret)[_\-]?key)` //nolint:gosec // a pattern, not a credential

type rule struct {
	re   *regexp.Regexp
	repl string
}

// Order matters: whole tokens go first, then quoted forms, so the unquoted
// rules never see half of a value.
var rules = []rule{
	// Credentials recognisable on their own, wherever they appear.
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`), redacted},
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_\w{20,}|glpat-[\w\-]{20,}|sk-[\w\-]{16,}|[sr]k_(?:live|test)_\w{10,}|xox[abeoprs]-[\w\-]{10,}|(?:AKIA|ASIA)[A-Z0-9]{16})`), redacted},
	{regexp.MustCompile(`\beyJ[\w\-]{8,}\.[\w\-]{8,}\.[\w\-]*`), redacted},
	// scheme://user:password@host
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*://[^\s:/@]*:)[^\s/]+@`), "${1}" + redacted + "@"},
	// Authorization: Bearer/Basic TOKEN, also as a JSON field
	{regexp.MustCompile(`(?i)(Authorization\\?["']?\s*[:=]\s*\\?["']?(?:Bearer|Basic|Token)\s+)[A-Za-z0-9+/._~\-]+=*`), "${1}" + redacted},
	// "key": "value", \"key\": \"value\" (JSON inside a string), 'key': 'value'
	{regexp.MustCompile(`(?i)("` + secretKey + `"\s*:\s*")(?:[^"\\]|\\.)*"`), `${1}` + redacted + `"`},
	{regexp.MustCompile(`(?i)(\\"` + secretKey + `\\"\s*:\s*\\").*?\\"`), `${1}` + redacted + `\"`},
	{regexp.MustCompile(`(?i)('` + secretKey + `'\s*:\s*')(?:[^'\\]|\\.)*'`), `${1}` + redacted + `'`},
	// key=value
	{regexp.MustCompile(`(?i)\b(` + secretKey + `\s*=\s*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|(?:(?:Bearer|Basic)\s+)?\S+)`), "${1}" + redacted},
}

// colonRe matches key: value, which log messages also use for prose.
var colonRe = regexp.MustCompile(`(?i)((?:unexpected )?\b` + secretKey + `)(\s*:\s*)("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|(?:(?:Bearer|Basic)\s+)?\S+)`)

// notAKeyRe matches exception classes (jwt.InvalidToken: …) and parser
// messages (Unexpected token: …), where a plain word follows, not a secret.
// "invalid password: x" is deliberately not covered: x may be the password.
var (
	notAKeyRe   = regexp.MustCompile(`(?i)^(?:[\w.]*(?:invalid|expired|missing|bad|unknown|revoked|malformed)_?(?:token|credentials?)|unexpected token)$`)
	plainWordRe = regexp.MustCompile(`^[^\w]*[A-Za-z]+[^\w]*$`)
)

func redactColon(match string) string {
	m := colonRe.FindStringSubmatch(match)
	if notAKeyRe.MatchString(m[1]) && plainWordRe.MatchString(m[3]) {
		return match
	}
	return m[1] + m[2] + redacted
}

// Redact replaces sensitive values in msg with [REDACTED]: values of keys that
// name a secret (key=value, key: value, JSON and Python dict fields),
// Authorization headers, URL credentials, private keys, JWTs and well-known
// API token formats.
func Redact(msg string) string {
	for _, r := range rules {
		msg = r.re.ReplaceAllString(msg, r.repl)
	}
	return colonRe.ReplaceAllStringFunc(msg, redactColon)
}
