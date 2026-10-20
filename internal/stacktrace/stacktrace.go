package stacktrace

import (
	"regexp"
	"strconv"
	"strings"
)

// Frame holds a resolved file path and line number extracted from a stack trace.
type Frame struct {
	File string // relative path, e.g. "src/main/java/com/example/UserService.java"
	Line int
}

var (
	// Java/Kotlin: at com.example.service.UserService.processUser(UserService.java:42)
	javaRe = regexp.MustCompile(`at\s+([\w$]+(?:\.[\w$]+)+)\.([\w$<>]+)\(([\w$]+\.(java|kt)):(\d+)\)`)

	// Generic colon-style: file.ext:N — covers TS, Go, Kotlin, Rust, Ruby, C#, Swift, PHP, etc.
	genericColonRe = regexp.MustCompile(`((?:[\w.\-/]+/)?[\w.\-]+\.(?:ts|tsx|js|jsx|go|rb|cs|rs|php|swift|kt|scala|cpp|cc|c|h|hpp|ex|exs)):(\d+)`)

	// Generic quoted-path style: ["']file.ext["'], line N — covers Python tracebacks.
	genericQuotedRe = regexp.MustCompile(`["']((?:[\w.\-/]+/)?[\w.\-]+\.(?:ts|tsx|js|jsx|py|go|rb|cs|rs|php|swift|kt|scala|cpp|cc|c|h|hpp|ex|exs))["'],?\s+line\s+(\d+)`)

	// Extensions that belong to vendored/third-party directories to skip.
	skipDirs = []string{"node_modules", "vendor", "site-packages", ".venv", "venv", "__pycache__"}
)

// Parse extracts up to 3 unique source file frames from a stack trace message.
// Returns an empty slice when no recognisable frames are found.
func Parse(message string) []Frame {
	var frames []Frame
	seen := map[string]bool{}

	for _, line := range strings.Split(message, "\n") {
		if len(frames) >= 3 {
			break
		}
		line = strings.TrimSpace(line)

		if m := javaRe.FindStringSubmatch(line); m != nil {
			fqClass, ext, lineNum := m[1], m[4], parseInt(m[5])
			addFrame(&frames, seen, jvmToPath(fqClass, ext), lineNum)
			continue
		}

		if m := genericColonRe.FindStringSubmatch(line); m != nil {
			raw, lineNum := m[1], parseInt(m[2])
			if !isVendored(raw) {
				addFrame(&frames, seen, normalizePath(raw), lineNum)
			}
			continue
		}

		if m := genericQuotedRe.FindStringSubmatch(line); m != nil {
			raw, lineNum := m[1], parseInt(m[2])
			if !isVendored(raw) {
				addFrame(&frames, seen, normalizePath(raw), lineNum)
			}
		}
	}
	return frames
}

func addFrame(frames *[]Frame, seen map[string]bool, path string, lineNum int) {
	key := path + ":" + strconv.Itoa(lineNum)
	if seen[key] {
		return
	}
	seen[key] = true
	*frames = append(*frames, Frame{File: path, Line: lineNum})
}

// jvmToPath converts a fully-qualified JVM class name to a Maven/Gradle source path.
func jvmToPath(fqClass, ext string) string {
	dir := "java"
	if ext == "kt" {
		dir = "kotlin"
	}
	return "src/main/" + dir + "/" + strings.ReplaceAll(fqClass, ".", "/") + "." + ext
}

// normalizePath strips leading absolute path components, keeping from the first
// meaningful path segment onward.
func normalizePath(raw string) string {
	if i := strings.Index(raw, "src/"); i >= 0 {
		return raw[i:]
	}
	return strings.TrimLeft(raw, "/")
}

func isVendored(path string) bool {
	for _, dir := range skipDirs {
		if strings.Contains(path, dir) {
			return true
		}
	}
	return false
}

func parseInt(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
