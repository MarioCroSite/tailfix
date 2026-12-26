package logparse_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/logparse"

	"github.com/stretchr/testify/assert"
)

func TestMessage(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"plain text unchanged", "ERROR db down", "ERROR db down"},
		{"json msg", `{"level":"error","ts":1,"msg":"db down"}`, "db down"},
		{"json message with error", `{"message":"save failed","error":"disk full"}`, "save failed: disk full"},
		{"error already in message", `{"msg":"save failed: disk full","error":"disk full"}`, "save failed: disk full"},
		{"logstash stack_trace", `{"message":"Failed","stack_trace":"java.lang.NullPointerException: null\n\tat com.acme.A.b(A.java:4)"}`,
			"Failed\njava.lang.NullPointerException: null\n\tat com.acme.A.b(A.java:4)"},
		{"pino err object", `{"level":50,"msg":"boom","err":{"type":"TypeError","message":"x is undefined","stack":"TypeError: x is undefined\n    at add (/app/src/cart.ts:1:2)"}}`,
			"boom\nTypeError: x is undefined\n    at add (/app/src/cart.ts:1:2)"},
		{"error object without stack", `{"msg":"boom","err":{"type":"TypeError","message":"bad"}}`, "boom: TypeError: bad"},
		{"python exc_info", `{"message":"boom","exc_info":"Traceback (most recent call last):\n  File \"a.py\", line 1, in f\nKeyError: 1"}`,
			"boom\nTraceback (most recent call last):\n  File \"a.py\", line 1, in f\nKeyError: 1"},
		{"ECS flat keys", `{"message":"boom","error.stack_trace":"E\n\tat a.B.c(B.java:1)"}`, "boom\nE\n\tat a.B.c(B.java:1)"},
		{"joined lines after the JSON are kept", "{\"msg\":\"boom\"}\n\tat a.B.c(B.java:1)", "boom\n\tat a.B.c(B.java:1)"},
		{"json without a message unchanged", `{"level":"error","code":7}`, `{"level":"error","code":7}`},
		{"invalid json unchanged", `{oops`, `{oops`},
		{"logfmt", `time=2026-10-25T10:00:00Z level=ERROR msg="db down" err="dial tcp: refused"`, "db down: dial tcp: refused"},
		{"logfmt unquoted", `level=error msg=timeout`, "timeout"},
		{"logfmt escaped quote", `level=error msg="bad \"x\""`, `bad "x"`},
		{"text mentioning msg= unchanged", `ERROR handler: msg=x level=y`, `ERROR handler: msg=x level=y`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, logparse.Message(tc.raw)) })
	}
}
