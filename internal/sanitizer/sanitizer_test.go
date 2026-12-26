package sanitizer_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/sanitizer"

	"github.com/stretchr/testify/assert"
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
		{"prefixed env var", "DB_PASSWORD=hunter2 x", "DB_PASSWORD=[REDACTED] x"},
		{"aws secret", "AWS_SECRET_ACCESS_KEY=abc/def x", "AWS_SECRET_ACCESS_KEY=[REDACTED] x"},
		{"camelCase key", "accessToken=abc123", "accessToken=[REDACTED]"},
		{"prefixed JSON key", `{"access_token": "abc123", "n": 1}`, `{"access_token": "[REDACTED]", "n": 1}`},
		{"JSON value with escaped quote", `{"password": "a\"b", "n": 1}`, `{"password": "[REDACTED]", "n": 1}`},
		{"escaped JSON", `body={\"password\":\"hunter2\",\"n\":1}`, `body={\"password\":\"[REDACTED]\",\"n\":1}`},
		{"python dict", `{'password': 'hunter2', 'n': 1}`, `{'password': '[REDACTED]', 'n': 1}`},
		{"quoted value with spaces", `password="correct horse" user=bob`, `password=[REDACTED] user=bob`},
		{"scheme before the token", "token: Bearer abc123", "token: [REDACTED]"},
		{"authorization in JSON", `{"authorization": "Bearer abc.def"}`, `{"authorization": "Bearer [REDACTED]"}`},
		{"URL credentials", "dial postgres://app:hunter2@db:5432/x failed", "dial postgres://app:[REDACTED]@db:5432/x failed"},
		{"URL password containing @", "redis://:p@ss@cache:6379", "redis://:[REDACTED]@cache:6379"},
		{"URL with port is kept", "GET http://api:8080/users/a@b.c", "GET http://api:8080/users/a@b.c"},
		{"bare GitHub token", "bad ghp_abcdefghijklmnopqrstuvwxyz0123456789", "bad [REDACTED]"},
		{"bare Anthropic key", "key sk-ant-api03-abcdefghijklmnop", "key [REDACTED]"},
		{"bare AWS key id", "id AKIAIOSFODNN7EXAMPLE", "id [REDACTED]"},
		{"bare JWT", "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln expired", "jwt [REDACTED] expired"},
		{"private key block", "x\n-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----\ny", "x\n[REDACTED]\ny"},
		{"exception class is not a key", "jwt.InvalidToken: Signature expired", "jwt.InvalidToken: Signature expired"},
		{"exception class with a value", "InvalidToken: abc123", "InvalidToken: [REDACTED]"},
		{"parser message is kept", "SyntaxError: Unexpected token: foo at 1", "SyntaxError: Unexpected token: foo at 1"},
		{"rejected password stays hidden", "invalid password: hunter", "invalid password: [REDACTED]"},
		{"token count is kept", "max_tokens=1024 tokens: 5", "max_tokens=1024 tokens: 5"},
		{"stack frame is kept", "\tat com.acme.TokenService.token(TokenService.java:42)", "\tat com.acme.TokenService.token(TokenService.java:42)"},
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
