package ports

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// ErrOutputTruncated is returned when the model stopped because it hit the
// max_tokens limit. A truncated response must never be treated as valid output.
var ErrOutputTruncated = errors.New("llm output truncated (max_tokens)")

type LLMRequest struct {
	System     string
	User       string
	Schema     map[string]any
	SchemaName string
	MaxTokens  int // 0 = provider default
}

type LLMResponse struct {
	Content string
}

// Decode unmarshals Content into v.
// It strips optional ```json ... ``` markdown fences before unmarshaling.
func (r LLMResponse) Decode(v any) error {
	return json.Unmarshal([]byte(extractJSONContent(r.Content)), v)
}

func extractJSONContent(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if idx := strings.Index(s, "\n"); idx != -1 {
		s = s[idx+1:]
	}
	if idx := strings.LastIndex(s, "```"); idx != -1 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

type LLMProvider interface {
	Complete(ctx context.Context, req LLMRequest) (LLMResponse, error)
}
