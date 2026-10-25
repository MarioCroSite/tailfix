// Package patch applies and validates LLM-proposed search/replace edits
// against source files fetched from the target repository.
package patch

import (
	"errors"
	"path"
	"strings"
)

// editableExts lists the source-file extensions tailfix may modify. Build,
// dependency, CI and config files are deliberately absent: tailfix fixes the
// current code, it never changes dependencies or project configuration.
var editableExts = map[string]bool{
	".java": true, ".kt": true,
	".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".py": true,
	".go": true,
}

// forbiddenDirs are never editable, even for allowed extensions.
var forbiddenDirs = []string{".github", ".git"}

// NormalizePath trims surrounding spaces and a leading "./".
func NormalizePath(p string) string {
	return strings.TrimPrefix(strings.TrimSpace(p), "./")
}

// CheckPath returns nil only for a relative source-file path that tailfix is
// allowed to edit.
func CheckPath(p string) error {
	if p == "" {
		return errors.New("empty path")
	}
	if strings.HasPrefix(p, "/") {
		return errors.New("absolute path")
	}
	segments := strings.Split(p, "/")
	for _, seg := range segments {
		switch seg {
		case "..":
			return errors.New("path traversal")
		case "", ".":
			return errors.New("non-canonical path")
		}
	}
	for _, dir := range forbiddenDirs {
		if segments[0] == dir {
			return errors.New("forbidden directory " + dir)
		}
	}
	if !editableExts[path.Ext(p)] {
		return errors.New("only source files may be edited")
	}
	return nil
}
