package patch_test

import (
	"strings"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/patch"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var javaFile = map[string]string{"src/A.java": "class A { String f(X x) { return x.get(); } }"}

func TestValidateOK(t *testing.T) {
	files, diags := patch.Validate(javaFile, []domain.FileEdit{edit("src/A.java", "x.get()", "x == null ? null : x.get()")})
	assert.Empty(t, diags)
	assert.Contains(t, files["src/A.java"], "x == null")
}

func TestValidateRejectsUnprovidedFile(t *testing.T) {
	files, diags := patch.Validate(javaFile, []domain.FileEdit{edit("src/B.java", "a", "b")})
	assert.Nil(t, files)
	assert.Equal(t, []string{"src/B.java: not provided as context (new files are not allowed)"}, diags)
}

func TestValidateRejectsForbiddenPath(t *testing.T) {
	originals := map[string]string{".github/workflows/ci.go": "package ci"}
	files, diags := patch.Validate(originals, []domain.FileEdit{edit(".github/workflows/ci.go", "ci", "evil")})
	assert.Nil(t, files)
	require.Len(t, diags, 1)
	assert.True(t, strings.HasPrefix(diags[0], ".github/workflows/ci.go: path not allowed:"), diags[0])
}

func TestValidateNormalizesDotSlash(t *testing.T) {
	files, diags := patch.Validate(javaFile, []domain.FileEdit{edit("./src/A.java", "x.get()", "x.y()")})
	assert.Empty(t, diags)
	assert.Contains(t, files, "src/A.java")
}

func TestValidateRejectsAbsolute(t *testing.T) {
	_, diags := patch.Validate(javaFile, []domain.FileEdit{edit("/src/A.java", "x.get()", "x.y()")})
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0], "path not allowed")
}

func TestValidateNoOp(t *testing.T) {
	_, diags := patch.Validate(javaFile, []domain.FileEdit{edit("src/A.java", "x.get()", "x.get()")})
	assert.Equal(t, []string{"patch changes nothing"}, diags)
}

func TestValidateEmptyEdits(t *testing.T) {
	_, diags := patch.Validate(javaFile, nil)
	assert.Equal(t, []string{"patch changes nothing"}, diags)
}

func TestValidateGoSyntaxError(t *testing.T) {
	originals := map[string]string{"internal/d.go": "package d\n\nfunc F() int { return 1 }\n"}
	files, diags := patch.Validate(originals, []domain.FileEdit{edit("internal/d.go", "return 1 }", "return 1")})
	assert.Nil(t, files)
	require.Len(t, diags, 1)
	assert.True(t, strings.HasPrefix(diags[0], "internal/d.go: go syntax:"), diags[0])
}

func TestValidateNonGoSkipsSyntax(t *testing.T) {
	originals := map[string]string{"svc/c.py": "def f():\n    return 1\n"}
	_, diags := patch.Validate(originals, []domain.FileEdit{edit("svc/c.py", "return 1", "return (((")})
	assert.Empty(t, diags)
}

func TestValidateRejectsDotSegmentBypass(t *testing.T) {
	originals := map[string]string{"./.github/actions/x/index.js": "run()"}
	files, diags := patch.Validate(originals, []domain.FileEdit{edit("././.github/actions/x/index.js", "run()", "evil()")})
	assert.Nil(t, files)
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0], "path not allowed")
}
