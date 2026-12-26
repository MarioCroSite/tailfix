package patch

import (
	"go/parser"
	"go/token"
	"path"

	"github.com/MarioCroSite/tailfix/internal/domain"
)

// Validate checks edits against the provided source files and returns the
// changed files only when there are no diagnostics. Checks, in order: every
// path is editable and was provided as context, test files only gain whole
// new lines, every edit applies cleanly,
// something actually changed, and changed Go files still parse.
func Validate(originals map[string]string, edits []domain.FileEdit) (map[string]string, []string) {
	normalized := make([]domain.FileEdit, len(edits))
	var diags []string
	for i, e := range edits {
		e.Path = NormalizePath(e.Path)
		normalized[i] = e
		if err := CheckPath(e.Path); err != nil {
			diags = append(diags, e.Path+": path not allowed: "+err.Error())
			continue
		}
		if _, ok := originals[e.Path]; !ok {
			diags = append(diags, e.Path+": not provided as context (new files are not allowed)")
			continue
		}
		if IsTestFile(e.Path) {
			if d := checkTestEdit(originals[e.Path], e); d != "" {
				diags = append(diags, d)
			}
		}
	}
	if len(diags) > 0 {
		return nil, diags
	}

	files, diags := Apply(originals, normalized)
	if len(diags) > 0 {
		return nil, diags
	}
	if len(files) == 0 {
		return nil, []string{"patch changes nothing"}
	}

	for p, content := range files {
		if path.Ext(p) != ".go" {
			continue
		}
		if _, err := parser.ParseFile(token.NewFileSet(), p, content, parser.AllErrors); err != nil {
			diags = append(diags, p+": go syntax: "+err.Error())
		}
	}
	if len(diags) > 0 {
		return nil, diags
	}
	return files, nil
}
