// Package stacktrace extracts the error type and the ordered frames from stack
// traces of Java/Kotlin, Node (TypeScript/JavaScript), Python and Go. It does
// not decide which frames belong to the user's code; see package repomap.
package stacktrace

import (
	"regexp"
	"slices"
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
	goServingRe = regexp.MustCompile(`(?m)\bhttp: panic serving \S+: (.*)$`) // recovered by net/http
	goFuncRe    = regexp.MustCompile(`^([\w./\-*()\[\]]+)\((.*)\)$`)
	goBareRe    = regexp.MustCompile(`^([\w./\-*()\[\]]+)$`) // zap prints functions without arguments
	goFileRe    = regexp.MustCompile(`(?m)^\t(\S+\.go):(\d+)`)
	pyTraceRe   = regexp.MustCompile(`Traceback \(most recent call last\):`)
	pyFrameRe   = regexp.MustCompile(`^\s*File "([^"]+)", line (\d+), in (\S+)`)
	pyErrorRe   = regexp.MustCompile(`^([A-Za-z_][\w.]*)(?::.*)?$`)
	nodeFrameRe = regexp.MustCompile(`^\s+at (?:async )?(?:(.+?) \()?(\S+?):(\d+):(\d+)\)?$`)
	nodeErrorRe = regexp.MustCompile(`(?m)(?:^|\s)(\w*Error)(?::|$)`)
	jvmFrameRe  = regexp.MustCompile(`^\s*at\s+([\w$.<>]+)\.([\w$<>]+)\(([\w$]+\.(?:java|kt|scala|groovy)):(\d+)\)`)
	jvmCauseRe  = regexp.MustCompile(`^Caused by: ([\w$.]+)`)
	jvmErrorRe  = regexp.MustCompile(`\b(?:[a-z_$][\w$]*\.)*([A-Z][\w$]*(?:Exception|Error|Throwable))\b`)
)

// Parse extracts the error type and frames from message. Messages that are
// not stack traces yield an empty Trace (possibly with an ErrorType).
func Parse(message string) Trace {
	switch {
	case goPanicRe.MatchString(message), goServingRe.MatchString(message), goFileRe.MatchString(message):
		return parseGo(message)
	case pyTraceRe.MatchString(message):
		return parsePython(message)
	}
	if t, ok := parseNode(message); ok {
		return t
	}
	return parseJVM(message)
}

// parseGo keeps the frames below the last panic call of the first goroutine:
// those above it belong to the handler that recovered and logged the panic.
func parseGo(message string) Trace {
	lines := strings.Split(message, "\n")
	t := Trace{ErrorType: goTraceType(message, lines[0])}
	var handler []Frame
	goroutines := 0
	for i := 0; i+1 < len(lines); i++ {
		if strings.HasPrefix(lines[i], "goroutine ") {
			goroutines++
		}
		fn := goFuncRe.FindStringSubmatch(lines[i])
		if fn == nil {
			fn = goBareRe.FindStringSubmatch(lines[i])
		}
		if fn == nil || strings.HasPrefix(lines[i], "created by ") {
			continue
		}
		file := goFileRe.FindStringSubmatch(lines[i+1])
		if file == nil {
			continue
		}
		i++
		if (fn[1] == "panic" || fn[1] == "runtime.gopanic") && goroutines <= 1 {
			handler = append(handler, t.Frames...)
			t.Frames = nil
			continue
		}
		if strings.HasPrefix(fn[1], "runtime.") || strings.HasPrefix(fn[1], "runtime/") {
			continue // never the user's code; with -trimpath the file has no telling prefix
		}
		t.Frames = append(t.Frames, Frame{File: file[1], Function: goFunction(fn[1]), Line: atoi(file[2])})
	}
	if t.Frames == nil {
		t.Frames = handler // cut off before the code that panicked
	}
	return t
}

// goTraceType names the panic. A stack logged without one (zap, debug.Stack in
// an error handler) has no type.
func goTraceType(message, firstLine string) string {
	for _, re := range []*regexp.Regexp{goPanicRe, goServingRe} {
		if m := re.FindStringSubmatch(message); m != nil {
			return goErrorType(m[1])
		}
	}
	if t := goErrorType(firstLine); t != "panic" || strings.Contains(strings.ToLower(firstLine), "panic") {
		return t
	}
	return ""
}

func goErrorType(panicMsg string) string {
	switch {
	case strings.Contains(panicMsg, "nil pointer dereference"):
		return "nil pointer dereference"
	case strings.Contains(panicMsg, "index out of range"):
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
	for line := range strings.SplitSeq(message, "\n") {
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
	for line := range strings.SplitSeq(message, "\n") {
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
		if before, after, ok := strings.CutLast(fqcn, "."); ok {
			pkg, class = before, after
		}
		path := file
		if pkg != "" {
			path = strings.ReplaceAll(pkg, ".", "/") + "/" + file
		}
		last := len(blocks) - 1
		blocks[last] = append(blocks[last], Frame{File: path, Function: class + "." + method, Line: atoi(m[4])})
	}
	// The root cause is the last "Caused by" block; its frames matter most.
	for _, block := range slices.Backward(blocks) {
		t.Frames = append(t.Frames, block...)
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
	if _, after, ok := strings.CutLast(qualified, "."); ok {
		return after
	}
	return qualified
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
