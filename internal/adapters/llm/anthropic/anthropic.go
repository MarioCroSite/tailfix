package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"tailfix/internal/ports"
	"tailfix/internal/resilience"
)

const (
	defaultModel     = "claude-opus-5-5"
	defaultBaseURL   = "https://api.anthropic.com"
	defaultTimeout   = 2 * time.Minute
	defaultMaxTokens = 1024
	anthropicVersion = "2023-06-01"
	stopMaxTokens    = "max_tokens"
)

// Config holds Anthropic connection settings. Empty fields fall back to defaults.
type Config struct {
	APIKey  string
	Model   string
	BaseURL string
	Timeout time.Duration
}

type Provider struct {
	apiKey   string
	model    string
	baseURL  string
	client   *http.Client
	executor *resilience.Executor[ports.LLMResponse]
}

func New(cfg Config) (*Provider, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("TAILFIX_ANTHROPIC_API_KEY is required")
	}
	if cfg.Model == "" {
		cfg.Model = defaultModel
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = defaultBaseURL
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	return &Provider{
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		baseURL: cfg.BaseURL,
		client:  &http.Client{Timeout: cfg.Timeout},
	}, nil
}

// WithResilience configures the resilience stack for this provider.
// The executor is built once and reused across calls so that the circuit breaker
// and rate limiter retain their state.
func (p *Provider) WithResilience(cfg resilience.Config) *Provider {
	p.executor = resilience.NewExecutor[ports.LLMResponse](cfg)
	return p
}

// Complete wraps doComplete with the configured resilience policies.
func (p *Provider) Complete(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	if p.executor != nil {
		return p.executor.Execute(ctx, func(ctx context.Context) (ports.LLMResponse, error) {
			return p.doComplete(ctx, req)
		})
	}
	return p.doComplete(ctx, req)
}

func (p *Provider) doComplete(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	if req.Schema != nil {
		return p.doCompleteStructured(ctx, req)
	}
	return p.doCompletePlain(ctx, req)
}

// --- request/response types ---

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type plainRequest struct {
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"`
	System    string    `json:"system"`
	Messages  []message `json:"messages"`
}

type plainResponse struct {
	StopReason string `json:"stop_reason"`
	Content    []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

type toolChoice struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type structuredRequest struct {
	Model      string      `json:"model"`
	MaxTokens  int         `json:"max_tokens"`
	System     string      `json:"system"`
	Messages   []message   `json:"messages"`
	Tools      []toolDef   `json:"tools,omitempty"`
	ToolChoice *toolChoice `json:"tool_choice,omitempty"`
}

type structuredResponse struct {
	StopReason string            `json:"stop_reason"`
	Content    []json.RawMessage `json:"content"`
}

type toolUseBlock struct {
	Type  string         `json:"type"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

// do executes a POST to /v1/messages, checks the status, and returns the open response body.
// Callers must close resp.Body.
func (p *Provider) do(ctx context.Context, body any) (*http.Response, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(buf))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("x-api-key", p.apiKey)
	req.Header.Set("anthropic-version", anthropicVersion)
	req.Header.Set("content-type", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("anthropic request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &resilience.HTTPError{Op: "anthropic", StatusCode: resp.StatusCode}
	}
	return resp, nil
}

func (p *Provider) doCompletePlain(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	resp, err := p.do(ctx, plainRequest{
		Model:     p.model,
		MaxTokens: maxTokens(req),
		System:    req.System,
		Messages:  []message{{Role: "user", Content: req.User}},
	})
	if err != nil {
		return ports.LLMResponse{}, err
	}
	defer resp.Body.Close()

	var mr plainResponse
	if err := json.NewDecoder(resp.Body).Decode(&mr); err != nil {
		return ports.LLMResponse{}, fmt.Errorf("decode response: %w", err)
	}
	if mr.StopReason == stopMaxTokens {
		return ports.LLMResponse{}, ports.ErrOutputTruncated
	}
	if len(mr.Content) == 0 {
		return ports.LLMResponse{}, fmt.Errorf("empty response from anthropic")
	}
	return ports.LLMResponse{Content: mr.Content[0].Text}, nil
}

func (p *Provider) doCompleteStructured(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	name := req.SchemaName
	if name == "" {
		name = "output"
	}
	resp, err := p.do(ctx, structuredRequest{
		Model:      p.model,
		MaxTokens:  maxTokens(req),
		System:     req.System,
		Messages:   []message{{Role: "user", Content: req.User}},
		Tools:      []toolDef{{Name: name, Description: "Structured output", InputSchema: req.Schema}},
		ToolChoice: &toolChoice{Type: "tool", Name: name},
	})
	if err != nil {
		return ports.LLMResponse{}, err
	}
	defer resp.Body.Close()

	var mr structuredResponse
	if err := json.NewDecoder(resp.Body).Decode(&mr); err != nil {
		return ports.LLMResponse{}, fmt.Errorf("decode response: %w", err)
	}
	if mr.StopReason == stopMaxTokens {
		return ports.LLMResponse{}, ports.ErrOutputTruncated
	}
	for _, raw := range mr.Content {
		var block toolUseBlock
		if err := json.Unmarshal(raw, &block); err != nil {
			continue
		}
		if block.Type == "tool_use" {
			b, err := json.Marshal(block.Input)
			if err != nil {
				return ports.LLMResponse{}, fmt.Errorf("marshal tool input: %w", err)
			}
			return ports.LLMResponse{Content: string(b)}, nil
		}
	}
	return ports.LLMResponse{}, fmt.Errorf("no tool_use block in anthropic response")
}

func maxTokens(req ports.LLMRequest) int {
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	return defaultMaxTokens
}
