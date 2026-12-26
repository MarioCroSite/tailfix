package ciwatch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/MarioCroSite/tailfix/internal/cilog"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/patch"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/repomap"
	"github.com/MarioCroSite/tailfix/internal/schema"
)

const fixMaxTokens = 16000 // includes the model's thinking

var patchSchema = schema.MustFor[domain.Patch]()

// FixResult is a validated follow-up patch; Files is nil when none was found.
type FixResult struct {
	Files       map[string]string
	Change      string
	Diagnostics []string
}

// Fix asks the LLM for a follow-up patch over the pull request's files and the
// files the failure log names, read from the branch head, validating each
// answer (including the test-file rule) for up to llmAttempts calls.
func Fix(ctx context.Context, llm ports.LLMProvider, host ports.CIHost, ix *repomap.Index, w domain.CIWatch, v Verdict, prFiles []ports.PRFile, llmAttempts int) (FixResult, error) {
	files, err := contextFiles(ctx, host, ix, w.LastSHA, v.Ours, prFiles)
	if err != nil {
		return FixResult{}, err
	}
	if len(files) == 0 {
		return FixResult{Diagnostics: []string{"no editable source files for this failure"}}, nil
	}
	originals := make(map[string]string, len(files))
	for _, f := range files {
		originals[f.Path] = f.Content
	}
	user := "Cause: " + v.Cause + "\n\nFailing checks:" + failuresText(v.Ours) + historyText(w.History) + sourcesText(files)

	var diags []string
	for range llmAttempts {
		req := user
		if len(diags) > 0 {
			req += "\n\nYour previous patch was rejected:\n- " + strings.Join(diags, "\n- ")
		}
		resp, err := llm.Complete(ctx, ports.LLMRequest{System: fixSystem, User: req, Schema: patchSchema, SchemaName: "Patch", MaxTokens: fixMaxTokens})
		if errors.Is(err, ports.ErrOutputTruncated) {
			diags = []string{"response was truncated: return fewer, smaller edits"}
			continue
		}
		if err != nil {
			return FixResult{}, fmt.Errorf("CI fix: %w", err)
		}
		var pt domain.Patch
		if err := resp.Decode(&pt); err != nil {
			diags = []string{"response was not valid JSON for the Patch schema: " + err.Error()}
			continue
		}
		if len(pt.Edits) == 0 {
			diags = []string{"the patch has no edits"}
			continue
		}
		changed, vDiags := patch.Validate(originals, pt.Edits)
		if len(vDiags) > 0 {
			diags = vDiags
			continue
		}
		change := strings.TrimSpace(strings.SplitN(pt.PRTitle, "\n", 2)[0])
		if change == "" {
			change = "updated " + strings.Join(sortedKeys(changed), ", ")
		}
		return FixResult{Files: changed, Change: change}, nil
	}
	return FixResult{Diagnostics: diags}, nil
}

// contextFiles collects the pull request's files plus the files named in the
// failure logs, resolved onto the repository and read at ref, within the size
// budget of one prompt.
func contextFiles(ctx context.Context, host ports.CIHost, ix *repomap.Index, ref string, failures []Failure, prFiles []ports.PRFile) ([]domain.SourceFile, error) {
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		p = patch.NormalizePath(p)
		if p == "" || seen[p] || patch.CheckPath(p) != nil {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}
	for _, f := range prFiles {
		add(f.Path)
	}
	for _, f := range failures {
		for _, mentioned := range cilog.FilesMentioned(f.Excerpt) {
			if resolved, ok := ix.Resolve(mentioned); ok {
				add(resolved)
			}
		}
	}
	var out []domain.SourceFile
	var budget patch.Budget
	for _, p := range paths {
		content, err := host.FetchFileAt(ctx, p, ref)
		if errors.Is(err, ports.ErrFileNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("fetch %s: %w", p, err)
		}
		if !utf8.ValidString(content) || !budget.Take(content) {
			continue
		}
		out = append(out, domain.SourceFile{Path: p, Content: content})
	}
	return out, nil
}

// Suggest asks the LLM what a human should do next after tailfix gives up.
func Suggest(ctx context.Context, llm ports.LLMProvider, w domain.CIWatch, v Verdict) (string, error) {
	failures := append(append([]Failure(nil), v.Ours...), v.NotOurs...)
	resp, err := llm.Complete(ctx, ports.LLMRequest{
		System:     suggestSystem,
		User:       "Cause: " + v.Cause + "\n\nFailing checks:" + failuresText(failures) + historyText(w.History),
		Schema:     suggestSchema,
		SchemaName: "CISuggestion",
		MaxTokens:  suggestMaxTokens,
	})
	if err != nil {
		return "", fmt.Errorf("CI suggestion: %w", err)
	}
	var s suggestion
	if err := resp.Decode(&s); err != nil {
		return "", fmt.Errorf("parse CI suggestion: %w", err)
	}
	return strings.TrimSpace(s.Suggestion), nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
