// Package stacktrace extracts the error type and the ordered frames from stack
// traces of Java/Kotlin, Node (TypeScript/JavaScript), Python and Go. It does
// not decide which frames belong to the user's code; see package repomap.
package stacktrace

import (
	"regexp"
	"strconv"
	"strings"
)

// Frame is one stack frame as written in the trace.
type Frame struct {
	File     string // trace path; JVM: package dirs + file name, e.g. "com/acme/user/UserService.java"
	Function string // e.g. "UserService.findByUser", "addItem", "charge", "(*Handler).ServeHTTP"
	Line     int
}

// Trace is what Parse extracts from one log message.
type Trace struct {
	ErrorType string  // simple name, e.g. "NullPointerException", "TypeError", "nil pointer dereference"; "" if none
	Frames    []Frame // innermost/root-cause frames first
}

var (
	goPanicRe   = regexp.MustCompile(`(?m)^panic: (.*)$`)
	goFuncRe    = regexp.MustCompile(`^([\w./\-*()]+)\((.*)\)$`)
	goFileRe    = regexp.MustCompile(`^\t(\S+\.go):(\d+)`)
	pyTraceRe   = regexp.MustCompile(`Traceback \(most recent call last\):`)
	pyFrameRe   = regexp.MustCompile(`^\s*File "([^"]+)", line (\d+), in (\S+)`)
	pyErrorRe   = regexp.MustCompile(`^([A-Za-z_][\w.]*)(?::.*)?$`)
	nodeFrameRe = regexp.MustCompile(`^\s+at (?:async )?(?:(.+?) \()?(\S+?):(\d+):(\d+)\)?$`)
	nodeErrorRe = regexp.MustCompile(`(?m)^(\w*Error)(?::|$)`)
	jvmFrameRe  = regexp.MustCompile(`^\s*at\s+([\w$.<>]+)\.([\w$<>]+)\(([\w$]+\.(?:java|kt|scala|groovy)):(\d+)\)`)
	jvmCauseRe  = regexp.MustCompile(`^Caused by: ([\w$.]+)`)
	jvmErrorRe  = regexp.MustCompile(`\b(?:[a-z_$][\w$]*\.)*([A-Z][\w$]*(?:Exception|Error|Throwable))\b`)
)

// Parse extracts the error type and frames from message. Messages that are
// not stack traces yield an empty Trace (possibly with an ErrorType).
func Parse(message string) Trace {
	switch {
	case goPanicRe.MatchString(message):
		return parseGo(message)
	case pyTraceRe.MatchString(message):
		return parsePython(message)
	}
	if t, ok := parseNode(message); ok {
		return t
	}
	return parseJVM(message)
}

func parseGo(message string) Trace {
	t := Trace{ErrorType: goErrorType(goPanicRe.FindStringSubmatch(message)[1])}
	lines := strings.Split(message, "\n")
	for i := 0; i+1 < len(lines); i++ {
		fn := goFuncRe.FindStringSubmatch(lines[i])
		if fn == nil || strings.HasPrefix(lines[i], "created by ") {
			continue
		}
		file := goFileRe.FindStringSubmatch(lines[i+1])
		if file == nil {
			continue
		}
		t.Frames = append(t.Frames, Frame{File: file[1], Function: goFunction(fn[1]), Line: atoi(file[2])})
		i++
	}
	return t
}

func goErrorType(panicMsg string) string {
	msg := strings.TrimPrefix(panicMsg, "runtime error: ")
	switch {
	case strings.Contains(msg, "nil pointer dereference"):
		return "nil pointer dereference"
	case strings.HasPrefix(msg, "index out of range"):
		return "index out of range"
	default:
		return "panic"
	}
}

// goFunction drops the import path and package: "net/http.serverHandler.ServeHTTP"
// → "serverHandler.ServeHTTP", "main.(*Handler).ServeHTTP" → "(*Handler).ServeHTTP".
func goFunction(qualified string) string {
	if i := strings.LastIndex(qualified, "/"); i >= 0 {
		qualified = qualified[i+1:]
	}
	if i := strings.Index(qualified, "."); i >= 0 {
		return qualified[i+1:]
	}
	return qualified
}

func parsePython(message string) Trace {
	var t Trace
	lines := strings.Split(message, "\n")
	inTrace := false
	for _, line := range lines {
		if pyTraceRe.MatchString(line) {
			inTrace = true
			continue
		}
		if !inTrace {
			continue
		}
		if m := pyFrameRe.FindStringSubmatch(line); m != nil {
			// Python prints the outermost frame first; keep innermost first.
			t.Frames = append([]Frame{{File: m[1], Function: m[3], Line: atoi(m[2])}}, t.Frames...)
			continue
		}
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		if m := pyErrorRe.FindStringSubmatch(line); m != nil {
			t.ErrorType = simpleName(m[1])
		}
	}
	return t
}

func parseNode(message string) (Trace, bool) {
	var t Trace
	found := false
	for _, line := range strings.Split(message, "\n") {
		m := nodeFrameRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		found = true
		file := strings.TrimPrefix(m[2], "file://")
		if strings.HasPrefix(file, "node:") || strings.HasPrefix(file, "internal/") {
			continue
		}
		t.Frames = append(t.Frames, Frame{File: file, Function: m[1], Line: atoi(m[3])})
	}
	if !found {
		return Trace{}, false
	}
	if m := nodeErrorRe.FindStringSubmatch(message); m != nil {
		t.ErrorType = m[1]
	}
	return t, true
}

func parseJVM(message string) Trace {
	var t Trace
	blocks := [][]Frame{nil}
	cause := ""
	for _, line := range strings.Split(message, "\n") {
		if m := jvmCauseRe.FindStringSubmatch(line); m != nil {
			cause = simpleName(m[1])
			blocks = append(blocks, nil)
			continue
		}
		m := jvmFrameRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		fqcn, method, file := m[1], m[2], m[3]
		pkg, class := "", fqcn
		if i := strings.LastIndex(fqcn, "."); i >= 0 {
			pkg, class = fqcn[:i], fqcn[i+1:]
		}
		path := file
		if pkg != "" {
			path = strings.ReplaceAll(pkg, ".", "/") + "/" + file
		}
		last := len(blocks) - 1
		blocks[last] = append(blocks[last], Frame{File: path, Function: class + "." + method, Line: atoi(m[4])})
	}
	// The root cause is the last "Caused by" block; its frames matter most.
	for i := len(blocks) - 1; i >= 0; i-- {
		t.Frames = append(t.Frames, blocks[i]...)
	}
	t.ErrorType = cause
	if t.ErrorType == "" {
		if m := jvmErrorRe.FindStringSubmatch(message); m != nil {
			t.ErrorType = m[1]
		}
	}
	return t
}

func simpleName(qualified string) string {
	if i := strings.LastIndex(qualified, "."); i >= 0 {
		return qualified[i+1:]
	}
	return qualified
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
