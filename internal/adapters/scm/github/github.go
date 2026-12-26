// Package github reads code from GitHub and opens pull requests and issues there.
package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/resilience"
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
	prExecutor    *resilience.Executor[domain.ItemRef]
	itemsExecutor *resilience.Executor[[]ports.TrackedItem]

	labelsMu sync.Mutex
	labelsOK map[string]bool // labels known to exist in the repo

	modesMu    sync.Mutex
	executable map[string]bool // files with mode 100755, from the last ListFiles

	etagMu sync.Mutex
	etags  map[string]cachedResponse // conditional GET cache, see getCached
}

// New returns a client for one repository; a token, owner and repo are required.
func New(cfg Config) (*PROpener, error) {
	if cfg.Token == "" {
		return nil, errors.New("TAILFIX_GITHUB_TOKEN is required")
	}
	if cfg.Owner == "" || cfg.Repo == "" {
		return nil, errors.New("scm.owner and scm.repo are required")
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
// Separate executors are built for FetchFile, OpenDraftPR and the deduplication
// lookups so each maintains independent circuit-breaker and rate-limiter state.
func (o *PROpener) WithResilience(cfg resilience.Config) *PROpener {
	o.fetchExecutor = resilience.NewExecutor[string](cfg)
	o.prExecutor = resilience.NewExecutor[domain.ItemRef](cfg)
	o.itemsExecutor = resilience.NewExecutor[[]ports.TrackedItem](cfg)
	return o
}

// OpenDraftPR wraps doOpenDraftPR with the configured resilience policies.
func (o *PROpener) OpenDraftPR(ctx context.Context, cs domain.ChangeSet) (domain.ItemRef, error) {
	if o.prExecutor != nil {
		return o.prExecutor.Execute(ctx, func(ctx context.Context) (domain.ItemRef, error) {
			return o.doOpenDraftPR(ctx, cs)
		})
	}
	return o.doOpenDraftPR(ctx, cs)
}

// doOpenDraftPR commits all files as one commit via the Git Data API and opens
// a draft PR on cs.Branch. The branch name is deterministic per signature and
// attempt, so a run interrupted by a restart resumes instead of duplicating:
// an existing open PR is returned (with any missing labels added), and a
// leftover branch without a PR is force-updated.
func (o *PROpener) doOpenDraftPR(ctx context.Context, cs domain.ChangeSet) (domain.ItemRef, error) {
	for p, content := range cs.Files {
		// Content is sent inline as JSON, which would replace invalid bytes with U+FFFD.
		if !utf8.ValidString(content) {
			return domain.ItemRef{}, fmt.Errorf("github: %s is not valid UTF-8", p)
		}
	}
	if cs.Branch == "" {
		return domain.ItemRef{}, errors.New("github: change set has no branch")
	}

	if pr, labels, found, err := o.findOpenPR(ctx, cs.Branch); err != nil {
		return domain.ItemRef{}, err
	} else if found {
		if missing := missingLabels(cs.Labels, labels); len(missing) > 0 {
			if err := o.addLabels(ctx, pr.Number, missing); err != nil {
				return domain.ItemRef{}, err
			}
		}
		return pr, nil
	}

	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if _, err := o.doJSON(ctx, "get base ref", http.MethodGet, o.repoURL("git", "ref", "heads", o.cfg.BaseBranch), nil, &ref, http.StatusOK); err != nil {
		return domain.ItemRef{}, err
	}
	baseSHA := ref.Object.SHA

	var baseCommit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if _, err := o.doJSON(ctx, "get base commit", http.MethodGet, o.repoURL("git", "commits", baseSHA), nil, &baseCommit, http.StatusOK); err != nil {
		return domain.ItemRef{}, err
	}

	var tree struct {
		SHA string `json:"sha"`
	}
	if _, err := o.doJSON(ctx, "create tree", http.MethodPost, o.repoURL("git", "trees"),
		map[string]any{"base_tree": baseCommit.Tree.SHA, "tree": o.treeEntries(cs.Files)}, &tree, http.StatusCreated); err != nil {
		return domain.ItemRef{}, err
	}

	var commit struct {
		SHA string `json:"sha"`
	}
	if _, err := o.doJSON(ctx, "create commit", http.MethodPost, o.repoURL("git", "commits"),
		map[string]any{"message": cs.PRTitle, "tree": tree.SHA, "parents": []string{baseSHA}}, &commit, http.StatusCreated); err != nil {
		return domain.ItemRef{}, err
	}

	status, err := o.doJSON(ctx, "create ref", http.MethodPost, o.repoURL("git", "refs"),
		map[string]string{"ref": "refs/heads/" + cs.Branch, "sha": commit.SHA}, nil, http.StatusCreated, http.StatusUnprocessableEntity)
	if err != nil {
		return domain.ItemRef{}, err
	}
	if status == http.StatusUnprocessableEntity {
		// The branch is left over from an interrupted run of this signature
		// and attempt; it belongs to tailfix, so point it at the new commit.
		if _, err := o.doJSON(ctx, "update ref", http.MethodPatch, o.repoURL("git", "refs", "heads", cs.Branch),
			map[string]any{"sha": commit.SHA, "force": true}, nil, http.StatusOK); err != nil {
			return domain.ItemRef{}, err
		}
	}

	var pr struct {
		HTMLURL string `json:"html_url"`
		Number  int    `json:"number"`
	}
	status, err = o.doJSON(ctx, "create PR", http.MethodPost, o.repoURL("pulls"), map[string]any{
		"title": cs.PRTitle,
		"body":  cs.PRBody,
		"head":  cs.Branch,
		"base":  o.cfg.BaseBranch,
		"draft": true,
	}, &pr, http.StatusCreated, http.StatusUnprocessableEntity)
	if err != nil {
		return domain.ItemRef{}, err
	}
	ref2 := domain.ItemRef{Number: pr.Number, URL: pr.HTMLURL, IsPR: true, HeadSHA: commit.SHA}
	if status == http.StatusUnprocessableEntity {
		existing, _, found, findErr := o.findOpenPR(ctx, cs.Branch)
		if findErr != nil {
			return domain.ItemRef{}, findErr
		}
		if !found {
			return domain.ItemRef{}, &resilience.HTTPError{Op: "github create PR", StatusCode: status}
		}
		ref2 = existing
	}
	if len(cs.Labels) > 0 {
		if err := o.addLabels(ctx, ref2.Number, cs.Labels); err != nil {
			return domain.ItemRef{}, err
		}
	}
	return ref2, nil
}

// findOpenPR returns the open PR whose head is branch, with its label names.
func (o *PROpener) findOpenPR(ctx context.Context, branch string) (domain.ItemRef, []string, bool, error) {
	q := url.Values{"head": {o.cfg.Owner + ":" + branch}, "state": {"open"}}
	var prs []struct {
		HTMLURL string      `json:"html_url"`
		Number  int         `json:"number"`
		Labels  []labelJSON `json:"labels"`
		Head    struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if _, err := o.doJSON(ctx, "list PRs", http.MethodGet, o.repoURL("pulls")+"?"+q.Encode(), nil, &prs, http.StatusOK); err != nil {
		return domain.ItemRef{}, nil, false, err
	}
	if len(prs) == 0 {
		return domain.ItemRef{}, nil, false, nil
	}
	return domain.ItemRef{Number: prs[0].Number, URL: prs[0].HTMLURL, IsPR: true, HeadSHA: prs[0].Head.SHA}, labelNames(prs[0].Labels), true, nil
}

type labelJSON struct {
	Name string `json:"name"`
}

func labelNames(ls []labelJSON) []string {
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Name)
	}
	return out
}

func missingLabels(want, have []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(have, w) {
			out = append(out, w)
		}
	}
	return out
}

