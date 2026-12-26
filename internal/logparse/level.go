// Package logparse turns raw log lines into structured signals: the canonical
// log level and multiline stack-trace reassembly. Its functions are pure and
// independent of any log source.
package logparse

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Canonical levels returned by DetectLevel.
const (
	LevelCritical = "critical"
	LevelError    = "error"
	LevelWarn     = "warn"
	LevelInfo     = "info"
	LevelDebug    = "debug"
)

var synonyms = map[string]string{
	"fatal": LevelCritical, "critical": LevelCritical, "crit": LevelCritical,
	"panic": LevelCritical, "alert": LevelCritical, "emerg": LevelCritical,
	"error": LevelError, "err": LevelError, "severe": LevelError,
	"warn": LevelWarn, "warning": LevelWarn,
	"info": LevelInfo, "notice": LevelInfo, "information": LevelInfo,
	"debug": LevelDebug, "trace": LevelDebug,
}

var labelKeys = []string{"level", "severity", "detected_level", "lvl"}

var jsonKeys = []string{"level", "severity", "levelname", "lvl", "log.level"}

var logfmtRe = regexp.MustCompile(`(?:^|\s)(?:level|lvl)="?([A-Za-z]+)"?`)

// maxTextFields bounds how far into the first line a plain-text level token may appear.
const maxTextFields = 6

var stackTraceRes = []*regexp.Regexp{
	regexp.MustCompile(`Exception in thread "`),
	regexp.MustCompile(`Traceback \(most recent call last\):`),
	regexp.MustCompile(`(?m)^panic: `),
	regexp.MustCompile(`\bhttp: panic serving `), // recovered by net/http
	regexp.MustCompile(`(?m)^goroutine \d+ \[running\]:`),
	regexp.MustCompile(`(?m)^Caused by: `),
	regexp.MustCompile(`(?m)^\s*at [\w$.<>]+\([\w$]+\.(?:java|kt|scala|groovy):\d+\)`),
	regexp.MustCompile(`(?m)^\s+at .*?\(?[^\s()]+:\d+:\d+\)?$`),
}

// DetectLevel resolves the canonical level of a log entry from, in order, its
// stream labels, a JSON body, a logfmt body, and a plain-text level token. It
// returns "" when no level is found. An entry with a stack-trace shape is an
// error even when logged at a lower level.
func DetectLevel(labels map[string]string, message string) string {
	level := resolveLevel(labels, message)
	if !IsError(level) && HasStackTrace(message) {
		return LevelError
	}
	return level
}

// IsError reports whether a canonical level counts as an error.
func IsError(level string) bool {
	return level == LevelError || level == LevelCritical
}

// HasStackTrace reports whether message looks like an exception or stack trace
// in any of the supported languages.
func HasStackTrace(message string) bool {
	for _, re := range stackTraceRes {
		if re.MatchString(message) {
			return true
		}
	}
	return false
}

func resolveLevel(labels map[string]string, message string) string {
	for _, k := range labelKeys {
		if v, ok := labels[k]; ok {
			if lvl := canonical(v); lvl != "" {
				return lvl
			}
		}
	}
	trimmed := strings.TrimSpace(message)
	if strings.HasPrefix(trimmed, "{") {
		if lvl := jsonLevel(trimmed); lvl != "" {
			return lvl
		}
	}
	firstLine, _, _ := strings.Cut(trimmed, "\n")
	if m := logfmtRe.FindStringSubmatch(firstLine); m != nil {
		if lvl := canonical(m[1]); lvl != "" {
			return lvl
		}
	}
	return textLevel(firstLine)
}

func canonical(v string) string {
	return synonyms[strings.ToLower(strings.TrimSpace(v))]
}

func jsonLevel(body string) string {
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return ""
	}
	for _, k := range jsonKeys {
		switch v := doc[k].(type) {
		case string:
			if lvl := canonical(v); lvl != "" {
				return lvl
			}
		case float64:
			if lvl := numericLevel(v); lvl != "" {
				return lvl
			}
		}
	}
	if nested, ok := doc["log"].(map[string]any); ok {
		if s, ok := nested["level"].(string); ok {
			return canonical(s)
		}
	}
	return ""
}

// numericLevel maps the pino/bunyan scale (10 trace … 60 fatal). Values below
// 10 are left unresolved: they belong to other scales such as syslog's.
func numericLevel(v float64) string {
	switch {
	case v >= 60:
		return LevelCritical
	case v >= 50:
		return LevelError
	case v >= 40:
		return LevelWarn
	case v >= 30:
		return LevelInfo
	case v >= 10:
		return LevelDebug
	}
	return ""
}

// textLevel finds a level token among the first fields of a plain-text line.
// Only UPPERCASE tokens (ERROR, WARN) or bracketed ones ([error]) count, so
// ordinary words like "error" inside a sentence do not.
func textLevel(line string) string {
	fields := strings.Fields(line)
	if len(fields) > maxTextFields {
		fields = fields[:maxTextFields]
	}
	for _, f := range fields {
		bracketed := strings.HasPrefix(f, "[") || strings.HasPrefix(f, "<")
		token, _, _ := strings.Cut(f, ":")
		token = strings.Trim(token, "[]()<>")
		if token == "" {
			continue
		}
		if !bracketed && token != strings.ToUpper(token) {
			continue
		}
		if lvl := canonical(token); lvl != "" {
			return lvl
		}
	}
	return ""
}
