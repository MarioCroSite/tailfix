package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"tailfix/internal/domain"
	"tailfix/internal/resilience"
)

// Config holds GitHub connection settings for a single repository.
type Config struct {
	Token      string
	Owner      string
	Repo       string
	BaseBranch string
}

// PROpener opens draft PRs and fetches source files from a GitHub repository.
// It implements both ports.PRTarget and ports.FileFetcher.
type PROpener struct {
	cfg           Config
	baseURL       string
	client        *http.Client
	fetchExecutor *resilience.Executor[string]
	prExecutor    *resilience.Executor[string]
}

func New(cfg Config) (*PROpener, error) {
	if cfg.Token == "" {
		return nil, fmt.Errorf("TAILFIX_GITHUB_TOKEN is required")
	}
	if cfg.Owner == "" || cfg.Repo == "" {
		return nil, fmt.Errorf("scm.owner and scm.repo are required")
	}
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	return &PROpener{
		cfg:     cfg,
		baseURL: "https://api.github.com",
		client:  &http.Client{Timeout: 30 * time.Second},
	}, nil
}

// NewWithBaseURL creates a PROpener pointing at a custom base URL (for tests).
func NewWithBaseURL(cfg Config, baseURL string) *PROpener {
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	return &PROpener{
		cfg:     cfg,
		baseURL: baseURL,
		client:  &http.Client{Timeout: 30 * time.Second},
	}
}

// WithResilience configures the resilience stack for this opener.
// Two executors are built (one for FetchFile, one for OpenDraftPR) so each
// maintains independent circuit-breaker and rate-limiter state.
func (o *PROpener) WithResilience(cfg resilience.Config) *PROpener {
	o.fetchExecutor = resilience.NewExecutor[string](cfg)
	o.prExecutor = resilience.NewExecutor[string](cfg)
	return o
}

// OpenDraftPR wraps doOpenDraftPR with the configured resilience policies.
func (o *PROpener) OpenDraftPR(ctx context.Context, patch domain.Patch) (string, error) {
	if o.prExecutor != nil {
		return o.prExecutor.Execute(ctx, func(ctx context.Context) (string, error) {
			return o.doOpenDraftPR(ctx, patch)
		})
	}
	return o.doOpenDraftPR(ctx, patch)
}

func (o *PROpener) doOpenDraftPR(ctx context.Context, patch domain.Patch) (string, error) {
	baseSHA, err := o.getBranchSHA(ctx, o.cfg.BaseBranch)
	if err != nil {
		return "", fmt.Errorf("get base SHA: %w", err)
	}

	branch := fmt.Sprintf("tailfix/patch-%d", time.Now().UnixMilli())
	if err := o.createBranch(ctx, branch, baseSHA); err != nil {
		return "", fmt.Errorf("create branch: %w", err)
	}

	for path, content := range patch.Files {
		if err := o.upsertFile(ctx, branch, path, content, patch.PRTitle); err != nil {
			return "", fmt.Errorf("upsert %s: %w", path, err)
		}
	}

	prURL, err := o.createPR(ctx, patch, branch)
	if err != nil {
		return "", fmt.Errorf("create PR: %w", err)
	}
	return prURL, nil
}

func (o *PROpener) getBranchSHA(ctx context.Context, branch string) (string, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/git/refs/heads/%s", o.baseURL, o.cfg.Owner, o.cfg.Repo, branch)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	o.setHeaders(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("get ref returned %d", resp.StatusCode)
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ref); err != nil {
		return "", err
	}
	return ref.Object.SHA, nil
}

func (o *PROpener) createBranch(ctx context.Context, branch, sha string) error {
	body, err := json.Marshal(map[string]string{"ref": "refs/heads/" + branch, "sha": sha})
	if err != nil {
		return fmt.Errorf("marshal create-branch request: %w", err)
	}
	url := fmt.Sprintf("%s/repos/%s/%s/git/refs", o.baseURL, o.cfg.Owner, o.cfg.Repo)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	o.setHeaders(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("create branch returned %d", resp.StatusCode)
	}
	return nil
}

func (o *PROpener) upsertFile(ctx context.Context, branch, path, content, commitMsg string) error {
	body, err := json.Marshal(map[string]string{
		"message": commitMsg,
		"content": base64.StdEncoding.EncodeToString([]byte(content)),
		"branch":  branch,
	})
	if err != nil {
		return fmt.Errorf("marshal upsert-file request: %w", err)
	}
	url := fmt.Sprintf("%s/repos/%s/%s/contents/%s", o.baseURL, o.cfg.Owner, o.cfg.Repo, path)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(body))
	o.setHeaders(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upsert file returned %d", resp.StatusCode)
	}
	return nil
}

func (o *PROpener) createPR(ctx context.Context, patch domain.Patch, branch string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"title": patch.PRTitle,
		"body":  patch.PRBody,
		"head":  branch,
		"base":  o.cfg.BaseBranch,
		"draft": true,
	})
	if err != nil {
		return "", fmt.Errorf("marshal create-pr request: %w", err)
	}
	url := fmt.Sprintf("%s/repos/%s/%s/pulls", o.baseURL, o.cfg.Owner, o.cfg.Repo)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	o.setHeaders(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("create PR returned %d", resp.StatusCode)
	}
	var pr struct {
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return "", err
	}
	return pr.HTMLURL, nil
}

func (o *PROpener) setHeaders(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+o.cfg.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
}

// FetchFile wraps doFetchFile with the configured resilience policies.
func (o *PROpener) FetchFile(ctx context.Context, path string) (string, error) {
	if o.fetchExecutor != nil {
		return o.fetchExecutor.Execute(ctx, func(ctx context.Context) (string, error) {
			return o.doFetchFile(ctx, path)
		})
	}
	return o.doFetchFile(ctx, path)
}

func (o *PROpener) doFetchFile(ctx context.Context, path string) (string, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s",
		o.baseURL, o.cfg.Owner, o.cfg.Repo, path, o.cfg.BaseBranch)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	o.setHeaders(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch file returned %d", resp.StatusCode)
	}
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&file); err != nil {
		return "", err
	}
	if file.Encoding != "base64" {
		return "", fmt.Errorf("unexpected encoding %q", file.Encoding)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return "", fmt.Errorf("decode file content: %w", err)
	}
	return string(decoded), nil
}
