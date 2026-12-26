package patch

import (
	"fmt"
	"maps"
	"strings"

	"github.com/MarioCroSite/tailfix/internal/domain"
)

// Apply applies edits in order, each against the result of the previous ones,
// and returns the full new content of every file that changed. Edits for paths
// missing from originals are reported as not found.
func Apply(originals map[string]string, edits []domain.FileEdit) (map[string]string, []string) {
	current := make(map[string]string, len(originals))
	maps.Copy(current, originals)

	var diags []string
	for _, e := range edits {
		content, ok := current[e.Path]
		if !ok {
			diags = append(diags, e.Path+": old_text not found")
			continue
		}
		updated, diag := applyOne(content, e)
		if diag != "" {
			diags = append(diags, e.Path+": "+diag)
			continue
		}
		current[e.Path] = updated
	}

	changed := make(map[string]string)
	for p, c := range current {
		if c != originals[p] {
			changed[p] = c
		}
	}
	return changed, diags
}

func applyOne(content string, e domain.FileEdit) (string, string) {
	if e.OldText == "" {
		return "", "old_text is empty"
	}
	oldText, newText := e.OldText, e.NewText
	// Models usually emit LF; keep CRLF files consistently CRLF.
	if strings.Contains(content, "\r\n") {
		oldText, newText = toCRLF(oldText), toCRLF(newText)
	}
	n := strings.Count(content, oldText)
	switch {
	case n == 0:
		return "", "old_text not found"
	case n > 1:
		return "", fmt.Sprintf("old_text is ambiguous (%d matches)", n)
	}
	return strings.Replace(content, oldText, newText, 1), ""
}

func toCRLF(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}
