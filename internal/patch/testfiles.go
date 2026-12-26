package patch

import (
	"path"
	"strings"

	"github.com/MarioCroSite/tailfix/internal/domain"
)

// testDirs mark a path as test code wherever they appear.
var testDirs = []string{"/src/test/", "/test/", "/tests/", "__tests__/", "/androidTest/", "/integrationTest/"}

// testSuffixes and testPrefixes match test file names.
var testSuffixes = []string{
	"Test.java", "Tests.java", "IT.java", "Test.kt", "Tests.kt", "IT.kt",
	".test.ts", ".test.tsx", ".spec.ts", ".spec.tsx", ".test.js", ".test.jsx", ".spec.js", ".spec.jsx",
	".cy.ts", ".cy.tsx", ".cy.js", ".cy.jsx", "/conftest.py",
	"_test.py", "_test.go",
}

// disablingConstructs switch tests off, skip them, or focus other tests so
// existing ones stop running; they may never be added to a test file.
var disablingConstructs = []string{
	"@Disabled", "@Ignore", "@Ignored", "@EnabledIf", "@DisabledIf",
	".skip(", "xit(", "xtest(", "xdescribe(", ".only(", "fit(", "fdescribe(",
	"t.Skip", "TestMain", "os.Exit",
	"pytest.mark.skip", "unittest.skip", "pytest.mark.xfail", "importorskip",
	"assumeTrue(false", "assumeFalse(true", "Assume.", "Assumptions.assume",
}

// commentTokens open or close comments and multi-line strings; an addition
// must contain each pair balanced, so it cannot swallow existing code.
var commentTokens = [][2]string{{"/*", "*/"}}

var quoteTokens = []string{`"""`, "'''", "`"}

// IsTestFile reports whether path holds test code, which tailfix may extend
// but never change.
func IsTestFile(p string) bool {
	slashed := "/" + strings.TrimPrefix(p, "/")
	for _, d := range testDirs {
		if strings.Contains(slashed, d) {
			return true
		}
	}
	name := path.Base(p)
	if strings.HasPrefix(name, "test_") && strings.HasSuffix(name, ".py") {
		return true
	}
	for _, s := range testSuffixes {
		if strings.HasSuffix("/"+name, s) {
			return true
		}
	}
	return false
}

// checkTestEdit allows only whole new lines inserted before or after text
// that itself spans whole lines of content, so no existing test code is
// changed, wrapped, commented out or bypassed.
func checkTestEdit(content string, e domain.FileEdit) string {
	notWhole := e.Path + ": existing test code must not change (only whole-line insertions are allowed)"
	idx := strings.Index(content, e.OldText)
	if idx < 0 || e.OldText == "" {
		return notWhole // Apply reports the precise reason
	}
	end := idx + len(e.OldText)
	startsLine := idx == 0 || content[idx-1] == '\n'
	endsLine := end == len(content) || content[end] == '\n'
	if !startsLine || !endsLine {
		return notWhole
	}
	var added string
	switch {
	case strings.HasPrefix(e.NewText, e.OldText) && strings.HasPrefix(e.NewText[len(e.OldText):], "\n"):
		added = e.NewText[len(e.OldText):]
	case strings.HasSuffix(e.NewText, e.OldText) && strings.HasSuffix(e.NewText[:len(e.NewText)-len(e.OldText)], "\n"):
		added = e.NewText[:len(e.NewText)-len(e.OldText)]
	default:
		return notWhole
	}
	for _, c := range disablingConstructs {
		if strings.Contains(added, c) {
			return e.Path + ": added test code disables tests (" + c + ")"
		}
	}
	for line := range strings.SplitSeq(added, "\n") {
		if t := strings.TrimSpace(line); t == "return" || t == "return;" {
			return e.Path + ": added test code would end a test early (bare return)"
		}
	}
	for _, pair := range commentTokens {
		if strings.Count(added, pair[0]) != strings.Count(added, pair[1]) {
			return e.Path + ": added test code opens or closes a comment around existing code"
		}
	}
	for _, q := range quoteTokens {
		if strings.Count(added, q)%2 != 0 {
			return e.Path + ": added test code opens or closes a multi-line string or comment around existing code"
		}
	}
	return ""
}
