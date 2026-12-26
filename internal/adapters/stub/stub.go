// Package stub holds adapters without outside effects, for trying tailfix without keys.
package stub

import (
	"context"
	"strings"

	"github.com/MarioCroSite/tailfix/internal/ports"
)

// Stub is an LLM that returns fixed answers (llm.kind: stub).
type Stub struct{}

// New returns a Stub.
func New() *Stub { return &Stub{} }

// Complete returns the canned answer for the stage named in the system prompt.
func (s *Stub) Complete(_ context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	sys := strings.ToLower(req.System)
	switch {
	case strings.Contains(sys, "triage"):
		return ports.LLMResponse{Content: `{"actionable":true,"severity":"high","summary":"Stub: high error rate detected in service"}`}, nil
	case strings.Contains(sys, "analysis"):
		return ports.LLMResponse{Content: `{"root_cause":"Stub: missing null check","affected_files":["src/UserService.java"],"plan":"Add null check and fallback handler in getUserById()"}`}, nil
	default:
		return ports.LLMResponse{Content: `{"edits":[{"path":"src/UserService.java","old_text":"return repo.findById(id);","new_text":"if (id == null) return null;\n  return repo.findById(id);"}],"pr_title":"fix: add null check in UserService","pr_body":"Stub-generated patch. Review before merging."}`}, nil
	}
}
