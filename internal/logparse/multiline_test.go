package logparse_test

import (
	"strings"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/logparse"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Unix(1700000000, 0)

// pushAll pushes lines into one stream, 1 ms apart, and returns completed entries.
func pushAll(a *logparse.Assembler, stream string, lines ...string) []logparse.Line {
	var out []logparse.Line
	for i, text := range lines {
		out = append(out, a.Push(logparse.Line{
			Stream:    stream,
			Timestamp: t0.Add(time.Duration(i) * time.Millisecond),
			Text:      text,
			Labels:    map[string]string{"line": text},
		})...)
	}
	return out
}

func newAssembler() *logparse.Assembler { return logparse.NewAssembler(500, 2*time.Second) }

func TestAssemblerJoinsJavaSpringTrace(t *testing.T) {
	trace := []string{
		"2026-10-25 21:03:11.482 ERROR 1 --- [x] c.a.UserService : Failed",
		"java.lang.NullPointerException: null",
		"\tat com.acme.UserService.find(UserService.java:42)",
		"Caused by: java.lang.IllegalStateException: x",
		"\t... 12 more",
	}
	a := newAssembler()
	out := pushAll(a, "s", append(trace, "2026-10-25 21:03:12.000 INFO 1 --- [x] c.a.Other : next")...)
	require.Len(t, out, 1)
	assert.Equal(t, strings.Join(trace, "\n"), out[0].Text)
	assert.Equal(t, t0, out[0].Timestamp)
	assert.Equal(t, trace[0], out[0].Labels["line"], "labels come from the first line")
}

func TestAssemblerJoinsPythonTraceback(t *testing.T) {
	trace := []string{
		"ERROR:root:boom",
		"Traceback (most recent call last):",
		`  File "/app/x.py", line 3, in f`,
		"    d['x']",
		"KeyError: 'x'",
	}
	a := newAssembler()
	out := pushAll(a, "s", trace...)
	assert.Empty(t, out)
	all := a.FlushAll()
	require.Len(t, all, 1)
	assert.Equal(t, strings.Join(trace, "\n"), all[0].Text)
}

func TestAssemblerJoinsGoPanic(t *testing.T) {
	trace := []string{
		"panic: runtime error: invalid memory address or nil pointer dereference",
		"[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x1]",
		"",
		"goroutine 1 [running]:",
		"main.(*Handler).ServeHTTP(0x0, {0x0, 0x0})",
		"\t/app/internal/http/handler.go:42 +0x1d",
		"created by net/http.(*Server).Serve in goroutine 1",
	}
	a := newAssembler()
	assert.Empty(t, pushAll(a, "s", trace...))
	all := a.FlushAll()
	require.Len(t, all, 1)
	assert.Equal(t, strings.Join(trace, "\n"), all[0].Text)
}

func TestAssemblerJoinsNodeTrace(t *testing.T) {
	trace := []string{
		"TypeError: Cannot read properties of undefined",
		"    at addItem (/app/src/cart.ts:12:5)",
		"    at async handler (/app/src/api.ts:8:3)",
	}
	a := newAssembler()
	assert.Empty(t, pushAll(a, "s", trace...))
	all := a.FlushAll()
	require.Len(t, all, 1)
	assert.Equal(t, strings.Join(trace, "\n"), all[0].Text)
}

func TestAssemblerSingleEntryPassesThrough(t *testing.T) {
	whole := "ERROR Failed\njava.lang.NullPointerException\n\tat com.acme.A.b(A.java:1)"
	a := newAssembler()
	out := pushAll(a, "s", whole, "INFO next")
	require.Len(t, out, 1)
	assert.Equal(t, whole, out[0].Text)
}

func TestAssemblerStreamsDoNotMix(t *testing.T) {
	a := newAssembler()
	push := func(stream, text string, ms int) {
		a.Push(logparse.Line{Stream: stream, Timestamp: t0.Add(time.Duration(ms) * time.Millisecond), Text: text})
	}
	push("a", "ERROR a failed", 0)
	push("b", "ERROR b failed", 1)
	push("a", "\tat a.A.x(A.java:1)", 2)
	push("b", "\tat b.B.y(B.java:2)", 3)
	all := a.FlushAll()
	require.Len(t, all, 2)
	texts := map[string]string{all[0].Stream: all[0].Text, all[1].Stream: all[1].Text}
	assert.Equal(t, "ERROR a failed\n\tat a.A.x(A.java:1)", texts["a"])
	assert.Equal(t, "ERROR b failed\n\tat b.B.y(B.java:2)", texts["b"])
}

func TestAssemblerMaxLines(t *testing.T) {
	lines := []string{"ERROR boom"}
	for range 600 {
		lines = append(lines, "\tat x.X.y(X.java:1)")
	}
	a := newAssembler()
	out := pushAll(a, "s", lines...)
	out = append(out, a.FlushAll()...)
	require.NotEmpty(t, out)
	assert.Len(t, strings.Split(out[0].Text, "\n"), 500)
	total := 0
	for _, e := range out {
		total += len(strings.Split(e.Text, "\n"))
	}
	assert.Equal(t, 601, total, "no line is dropped")
}

func TestAssemblerMaxGap(t *testing.T) {
	a := newAssembler()
	a.Push(logparse.Line{Stream: "s", Timestamp: t0, Text: "ERROR boom"})
	out := a.Push(logparse.Line{Stream: "s", Timestamp: t0.Add(3 * time.Second), Text: "\tat x.X.y(X.java:1)"})
	require.Len(t, out, 1)
	assert.Equal(t, "ERROR boom", out[0].Text)
}

func TestAssemblerEndCycle(t *testing.T) {
	a := newAssembler()
	a.Push(logparse.Line{Stream: "s", Timestamp: t0, Text: "ERROR boom"})
	assert.Empty(t, a.EndCycle(), "extended during this cycle")
	out := a.EndCycle()
	require.Len(t, out, 1)
	assert.Equal(t, "ERROR boom", out[0].Text)
	assert.Empty(t, a.FlushAll())
}

func TestAssemblerFlushAll(t *testing.T) {
	a := newAssembler()
	a.Push(logparse.Line{Stream: "a", Timestamp: t0, Text: "ERROR a"})
	a.Push(logparse.Line{Stream: "b", Timestamp: t0, Text: "ERROR b"})
	assert.Len(t, a.FlushAll(), 2)
	assert.Empty(t, a.FlushAll())
}

func TestAssemblerUnindentedExceptionWithoutPendingIsHeader(t *testing.T) {
	a := newAssembler()
	assert.Empty(t, a.Push(logparse.Line{Stream: "s", Timestamp: t0, Text: "KeyError: 'x'"}))
	all := a.FlushAll()
	require.Len(t, all, 1)
	assert.Equal(t, "KeyError: 'x'", all[0].Text)
}

func TestAssemblerCompleteEntriesNotJoined(t *testing.T) {
	trace := "java.lang.NullPointerException: user is null\n\tat com.example.UserService.getUser(UserService.java:42)"
	a := newAssembler()
	out := pushAll(a, "s", trace, trace, trace)
	out = append(out, a.FlushAll()...)
	require.Len(t, out, 3, "an entry that already spans lines is never a continuation")
	for _, e := range out {
		assert.Equal(t, trace, e.Text)
	}
}

func TestAssemblerExceptionLineNotGluedOntoInfoEntry(t *testing.T) {
	for _, header := range []string{"TypeError: Cannot read properties of undefined", "Traceback (most recent call last):"} {
		a := newAssembler()
		a.Push(logparse.Line{Stream: "s", Timestamp: t0, Text: "2026-10-25 INFO request ok"})
		out := a.Push(logparse.Line{Stream: "s", Timestamp: t0.Add(time.Second), Text: header})
		require.Len(t, out, 1, header)
		assert.Equal(t, "2026-10-25 INFO request ok", out[0].Text)
	}
}

func TestAssemblerOldestPending(t *testing.T) {
	a := newAssembler()
	_, ok := a.OldestPending()
	assert.False(t, ok)
	a.Push(logparse.Line{Stream: "b", Timestamp: t0.Add(time.Second), Text: "ERROR b"})
	a.Push(logparse.Line{Stream: "a", Timestamp: t0, Text: "ERROR a"})
	oldest, ok := a.OldestPending()
	require.True(t, ok)
	assert.Equal(t, t0, oldest)
}

func TestAssemblerJoinsRecoveredGoPanics(t *testing.T) {
	stack := []string{"goroutine 7 [running]:", "net/http.(*conn).serve.func1()", "\t/usr/local/go/src/net/http/server.go:1947 +0xbe",
		"main.(*H).Get(0x0)", "\t/app/h.go:42 +0x1d"}
	for _, first := range []string{"2026/12/26 10:00:00 http: panic serving 10.0.0.1:5555: boom", "ERROR panic recovered: boom"} {
		a := newAssembler()
		lines := append([]string{first}, stack...)
		assert.Empty(t, pushAll(a, "s", lines...))
		all := a.FlushAll()
		require.Len(t, all, 1)
		assert.Equal(t, strings.Join(lines, "\n"), all[0].Text)
	}
}

func TestAssemblerJoinsABareGoStack(t *testing.T) {
	lines := []string{"goroutine 7 [running]:", "main.(*H).Get(0x0)", "\t/app/h.go:42 +0x1d"}
	a := newAssembler()
	assert.Len(t, pushAll(a, "s", append([]string{"INFO recovered"}, lines...)...), 1)
	all := a.FlushAll()
	require.Len(t, all, 1)
	assert.Equal(t, strings.Join(lines, "\n"), all[0].Text)
}
