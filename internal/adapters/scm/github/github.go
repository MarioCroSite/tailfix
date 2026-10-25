package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"tailfix/internal/domain"
	"tailfix/internal/ports"
	"tailfix/internal/resilience"
)

// Config holds GitHub connection settings for a single repository.
type Config struct {
	Token      string
	Owner      string
	Repo       string
	BaseBranch string
	BaseURL    string // empty = https://api.github.com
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
	baseURL := strings.TrimSuffix(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	return &PROpener{
		cfg:     cfg,
		baseURL: baseURL,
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
func (o *PROpener) OpenDraftPR(ctx context.Context, cs domain.ChangeSet) (string, error) {
	if o.prExecutor != nil {
		return o.prExecutor.Execute(ctx, func(ctx context.Context) (string, error) {
			return o.doOpenDraftPR(ctx, cs)
		})
	}
	return o.doOpenDraftPR(ctx, cs)
}

// doOpenDraftPR commits all files as one commit via the Git Data API and opens
// a draft PR. The branch name is derived from the incident and the content, so
// a retried call reuses the branch and returns the PR it already opened.
func (o *PROpener) doOpenDraftPR(ctx context.Context, cs domain.ChangeSet) (string, error) {
	for p, content := range cs.Files {
		// Content is sent inline as JSON, which would replace invalid bytes with U+FFFD.
		if !utf8.ValidString(content) {
			return "", fmt.Errorf("github: %s is not valid UTF-8", p)
		}
	}
	branch := branchName(cs)

	if prURL, err := o.findOpenPR(ctx, branch); err != nil || prURL != "" {
		return prURL, err
	}

	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if _, err := o.doJSON(ctx, "get base ref", http.MethodGet, o.repoURL("git", "ref", "heads", o.cfg.BaseBranch), nil, &ref, http.StatusOK); err != nil {
		return "", err
	}
	baseSHA := ref.Object.SHA

	var baseCommit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if _, err := o.doJSON(ctx, "get base commit", http.MethodGet, o.repoURL("git", "commits", baseSHA), nil, &baseCommit, http.StatusOK); err != nil {
		return "", err
	}

	paths := sortedPaths(cs.Files)
	entries := make([]map[string]string, 0, len(paths))
	for _, p := range paths {
		entries = append(entries, map[string]string{"path": p, "mode": "100644", "type": "blob", "content": cs.Files[p]})
	}
	var tree struct {
		SHA string `json:"sha"`
	}
	if _, err := o.doJSON(ctx, "create tree", http.MethodPost, o.repoURL("git", "trees"),
		map[string]any{"base_tree": baseCommit.Tree.SHA, "tree": entries}, &tree, http.StatusCreated); err != nil {
		return "", err
	}

	var commit struct {
		SHA string `json:"sha"`
	}
	if _, err := o.doJSON(ctx, "create commit", http.MethodPost, o.repoURL("git", "commits"),
		map[string]any{"message": cs.PRTitle, "tree": tree.SHA, "parents": []string{baseSHA}}, &commit, http.StatusCreated); err != nil {
		return "", err
	}

	// 422 means the branch exists already — same name means same content, from an earlier attempt.
	if _, err := o.doJSON(ctx, "create ref", http.MethodPost, o.repoURL("git", "refs"),
		map[string]string{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil, http.StatusCreated, http.StatusUnprocessableEntity); err != nil {
		return "", err
	}

	var pr struct {
		HTMLURL string `json:"html_url"`
	}
	status, err := o.doJSON(ctx, "create PR", http.MethodPost, o.repoURL("pulls"), map[string]any{
		"title": cs.PRTitle,
		"body":  cs.PRBody,
		"head":  branch,
		"base":  o.cfg.BaseBranch,
		"draft": true,
	}, &pr, http.StatusCreated, http.StatusUnprocessableEntity)
	if err != nil {
		return "", err
	}
	if status == http.StatusUnprocessableEntity {
		prURL, findErr := o.findOpenPR(ctx, branch)
		if findErr != nil {
			return "", findErr
		}
		if prURL == "" {
			return "", &resilience.HTTPError{Op: "github create PR", StatusCode: status}
		}
		return prURL, nil
	}
	return pr.HTMLURL, nil
}

// findOpenPR returns the URL of an open PR whose head is branch, or "".
func (o *PROpener) findOpenPR(ctx context.Context, branch string) (string, error) {
	q := url.Values{"head": {o.cfg.Owner + ":" + branch}, "state": {"open"}}
	var prs []struct {
		HTMLURL string `json:"html_url"`
	}
	if _, err := o.doJSON(ctx, "list PRs", http.MethodGet, o.repoURL("pulls")+"?"+q.Encode(), nil, &prs, http.StatusOK); err != nil {
		return "", err
	}
	if len(prs) == 0 {
		return "", nil
	}
	return prs[0].HTMLURL, nil
}

// doJSON sends body (if non-nil) as JSON, accepts any of okStatuses, and
// decodes the response into out (if non-nil) for 2xx statuses.
func (o *PROpener) doJSON(ctx context.Context, op, method, url string, body, out any, okStatuses ...int) (int, error) {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("github %s: marshal request: %w", op, err)
		}
		reader = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return 0, fmt.Errorf("github %s: build request: %w", op, err)
	}
	o.setHeaders(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("github %s: %w", op, err)
	}
	defer resp.Body.Close()
	if !slices.Contains(okStatuses, resp.StatusCode) {
		return resp.StatusCode, &resilience.HTTPError{Op: "github " + op, StatusCode: resp.StatusCode}
	}
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp.StatusCode, fmt.Errorf("github %s: decode response: %w", op, err)
		}
	}
	return resp.StatusCode, nil
}

// repoURL builds /repos/{owner}/{repo}/{segments...}; each segment may itself
// contain "/" (e.g. a file path or branch) and is escaped per path element.
func (o *PROpener) repoURL(segments ...string) string {
	parts := []string{o.baseURL, "repos", url.PathEscape(o.cfg.Owner), url.PathEscape(o.cfg.Repo)}
	for _, seg := range segments {
		parts = append(parts, escapePath(seg))
	}
	return strings.Join(parts, "/")
}

func escapePath(p string) string {
	elems := strings.Split(p, "/")
	for i, e := range elems {
		elems[i] = url.PathEscape(e)
	}
	return strings.Join(elems, "/")
}

func sortedPaths(files map[string]string) []string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

// branchName is tailfix/<incident>-<first 8 hex of sha256 over sorted files>.
func branchName(cs domain.ChangeSet) string {
	h := sha256.New()
	for _, p := range sortedPaths(cs.Files) {
		h.Write([]byte(p + "\x00" + cs.Files[p] + "\x00"))
	}
	return fmt.Sprintf("tailfix/%s-%s", cs.IncidentID, hex.EncodeToString(h.Sum(nil))[:8])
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
	u := o.repoURL("contents", path) + "?" + url.Values{"ref": {o.cfg.BaseBranch}}.Encode()
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	status, err := o.doJSON(ctx, "fetch file", http.MethodGet, u, nil, &file, http.StatusOK)
	if status == http.StatusNotFound {
		return "", fmt.Errorf("%w: %s", ports.ErrFileNotFound, path)
	}
	if err != nil {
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
