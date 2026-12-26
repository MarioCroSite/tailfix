package logparse_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/logparse"

	"github.com/stretchr/testify/assert"
)

const (
	javaTrace   = "Failed\njava.lang.NullPointerException: null\n\tat com.acme.UserService.find(UserService.java:42)"
	pythonTrace = "Traceback (most recent call last):\n  File \"/app/x.py\", line 3, in f"
	goPanic     = "panic: runtime error: invalid memory address"
	javaThread  = "Exception in thread \"main\" java.lang.IllegalStateException"
	nodeTrace   = "TypeError: x\n    at addItem (/app/src/cart.ts:12:5)"
)

func TestDetectLevel(t *testing.T) {
	cases := []struct {
		name    string
		labels  map[string]string
		message string
		want    string
	}{
		// labels
		{"label level", map[string]string{"level": "ERROR"}, "x", "error"},
		{"label severity fatal", map[string]string{"severity": "fatal"}, "x", "critical"},
		{"label detected_level", map[string]string{"detected_level": "warn"}, "x", "warn"},
		{"detected_level unknown is absent", map[string]string{"detected_level": "unknown"}, "x", ""},
		{"label lvl err", map[string]string{"lvl": "err"}, "x", "error"},
		{"label wins over body", map[string]string{"level": "info"}, `{"level":"error"}`, "info"},

		// JSON
		{"json level", nil, `{"level":"error","msg":"x"}`, "error"},
		{"json severity", nil, `{"severity":"CRITICAL"}`, "critical"},
		{"json levelname", nil, `{"levelname":"ERROR"}`, "error"},
		{"json flat log.level", nil, `{"log.level":"error"}`, "error"},
		{"json nested log.level", nil, `{"log":{"level":"error"}}`, "error"},
		{"pino numeric error", nil, `{"level":50,"msg":"x"}`, "error"},
		{"pino numeric fatal", nil, `{"level":60,"msg":"x"}`, "critical"},
		{"pino numeric warn", nil, `{"level":40,"msg":"x"}`, "warn"},
		{"pino numeric info", nil, `{"level":30,"msg":"x"}`, "info"},
		{"invalid json falls through", nil, `{oops ERROR`, "error"},

		// logfmt
		{"logfmt level", nil, `ts=1 level=error msg="x"`, "error"},
		{"logfmt lvl", nil, `lvl=warn msg=x`, "warn"},
		{"logfmt quoted", nil, `level="fatal" msg=x`, "critical"},

		// plain text
		{"spring boot", nil, "2026-10-25 21:03:11.482 ERROR 1 --- [exec-3] c.a.UserService : Failed", "error"},
		{"python logging", nil, "ERROR:root:boom", "error"},
		{"bracketed lowercase", nil, "[error] boom", "error"},
		{"warn token", nil, "2026-10-25 WARN something", "warn"},
		{"jul severe", nil, "SEVERE: x", "error"},
		{"lowercase plain word ignored", nil, "user error occurred while saving", ""},
		{"level token beyond sixth field ignored", nil, "a b c d e f ERROR", ""},

		// stack-trace override
		{"java trace at info", map[string]string{"level": "info"}, javaTrace, "error"},
		{"python trace at warn", map[string]string{"level": "warn"}, pythonTrace, "error"},
		{"go panic", nil, goPanic, "error"},
		{"java thread exception", nil, javaThread, "error"},
		{"node trace", nil, nodeTrace, "error"},
		{"critical stays critical with trace", map[string]string{"level": "fatal"}, javaTrace, "critical"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, logparse.DetectLevel(tc.labels, tc.message))
		})
	}
}

func TestIsError(t *testing.T) {
	assert.True(t, logparse.IsError("error"))
	assert.True(t, logparse.IsError("critical"))
	assert.False(t, logparse.IsError("warn"))
	assert.False(t, logparse.IsError("info"))
	assert.False(t, logparse.IsError(""))
}

func TestHasStackTrace(t *testing.T) {
	for _, msg := range []string{javaTrace, pythonTrace, goPanic, javaThread, nodeTrace} {
		assert.True(t, logparse.HasStackTrace(msg), msg)
	}
	assert.False(t, logparse.HasStackTrace("all good"))
	assert.False(t, logparse.HasStackTrace("at least 3 retries"))
	assert.False(t, logparse.HasStackTrace("retrying\n  at least once more"))
}

func TestRecoveredGoPanicIsAnError(t *testing.T) {
	assert.Equal(t, logparse.LevelError, logparse.DetectLevel(nil, "2026/12/26 10:00:00 http: panic serving 10.0.0.1:5555: boom"))
	assert.Equal(t, logparse.LevelError, logparse.DetectLevel(nil, "recovered: boom\ngoroutine 7 [running]:\nmain.f()\n\t/app/a.go:1 +0x1"))
}
