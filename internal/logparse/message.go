package logparse

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

var (
	messageKeys = []string{"message", "msg", "event"}
	errorKeys   = []string{"error", "err", "exception", "exc_info", "error.message"}
	stackKeys   = []string{"stack_trace", "stackTrace", "stacktrace", "stack", "traceback", "error.stack_trace"}

	logfmtStartRe = regexp.MustCompile(`^[\w.\-]+=`)
	logfmtPairRe  = regexp.MustCompile(`(?:^|\s)([\w.\-]+)=("(?:[^"\\]|\\.)*"|\S*)`)
)

// Message returns the human-readable part of a structured (JSON or logfmt)
// log entry: its message, its error and its stack trace, with real newlines.
// Signatures and stack-trace parsing need this text: in the raw entry every
// value is quoted, so distinct errors look alike and escaped frames are
// invisible. Entries that are not structured, or carry no message or error,
// are returned unchanged.
func Message(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		var doc map[string]any
		if dec.Decode(&doc) != nil {
			return raw
		}
		return compose(doc, trimmed[dec.InputOffset():], raw)
	}
	first, rest, _ := strings.Cut(trimmed, "\n")
	if !logfmtStartRe.MatchString(first) || logfmtRe.FindString(first) == "" {
		return raw
	}
	doc := map[string]any{}
	for _, m := range logfmtPairRe.FindAllStringSubmatch(first, -1) {
		value := m[2]
		if strings.HasPrefix(value, `"`) {
			if unquoted, err := strconv.Unquote(value); err == nil {
				value = unquoted
			} else {
				value = strings.Trim(value, `"`)
			}
		}
		doc[m[1]] = value
	}
	return compose(doc, rest, raw)
}

// compose joins the message, error and stack found in doc; rest holds
// continuation lines that followed the structured entry.
func compose(doc map[string]any, rest, raw string) string {
	text := firstString(doc, messageKeys)
	stack := firstString(doc, stackKeys)
	detail := ""
	for _, k := range errorKeys {
		switch v := doc[k].(type) {
		case string:
			detail = strings.TrimSpace(v)
		case map[string]any:
			detail = joinNonEmpty(": ", firstString(v, []string{"type", "name", "class", "exception_class"}),
				firstString(v, []string{"message", "msg", "exception_message"}))
			if stack == "" {
				stack = firstString(v, stackKeys)
			}
		}
		if detail != "" {
			break
		}
	}
	if stack == "" && strings.Contains(detail, "\n") {
		stack, detail = detail, "" // e.g. Python's exc_info holds the whole traceback
	}
	if text == "" && detail == "" && stack == "" {
		return raw
	}
	if !strings.Contains(text, detail) && !strings.Contains(stack, detail) {
		text = joinNonEmpty(": ", text, detail)
	}
	return joinNonEmpty("\n", text, stack, strings.TrimLeft(rest, "\r\n"))
}

func firstString(doc map[string]any, keys []string) string {
	for _, k := range keys {
		if s, ok := doc[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func joinNonEmpty(sep string, parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}