// ensureLabels creates labels that do not exist yet, once per adapter.
func (o *PROpener) ensureLabels(ctx context.Context, labels []string) error {
	o.labelsMu.Lock()
	defer o.labelsMu.Unlock()
	if o.labelsOK == nil {
		o.labelsOK = map[string]bool{}
	}
	for _, l := range labels {
		if o.labelsOK[l] {
			continue
		}
		status, err := o.doJSON(ctx, "get label", http.MethodGet, o.repoURL("labels", l), nil, nil, http.StatusOK, http.StatusNotFound)
		if err != nil {
			return err
		}
		if status == http.StatusNotFound {
			// 422 means another run created it in the meantime.
			if _, err := o.doJSON(ctx, "create label", http.MethodPost, o.repoURL("labels"),
				map[string]string{"name": l, "color": "ededed"}, nil, http.StatusCreated, http.StatusUnprocessableEntity); err != nil {
				return err
			}
		}
		o.labelsOK[l] = true
	}
	return nil
}

func (o *PROpener) addLabels(ctx context.Context, number int, labels []string) error {
	if err := o.ensureLabels(ctx, labels); err != nil {
		return err
	}
	_, err := o.doJSON(ctx, "add labels", http.MethodPost, o.repoURL("issues", strconv.Itoa(number), "labels"),
		map[string]any{"labels": labels}, nil, http.StatusOK)
	return err
}

