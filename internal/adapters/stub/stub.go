package stub

import (
	"context"
	"strings"

	"tailfix/internal/ports"
)

type Stub struct{}

func New() *Stub { return &Stub{} }

func (s *Stub) Complete(_ context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	sys := strings.ToLower(req.System)
	switch {
	case strings.Contains(sys, "triage"):
		return ports.LLMResponse{Content: `{"actionable":true,"severity":"high","summary":"Stub: high error rate detected in service"}`}, nil
	case strings.Contains(sys, "analysis"):
		return ports.LLMResponse{Content: `{"root_cause":"Stub: missing null check","affected_files":["src/UserService.java"],"plan":"Add null check and fallback handler in getUserById()"}`}, nil
	default:
		return ports.LLMResponse{Content: `{"files":{"src/UserService.java":"// stub patch: added null check\npublic User getUserById(String id) {\n  if (id == null) return null;\n  return repo.findById(id);\n}"},"pr_title":"fix: add null check in UserService","pr_body":"Stub-generated patch. Review before merging."}`}, nil
	}
}
