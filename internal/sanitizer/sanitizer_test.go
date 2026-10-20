package sanitizer_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"tailfix/internal/sanitizer"
)

func TestRedact(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "key=value env-var style",
			input: "login failed password=hunter2 for user=alice",
			want:  "login failed password=[REDACTED] for user=alice",
		},
		{
			name:  "JSON field double-quoted",
			input: `{"password": "hunter2", "user": "alice"}`,
			want:  `{"password": "[REDACTED]", "user": "alice"}`,
		},
		{
			name:  "YAML / structured log key: value",
			input: "password: hunter2",
			want:  "password: [REDACTED]",
		},
		{
			name:  "Bearer token in Authorization header",
			input: "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.abc.sig",
			want:  "Authorization: Bearer [REDACTED]",
		},
		{
			name:  "Basic auth in Authorization header",
			input: "Authorization: Basic dXNlcjpwYXNz",
			want:  "Authorization: Basic [REDACTED]",
		},
		{
			name:  "api_key underscore variant",
			input: "api_key=sk-abc123def456",
			want:  "api_key=[REDACTED]",
		},
		{
			name:  "secret field",
			input: "client_secret=supersecret99",
			want:  "client_secret=[REDACTED]",
		},
		{
			name:  "no sensitive data — message unchanged",
			input: "user alice logged in successfully",
			want:  "user alice logged in successfully",
		},
		{
			name:  "case insensitive key",
			input: "PASSWORD=hunter2",
			want:  "PASSWORD=[REDACTED]",
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sanitizer.Redact(tt.input))
		})
	}
}