// Git tree entry modes.
const (
	modeRegular    = "100644"
	modeExecutable = "100755"
	modeSymlink    = "120000"
)

// treeEntries describes files for the Git trees API, keeping the executable
// bit of scripts as seen by the last ListFiles.
func (o *PROpener) treeEntries(files map[string]string) []map[string]string {
	o.modesMu.Lock()
	defer o.modesMu.Unlock()
	entries := make([]map[string]string, 0, len(files))
	for _, p := range sortedPaths(files) {
		mode := modeRegular
		if o.executable[p] {
			mode = modeExecutable
		}
		entries = append(entries, map[string]string{"path": p, "mode": mode, "type": "blob", "content": files[p]})
	}
	return entries
}

// ListFiles lists the regular files of the base branch (ports.RepoTree).
func (o *PROpener) ListFiles(ctx context.Context) ([]string, bool, error) {
	var tree struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			Mode string `json:"mode"`
		} `json:"tree"`
	}
	u := o.repoURL("git", "trees", o.cfg.BaseBranch) + "?recursive=1"
	if _, err := o.doJSON(ctx, "list tree", http.MethodGet, u, nil, &tree, http.StatusOK); err != nil {
		return nil, false, err
	}
	var paths []string
	executable := map[string]bool{}
	for _, e := range tree.Tree {
		if e.Type != "blob" || e.Mode == modeSymlink {
			continue
		}
		paths = append(paths, e.Path)
		if e.Mode == modeExecutable {
			executable[e.Path] = true
		}
	}
	o.modesMu.Lock()
	o.executable = executable
	o.modesMu.Unlock()
	return paths, tree.Truncated, nil
}

// maxIssuePages bounds the label scan to 1000 items.
const maxIssuePages = 10

type issueJSON struct {
	Number      int         `json:"number"`
	HTMLURL     string      `json:"html_url"`
	Body        string      `json:"body"`
	State       string      `json:"state"`
	Labels      []labelJSON `json:"labels"`
	CreatedAt   time.Time   `json:"created_at"`
	PullRequest *struct {
		MergedAt *time.Time `json:"merged_at"`
	} `json:"pull_request"`
}

func (it issueJSON) tracked() ports.TrackedItem {
	return ports.TrackedItem{
		Ref:       domain.ItemRef{Number: it.Number, URL: it.HTMLURL, IsPR: it.PullRequest != nil},
		Open:      it.State == "open",
		Merged:    it.PullRequest != nil && it.PullRequest.MergedAt != nil,
		Labels:    labelNames(it.Labels),
		CreatedAt: it.CreatedAt,
	}
}

