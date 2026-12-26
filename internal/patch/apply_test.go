package patch_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/patch"

	"github.com/stretchr/testify/assert"
)

func edit(path, oldText, newText string) domain.FileEdit {
	return domain.FileEdit{Path: path, OldText: oldText, NewText: newText}
}

func TestApplySingleEdit(t *testing.T) {
	files, diags := patch.Apply(
		map[string]string{"src/A.java": "return x.get();"},
		[]domain.FileEdit{edit("src/A.java", "x.get()", "x == null ? null : x.get()")},
	)
	assert.Empty(t, diags)
	assert.Equal(t, map[string]string{"src/A.java": "return x == null ? null : x.get();"}, files)
}

func TestApplyOldTextNotFound(t *testing.T) {
	_, diags := patch.Apply(map[string]string{"a.go": "abc"}, []domain.FileEdit{edit("a.go", "zzz", "y")})
	assert.Equal(t, []string{"a.go: old_text not found"}, diags)
}

func TestApplyAmbiguous(t *testing.T) {
	_, diags := patch.Apply(map[string]string{"a.go": "x x"}, []domain.FileEdit{edit("a.go", "x", "y")})
	assert.Equal(t, []string{"a.go: old_text is ambiguous (2 matches)"}, diags)
}

func TestApplyEmptyOldText(t *testing.T) {
	_, diags := patch.Apply(map[string]string{"a.go": "x"}, []domain.FileEdit{edit("a.go", "", "y")})
	assert.Equal(t, []string{"a.go: old_text is empty"}, diags)
}

func TestApplyChainedEdits(t *testing.T) {
	files, diags := patch.Apply(
		map[string]string{"a.py": "one"},
		[]domain.FileEdit{edit("a.py", "one", "two"), edit("a.py", "two", "three")},
	)
	assert.Empty(t, diags)
	assert.Equal(t, "three", files["a.py"])
}

func TestApplyReturnsOnlyChangedFiles(t *testing.T) {
	files, diags := patch.Apply(
		map[string]string{"a.py": "one", "b.py": "untouched"},
		[]domain.FileEdit{edit("a.py", "one", "two")},
	)
	assert.Empty(t, diags)
	assert.Equal(t, map[string]string{"a.py": "two"}, files)
}

func TestApplyCRLF(t *testing.T) {
	files, diags := patch.Apply(
		map[string]string{"a.ts": "a\r\nb\r\nc\r\n"},
		[]domain.FileEdit{edit("a.ts", "a\nb", "a\nB")},
	)
	assert.Empty(t, diags)
	assert.Equal(t, "a\r\nB\r\nc\r\n", files["a.ts"])
}

func TestApplyCRLFSingleLineOldTextMultiLineNewText(t *testing.T) {
	files, diags := patch.Apply(
		map[string]string{"a.ts": "a\r\nb\r\n"},
		[]domain.FileEdit{edit("a.ts", "b", "b\nc")},
	)
	assert.Empty(t, diags)
	assert.Equal(t, "a\r\nb\r\nc\r\n", files["a.ts"])
}
