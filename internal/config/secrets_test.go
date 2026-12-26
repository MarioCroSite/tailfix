package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSecretFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func TestSecretFromEnv(t *testing.T) {
	t.Setenv("X", "abc")
	got, err := config.Secret("X")
	require.NoError(t, err)
	assert.Equal(t, "abc", got)
}

func TestSecretFromFile(t *testing.T) {
	cases := map[string]string{
		"abc\n":   "abc",
		"abc\r\n": "abc",
		"a b\n":   "a b",
		"abc":     "abc",
	}
	for content, want := range cases {
		t.Setenv("X_FILE", writeSecretFile(t, content))
		got, err := config.Secret("X")
		require.NoError(t, err)
		assert.Equal(t, want, got, "content %q", content)
	}
}

func TestSecretBothSetIsError(t *testing.T) {
	t.Setenv("X", "abc")
	t.Setenv("X_FILE", writeSecretFile(t, "def"))
	_, err := config.Secret("X")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "X")
	assert.Contains(t, err.Error(), "X_FILE")
}

func TestSecretUnset(t *testing.T) {
	got, err := config.Secret("TAILFIX_TEST_SECRET_THAT_IS_NOT_SET")
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestSecretMissingFile(t *testing.T) {
	t.Setenv("X_FILE", "/nonexistent/tailfix-secret")
	_, err := config.Secret("X")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "X_FILE")
}