// FindBySignature scans issues and PRs carrying label for the signature marker.
func (o *PROpener) FindBySignature(ctx context.Context, label, sigKey string) ([]ports.TrackedItem, error) {
	return o.lookup(ctx, func(ctx context.Context) ([]ports.TrackedItem, error) {
		return o.doFindBySignature(ctx, label, sigKey)
	})
}

// lookup runs a read-only item lookup under the resilience policies.
func (o *PROpener) lookup(ctx context.Context, fn func(context.Context) ([]ports.TrackedItem, error)) ([]ports.TrackedItem, error) {
	if o.itemsExecutor != nil {
		return o.itemsExecutor.Execute(ctx, fn)
	}
	return fn(ctx)
}

func (o *PROpener) doFindBySignature(ctx context.Context, label, sigKey string) ([]ports.TrackedItem, error) {
	marker := ports.Marker(sigKey)
	var out []ports.TrackedItem
	for page := 1; page <= maxIssuePages; page++ {
		q := url.Values{"labels": {label}, "state": {"all"}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		var items []issueJSON
		if _, err := o.doJSON(ctx, "list issues", http.MethodGet, o.repoURL("issues")+"?"+q.Encode(), nil, &items, http.StatusOK); err != nil {
			return nil, err
		}
		for _, it := range items {
			if strings.Contains(it.Body, marker) {
				out = append(out, it.tracked())
			}
		}
		if len(items) < 100 {
			break
		}
	}
	return out, nil
}

// GetItems fetches the current state of known items; deleted ones are skipped.
func (o *PROpener) GetItems(ctx context.Context, numbers []int) ([]ports.TrackedItem, error) {
	return o.lookup(ctx, func(ctx context.Context) ([]ports.TrackedItem, error) {
		return o.doGetItems(ctx, numbers)
	})
}

func (o *PROpener) doGetItems(ctx context.Context, numbers []int) ([]ports.TrackedItem, error) {
	var out []ports.TrackedItem
	for _, n := range numbers {
		var it issueJSON
		status, err := o.doJSON(ctx, "get issue", http.MethodGet, o.repoURL("issues", strconv.Itoa(n)), nil, &it, http.StatusOK, http.StatusNotFound, http.StatusGone)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			continue
		}
		out = append(out, it.tracked())
	}
	return out, nil
}

// OpenIssue creates an issue with its labels in one call.
func (o *PROpener) OpenIssue(ctx context.Context, req ports.IssueRequest) (domain.ItemRef, error) {
	if err := o.ensureLabels(ctx, req.Labels); err != nil {
		return domain.ItemRef{}, err
	}
	var it issueJSON
	if _, err := o.doJSON(ctx, "create issue", http.MethodPost, o.repoURL("issues"),
		map[string]any{"title": req.Title, "body": req.Body, "labels": req.Labels}, &it, http.StatusCreated); err != nil {
		return domain.ItemRef{}, err
	}
	return domain.ItemRef{Number: it.Number, URL: it.HTMLURL, IsPR: false}, nil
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
		return 0, fmt.Errorf("github %s: %w", op, resilience.MarkOutage(err))
	}
	defer resp.Body.Close()
	if !slices.Contains(okStatuses, resp.StatusCode) {
		return resp.StatusCode, resilience.NewHTTPError("github "+op, resp)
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
			return o.doFetchFile(ctx, path, o.cfg.BaseBranch)
		})
	}
	return o.doFetchFile(ctx, path, o.cfg.BaseBranch)
}

func (o *PROpener) doFetchFile(ctx context.Context, path, ref string) (string, error) {
	u := o.repoURL("contents", path) + "?" + url.Values{"ref": {ref}}.Encode()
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
