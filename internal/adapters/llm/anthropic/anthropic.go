// Package anthropic asks Claude through the Anthropic Messages API.
package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/resilience"
)

var _ ports.LLMProvider = (*Provider)(nil)

const (
	defaultModel     = "claude-opus-5-5"
	defaultBaseURL   = "https://api.anthropic.com"
	defaultTimeout   = 5 * time.Minute
	defaultMaxTokens = 1024
	anthropicVersion = "2023-06-01"
	stopMaxTokens    = "max_tokens"
	stopRefusal      = "refusal"
)

// Config holds Anthropic connection settings. Empty fields fall back to defaults.
type Config struct {
	APIKey  string
	Model   string
	BaseURL string
	Timeout time.Duration
}

// Provider implements ports.LLMProvider.
type Provider struct {
	apiKey   string
	model    string
	baseURL  string
	client   *http.Client
	executor *resilience.Executor[ports.LLMResponse]
}

// New returns a provider; an API key is required.
func New(cfg Config) (*Provider, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("TAILFIX_ANTHROPIC_API_KEY is required")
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
// and rate limiter retain their state. Timed-out calls are not retried: they
// take minutes and may have been billed.
func (p *Provider) WithResilience(cfg resilience.Config) *Provider {
	cfg.Retry.SkipTimeouts = true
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

// doComplete requests structured output through output_config.format: Claude 5.5
// and later reject a forced tool_choice, and every model supports JSON outputs.
func (p *Provider) doComplete(ctx context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	body := messagesRequest{
		Model:     p.model,
		MaxTokens: maxTokens(req),
		System:    req.System,
		Messages:  []message{{Role: "user", Content: req.User}},
	}
	if req.Schema != nil {
		body.OutputConfig = &outputConfig{Format: outputFormat{Type: "json_schema", Schema: req.Schema}}
	}
	resp, err := p.do(ctx, body)
	if err != nil {
		return ports.LLMResponse{}, err
	}
	defer resp.Body.Close()

	var mr messagesResponse
	if err := json.NewDecoder(resp.Body).Decode(&mr); err != nil {
		return ports.LLMResponse{}, fmt.Errorf("decode response: %w", err)
	}
	switch mr.StopReason {
	case stopMaxTokens:
		return ports.LLMResponse{}, ports.ErrOutputTruncated
	case stopRefusal:
		return ports.LLMResponse{}, errors.New("anthropic: the model refused the request")
	}
	// Thinking blocks may precede the answer.
	for _, block := range mr.Content {
		if block.Type == "text" {
			return ports.LLMResponse{Content: block.Text}, nil
		}
	}
	return ports.LLMResponse{}, errors.New("empty response from anthropic: no text block")
}

// --- request/response types ---

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type outputFormat struct {
	Type   string         `json:"type"`
	Schema map[string]any `json:"schema"`
}

type outputConfig struct {
	Format outputFormat `json:"format"`
}

type messagesRequest struct {
	Model        string        `json:"model"`
	MaxTokens    int           `json:"max_tokens"`
	System       string        `json:"system,omitempty"`
	Messages     []message     `json:"messages"`
	OutputConfig *outputConfig `json:"output_config,omitempty"`
}

type messagesResponse struct {
	StopReason string `json:"stop_reason"`
	Content    []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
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
		return nil, fmt.Errorf("anthropic request: %w", resilience.MarkOutage(err))
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, resilience.NewHTTPError("anthropic", resp)
	}
	return resp, nil
}

func maxTokens(req ports.LLMRequest) int {
	if req.MaxTokens > 0 {
		return req.MaxTokens
	}
	return defaultMaxTokens
}
