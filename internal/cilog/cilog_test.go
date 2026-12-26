package cilog_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/MarioCroSite/tailfix/internal/cilog"

	"github.com/stretchr/testify/assert"
)

func lines(s string) []string { return strings.Split(strings.TrimRight(s, "\n"), "\n") }

func TestExcerptStripsANSIAndTimestamps(t *testing.T) {
	got := cilog.Excerpt("2026-10-25T21:11:40.1234567Z \x1b[31mFAIL\x1b[0m x\n")
	assert.Equal(t, "FAIL x", strings.TrimSpace(got))
}

func TestExcerptWindowAroundFirstMarker(t *testing.T) {
	var b strings.Builder
	for i := range 1000 {
		if i == 600 {
			b.WriteString("FAIL first failure\n")
			continue
		}
		fmt.Fprintf(&b, "line %04d\n", i)
	}
	got := lines(cilog.Excerpt(b.String()))
	assert.Len(t, got, 300)
	assert.Equal(t, "line 0550", got[0])
	assert.Equal(t, "FAIL first failure", got[50])
	assert.Equal(t, "line 0849", got[299])
}

func TestExcerptFallsBackToTail(t *testing.T) {
	var b strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&b, "line %04d\n", i)
	}
	got := lines(cilog.Excerpt(b.String()))
	assert.Len(t, got, 300)
	assert.Equal(t, "line 0700", got[0])
	assert.Equal(t, "line 0999", got[299])
}

func TestExcerptCapsBytes(t *testing.T) {
	long := strings.Repeat("x", 1000)
	var b strings.Builder
	for range 300 {
		b.WriteString(long + "\n")
	}
	assert.LessOrEqual(t, len(cilog.Excerpt(b.String())), 32768)
}

func TestExcerptRedacts(t *testing.T) {
	got := cilog.Excerpt("connecting with password=hunter2\nAuthorization: Bearer abc.def.ghi\nFAIL x\n")
	assert.NotContains(t, got, "hunter2")
	assert.NotContains(t, got, "abc.def.ghi")
}

func TestIsInfrastructure(t *testing.T) {
	for _, s := range []string{
		"The runner has received a shutdown signal.",
		"lost communication with the server",
		"Error: The operation was canceled.",
		"write /tmp/x: No space left on device",
		"npm ERR! code ETIMEDOUT",
		"read ECONNRESET",
		"Could not resolve host: github.com",
		"Connection timed out after 30000 ms",
		"API rate limit exceeded for installation",
		"Error: Process completed with exit code 137.",
	} {
		assert.True(t, cilog.IsInfrastructure(s), s)
	}
	assert.False(t, cilog.IsInfrastructure("expected: <1> but was: <2>\nFAIL UserServiceTest"))
}

func TestFilesMentioned(t *testing.T) {
	excerpt := "[ERROR] /home/runner/work/x/src/main/java/com/a/UserService.java:[42,7] error: cannot find symbol\n" +
		"java.lang.AssertionError: expected\n" +
		"\tat com.a.UserServiceTest.find(UserServiceTest.java:31)\n" +
		"    internal/x/h_test.go:12: expected 1\n" +
		"  File \"/app/b/c.py\", line 3, in f\n" +
		"loaded /usr/lib/x.so\n" +
		"again src/main/java/com/a/UserService.java:50\n"
	assert.Equal(t, []string{
		"/home/runner/work/x/src/main/java/com/a/UserService.java",
		"com/a/UserServiceTest.java",
		"internal/x/h_test.go",
		"/app/b/c.py",
	}, cilog.FilesMentioned(excerpt))
}

func TestExcerptIsValidUTF8WhenOneLineIsCut(t *testing.T) {
	assert.True(t, utf8.ValidString(cilog.Excerpt("x"+strings.Repeat("é", 40000))))
}
