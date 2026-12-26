// Package signature identifies "the same error": a stable hash over the
// service, the error type and the first frame in the user's code, plus a
// short display code and a human-readable slug.
package signature

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/stacktrace"
)

const maxSlugLen = 40

// Signature is the identity of one distinct error.
type Signature struct {
	Key       string // 16 hex chars, stored in the PR/issue marker
	Short     string // first 6 hex chars, shown in branch names and titles
	Slug      string
	ErrorType string
	File      string   // repo path of the first in-repo frame, "" if none
	Function  string   // function of that frame
	Frames    []string // resolved in-repo files in trace order, deduped
}

var (
	quotedRe    = regexp.MustCompile(`'[^']*'|"[^"]*"`)
	timestampRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
	uuidRe      = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	emailRe     = regexp.MustCompile(`[\w.+-]+@[\w-]+(?:\.[\w-]+)+`)
	ipRe        = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	hexPrefixRe = regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`)
	hexIDRe     = regexp.MustCompile(`\b[0-9a-fA-F]{6,}\b`)
	// Also numbers with a unit or suffix: 15ms, 2.75s, 1h2m, 1.5GB, 12ab.
	numberRe   = regexp.MustCompile(`\b\d\w*(?:\.\d\w*)*(?:[µμ]s)?`)
	nonAlnumRe = regexp.MustCompile(`[^a-z0-9]+`)
	digitRe    = regexp.MustCompile(`\d`)
)

var levelWords = map[string]bool{
	"error": true, "err": true, "warn": true, "warning": true, "fatal": true, "critical": true,
	"info": true, "debug": true, "severe": true, "panic": true,
}

// Normalize replaces the variable parts of a log line (IDs, numbers,
// timestamps, addresses, quoted values) with "<*>".
func Normalize(line string) string {
	s := quotedRe.ReplaceAllString(line, "<*>")
	s = timestampRe.ReplaceAllString(s, "<*>")
	s = uuidRe.ReplaceAllString(s, "<*>")
	s = emailRe.ReplaceAllString(s, "<*>")
	s = ipRe.ReplaceAllString(s, "<*>")
	s = hexPrefixRe.ReplaceAllString(s, "<*>")
	s = hexIDRe.ReplaceAllStringFunc(s, func(m string) string {
		if digitRe.MatchString(m) {
			return "<*>"
		}
		return m
	})
	return numberRe.ReplaceAllString(s, "<*>")
}

// Compute derives the signature of an error message. ix resolves trace paths
// onto the repository; a nil ix uses the deterministic path heuristic.
func Compute(service, message string, ix *repomap.Index) Signature {
	tr := stacktrace.Parse(message)
	sig := Signature{ErrorType: tr.ErrorType}
	seen := map[string]bool{}
	for _, f := range tr.Frames {
		p, ok := ix.Resolve(f.File)
		if !ok {
			continue
		}
		if sig.File == "" {
			sig.File, sig.Function = p, f.Function
		}
		if !seen[p] {
			seen[p] = true
			sig.Frames = append(sig.Frames, p)
		}
	}

	firstLine, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	var input string
	if sig.File != "" {
		input = strings.Join([]string{service, sig.ErrorType, sig.File, sig.Function}, "\x00")
	} else {
		input = strings.Join([]string{service, sig.ErrorType, Normalize(firstLine)}, "\x00")
	}
	sum := sha256.Sum256([]byte(input))
	sig.Key = hex.EncodeToString(sum[:])[:16]
	sig.Short = sig.Key[:6]
	sig.Slug = slug(sig, firstLine)
	return sig
}

// IncidentID is "<short>-<yyyymmdd-hhmm>" in UTC.
func IncidentID(sig Signature, firedAt time.Time) string {
	return sig.Short + "-" + firedAt.UTC().Format("20060102-1504")
}

func slug(sig Signature, firstLine string) string {
	var tokens []string
	if t := typeToken(sig.ErrorType); t != "" {
		tokens = append(tokens, t)
	}
	if sig.File != "" {
		stem := strings.TrimSuffix(path.Base(sig.File), path.Ext(sig.File))
		fn := sig.Function
		if i := strings.LastIndex(fn, "."); i >= 0 {
			fn = fn[i+1:]
		}
		tokens = append(tokens, stem, fn)
	} else {
		for _, w := range strings.FieldsFunc(strings.ReplaceAll(Normalize(firstLine), "<*>", " "), func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
		}) {
			if len(tokens) == 0 && levelWords[strings.ToLower(w)] {
				continue
			}
			tokens = append(tokens, w)
			if len(tokens) == 4 {
				break
			}
		}
	}
	var parts []string
	for _, t := range tokens {
		t = strings.Trim(nonAlnumRe.ReplaceAllString(strings.ToLower(t), "-"), "-")
		if t == "" || (len(parts) > 0 && parts[len(parts)-1] == t) {
			continue
		}
		parts = append(parts, t)
	}
	s := strings.Join(parts, "-")
	if len(s) > maxSlugLen {
		s = s[:maxSlugLen]
		if i := strings.LastIndex(s, "-"); i > 0 {
			s = s[:i]
		}
	}
	return strings.Trim(s, "-")
}

func typeToken(errorType string) string {
	switch errorType {
	case "":
		return ""
	case "nil pointer dereference":
		return "nilpointer"
	case "index out of range":
		return "indexoutofrange"
	}
	t := strings.ToLower(errorType)
	if trimmed := strings.TrimSuffix(t, "exception"); trimmed != "" {
		t = trimmed
	}
	return t
}
