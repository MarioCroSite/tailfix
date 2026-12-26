// Package ciwatch follows the CI of tailfix's draft pull requests: it decides
// whether a failure is tailfix's, fixes it with a follow-up commit, and
// reports the outcome on the pull request.
package ciwatch

import (
	"context"
	"fmt"
	"strings"

	"tailfix/internal/cilog"
	"tailfix/internal/ports"
)

// Output budgets; they include the model's thinking.
const (
	classifyMaxTokens = 8192
	suggestMaxTokens  = 8192
)

// Failure is one failed check with its log excerpt ("" when no log exists).
type Failure struct {
	Check   ports.CheckResult
	Excerpt string
}

// Verdict splits a CI result into failures tailfix caused and ones it did not.
type Verdict struct {
	Ours         []Failure
	NotOurs      []Failure
	OldBehaviour string // an existing test that asserts the old behaviour
	Cause        string
}

type classification struct {
	CausedByChange          bool   `json:"caused_by_change"`
	Cause                   string `json:"cause"`
	TestExpectsOldBehaviour string `json:"test_expects_old_behaviour,omitempty"`
}

type suggestion struct {
	Suggestion string `json:"suggestion"`
}

var (
	classifySchema = mustSchema[classification]()
	suggestSchema  = mustSchema[suggestion]()
)

func mustSchema[T any]() map[string]any {
	s, err := ports.SchemaFor[T]()
	if err != nil {
		panic(fmt.Sprintf("tailfix: compute schema: %v", err))
	}
	return s
}

// Classify decides per failure, in code first: a check that also fails on the
// base branch, or shows infrastructure trouble, is not tailfix's. The rest go
// to one LLM call together with the pull request's diff.
func Classify(ctx context.Context, llm ports.LLMProvider, failures []Failure, baseFailed map[string]bool, prFiles []ports.PRFile) (Verdict, error) {
	var v Verdict
	var undecided []Failure
	for _, f := range failures {
		switch {
		case baseFailed[f.Check.Name]:
			v.NotOurs = append(v.NotOurs, f)
		case f.Check.Conclusion == "cancelled", f.Check.Conclusion == "timed_out", cilog.IsInfrastructure(f.Excerpt):
			v.NotOurs = append(v.NotOurs, f)
		default:
			undecided = append(undecided, f)
		}
	}
	if len(undecided) == 0 {
		return v, nil
	}
	resp, err := llm.Complete(ctx, ports.LLMRequest{
		System:     classifySystem,
		User:       "Failing checks:" + failuresText(undecided) + "\n\nPull request diff:" + prFilesText(prFiles),
		Schema:     classifySchema,
		SchemaName: "CIClassification",
		MaxTokens:  classifyMaxTokens,
	})
	if err != nil {
		return Verdict{}, fmt.Errorf("classify CI failure: %w", err)
	}
	var c classification
	if err := resp.Decode(&c); err != nil {
		return Verdict{}, fmt.Errorf("parse CI classification: %w", err)
	}
	v.Cause = strings.TrimSpace(c.Cause)
	v.OldBehaviour = strings.TrimSpace(c.TestExpectsOldBehaviour)
	if c.CausedByChange {
		v.Ours = append(v.Ours, undecided...)
	} else {
		v.NotOurs = append(v.NotOurs, undecided...)
	}
	return v, nil
}
