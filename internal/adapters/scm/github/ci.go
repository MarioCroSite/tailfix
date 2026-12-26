package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/resilience"
)

// maxETagEntries bounds the conditional-request cache.
const maxETagEntries = 500

const (
	perPage         = 100 // GitHub's maximum page size
	statusCompleted = "completed"
)

// maxJobLogBytes bounds a downloaded job log; failures are reported near the
// end, so the tail is kept.
var maxJobLogBytes = 8 << 20

var actionsJobRe = regexp.MustCompile(`/actions/runs/(\d+)/job/(\d+)`)

type cachedResponse struct {
	etag string
	body []byte
}

// getCached performs a GET that sends If-None-Match when a previous response
// carried an ETag; GitHub does not count 304 responses against the rate limit.
func (o *PROpener) getCached(ctx context.Context, op, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("github %s: build request: %w", op, err)
	}
	o.setHeaders(req)
	o.etagMu.Lock()
	cached, hasCache := o.etags[u]
	o.etagMu.Unlock()
	if hasCache {
		req.Header.Set("If-None-Match", cached.etag)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return fmt.Errorf("github %s: %w", op, resilience.MarkOutage(err))
	}
	defer resp.Body.Close()
	var body []byte
	switch {
	case resp.StatusCode == http.StatusNotModified && hasCache:
		body = cached.body
	case resp.StatusCode == http.StatusOK:
		if body, err = io.ReadAll(resp.Body); err != nil {
			return fmt.Errorf("github %s: read response: %w", op, err)
		}
		if etag := resp.Header.Get("ETag"); etag != "" {
			o.etagMu.Lock()
			if o.etags == nil || len(o.etags) >= maxETagEntries {
				o.etags = map[string]cachedResponse{}
			}
			o.etags[u] = cachedResponse{etag: etag, body: body}
			o.etagMu.Unlock()
		}
	default:
		return resilience.NewHTTPError("github "+op, resp)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("github %s: decode response: %w", op, err)
	}
	return nil
}

// GetPR reads the draft/open/merged state, head and body of a pull request.
func (o *PROpener) GetPR(ctx context.Context, number int) (ports.PRState, error) {
	var pr struct {
		Draft  bool   `json:"draft"`
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Body   string `json:"body"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := o.getCached(ctx, "get PR", o.repoURL("pulls", strconv.Itoa(number)), &pr); err != nil {
		return ports.PRState{}, err
	}
	return ports.PRState{Draft: pr.Draft, Open: pr.State == "open", Merged: pr.Merged, HeadSHA: pr.Head.SHA, BaseRef: pr.Base.Ref, Body: pr.Body}, nil
}

// Checks returns the check runs, legacy commit statuses and unfinished GitHub
// Actions workflow runs of sha. GitHub gives no fine-grained token access to
// check runs; the jobs of the workflow runs are read instead.
func (o *PROpener) Checks(ctx context.Context, sha string) ([]ports.CheckResult, error) {
	out, err := o.checkRuns(ctx, sha)
	if isForbidden(err) {
		out, err = o.actionsJobs(ctx, sha)
	}
	if err != nil {
		return nil, err
	}
	statuses, err := o.commitStatuses(ctx, sha)
	if err != nil {
		return nil, err
	}
	unfinished, err := o.unfinishedRuns(ctx, sha)
	if err != nil {
		return nil, err
	}
	return append(append(out, statuses...), unfinished...), nil
}

func (o *PROpener) checkRuns(ctx context.Context, sha string) ([]ports.CheckResult, error) {
	var out []ports.CheckResult
	for page := 1; ; page++ {
		var resp struct {
			TotalCount int `json:"total_count"`
			CheckRuns  []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				DetailsURL string `json:"details_url"`
				App        struct {
					Slug string `json:"slug"`
				} `json:"app"`
				Output struct {
					Summary string `json:"summary"`
				} `json:"output"`
			} `json:"check_runs"`
		}
		if err := o.getCached(ctx, "list check runs", o.repoURL("commits", sha, "check-runs")+"?"+pageQuery(page), &resp); err != nil {
			return nil, err
		}
		for _, cr := range resp.CheckRuns {
			res := ports.CheckResult{Name: cr.Name, Completed: cr.Status == statusCompleted, Conclusion: cr.Conclusion, Summary: cr.Output.Summary}
			if cr.App.Slug == "github-actions" {
				res.Actions = true
				res.JobID = cr.ID
				if m := actionsJobRe.FindStringSubmatch(cr.DetailsURL); m != nil {
					res.RunID, _ = strconv.ParseInt(m[1], 10, 64)
				}
			}
			out = append(out, res)
		}
		if len(resp.CheckRuns) < perPage || len(out) >= resp.TotalCount {
			return out, nil
		}
	}
}

// actionsJobs reports the GitHub Actions jobs of sha in place of its check
// runs. A finished run without jobs, such as one with an invalid workflow file,
// is reported itself.
func (o *PROpener) actionsJobs(ctx context.Context, sha string) ([]ports.CheckResult, error) {
	runs, err := o.workflowRuns(ctx, sha)
	if err != nil {
		return nil, fmt.Errorf("reading CI needs the token permission Actions: %w", err)
	}
	var out []ports.CheckResult
	for _, run := range runs {
		jobs, err := o.runJobs(ctx, run.ID)
		if err != nil {
			return nil, err
		}
		if len(jobs) == 0 && run.Status == statusCompleted {
			jobs = []ports.CheckResult{{Name: run.Name, Completed: true, Conclusion: run.Conclusion}}
		}
		out = append(out, jobs...)
	}
	return out, nil
}

// runJobs lists the jobs of a workflow run's latest attempt.
func (o *PROpener) runJobs(ctx context.Context, runID int64) ([]ports.CheckResult, error) {
	var out []ports.CheckResult
	for page := 1; ; page++ {
		var resp struct {
			Jobs []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"jobs"`
		}
		u := o.repoURL("actions", "runs", strconv.FormatInt(runID, 10), "jobs") + "?" + pageQuery(page)
		if err := o.getCached(ctx, "list workflow jobs", u, &resp); err != nil {
			return nil, err
		}
		for _, j := range resp.Jobs {
			out = append(out, ports.CheckResult{Name: j.Name, Completed: j.Status == statusCompleted, Conclusion: j.Conclusion, Actions: true, JobID: j.ID, RunID: runID})
		}
		if len(resp.Jobs) < perPage {
			return out, nil
		}
	}
}

func (o *PROpener) commitStatuses(ctx context.Context, sha string) ([]ports.CheckResult, error) {
	var out []ports.CheckResult
	for page := 1; ; page++ {
		var status struct {
			Statuses []struct {
				Context     string `json:"context"`
				State       string `json:"state"`
				Description string `json:"description"`
			} `json:"statuses"`
		}
		if err := o.getCached(ctx, "get combined status", o.repoURL("commits", sha, "status")+"?"+pageQuery(page), &status); err != nil {
			return nil, err
		}
		for _, st := range status.Statuses {
			res := ports.CheckResult{Name: st.Context, Completed: st.State != "pending", Summary: st.Description}
			if res.Completed {
				res.Conclusion = st.State
			}
			out = append(out, res)
		}
		if len(status.Statuses) < perPage {
			return out, nil
		}
	}
}

// unfinishedRuns reports workflow runs still in progress. Jobs waiting for
// others (needs:) are not listed yet, so the listed ones can all be green
// before the workflow is done. Without Actions access there is nothing to add.
func (o *PROpener) unfinishedRuns(ctx context.Context, sha string) ([]ports.CheckResult, error) {
	runs, err := o.workflowRuns(ctx, sha)
	var httpErr *resilience.HTTPError
	if isForbidden(err) || errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ports.CheckResult
	for _, run := range runs {
		if run.Status != statusCompleted {
			out = append(out, ports.CheckResult{Name: run.Name})
		}
	}
	return out, nil
}

type workflowRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

func (o *PROpener) workflowRuns(ctx context.Context, sha string) ([]workflowRun, error) {
	var resp struct {
		WorkflowRuns []workflowRun `json:"workflow_runs"`
	}
	q := url.Values{"head_sha": {sha}, "per_page": {strconv.Itoa(perPage)}}
	if err := o.getCached(ctx, "list workflow runs", o.repoURL("actions", "runs")+"?"+q.Encode(), &resp); err != nil {
		return nil, err
	}
	return resp.WorkflowRuns, nil
}

// isForbidden reports a missing token permission. GitHub also answers 403 when
// a rate limit is hit.
func isForbidden(err error) bool {
	var httpErr *resilience.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusForbidden && !strings.Contains(httpErr.Detail, "rate limit")
}

func pageQuery(page int) string {
	return url.Values{"per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(page)}}.Encode()
}

// BranchHead returns the commit a branch points to.
func (o *PROpener) BranchHead(ctx context.Context, branch string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if _, err := o.doJSON(ctx, "get branch ref", http.MethodGet, o.repoURL("git", "ref", "heads", branch), nil, &ref, http.StatusOK); err != nil {
		return "", err
	}
	return ref.Object.SHA, nil
}

// PRFiles lists the files a pull request changes, with their diffs.
func (o *PROpener) PRFiles(ctx context.Context, number int) ([]ports.PRFile, error) {
	var files []struct {
		Filename string `json:"filename"`
		Patch    string `json:"patch"`
	}
	u := o.repoURL("pulls", strconv.Itoa(number), "files") + "?per_page=100"
	if _, err := o.doJSON(ctx, "list PR files", http.MethodGet, u, nil, &files, http.StatusOK); err != nil {
		return nil, err
	}
	out := make([]ports.PRFile, 0, len(files))
	for _, f := range files {
		out = append(out, ports.PRFile{Path: f.Filename, Patch: f.Patch})
	}
	return out, nil
}

// JobLog downloads a GitHub Actions job log, "" when none exists. GitHub
// answers with a redirect to short-lived storage; the token is not forwarded
// there.
func (o *PROpener) JobLog(ctx context.Context, jobID int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.repoURL("actions", "jobs", strconv.FormatInt(jobID, 10), "logs"), nil)
	if err != nil {
		return "", fmt.Errorf("github job log: build request: %w", err)
	}
	o.setHeaders(req)
	client := *o.client
	client.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		r.Header.Del("Authorization")
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("github job log: %w", resilience.MarkOutage(err))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusGone:
		return "", nil // the job never started or its log expired
	default:
		return "", resilience.NewHTTPError("github job log", resp)
	}
	b, err := readTail(resp.Body, maxJobLogBytes)
	if err != nil {
		return "", fmt.Errorf("github job log: read: %w", err)
	}
	return string(b), nil
}

// readTail reads r and returns at most its last n bytes, holding no more than
// about 2n bytes in memory.
func readTail(r io.Reader, n int) ([]byte, error) {
	buf := make([]byte, 0, n)
	chunk := make([]byte, 64<<10)
	for {
		k, err := r.Read(chunk)
		buf = append(buf, chunk[:k]...)
		if len(buf) > 2*n {
			buf = append(buf[:0], buf[len(buf)-n:]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(buf) > n {
		buf = buf[len(buf)-n:]
	}
	return buf, nil
}

// FetchFileAt reads a file at a branch, tag or commit.
func (o *PROpener) FetchFileAt(ctx context.Context, path, ref string) (string, error) {
	return o.doFetchFile(ctx, path, ref)
}

// RerunFailedJobs re-runs the failed jobs of a GitHub Actions workflow run.
func (o *PROpener) RerunFailedJobs(ctx context.Context, runID int64) error {
	_, err := o.doJSON(ctx, "re-run failed jobs", http.MethodPost,
		o.repoURL("actions", "runs", strconv.FormatInt(runID, 10), "rerun-failed-jobs"), nil, nil, http.StatusCreated)
	return err
}

// Comment adds a comment to a pull request.
func (o *PROpener) Comment(ctx context.Context, number int, body string) error {
	_, err := o.doJSON(ctx, "comment", http.MethodPost, o.repoURL("issues", strconv.Itoa(number), "comments"),
		map[string]string{"body": body}, nil, http.StatusCreated)
	return err
}

// UpdatePRBody replaces a pull request's description.
func (o *PROpener) UpdatePRBody(ctx context.Context, number int, body string) error {
	_, err := o.doJSON(ctx, "update PR body", http.MethodPatch, o.repoURL("pulls", strconv.Itoa(number)),
		map[string]string{"body": body}, nil, http.StatusOK)
	return err
}

// PushCommit commits files on top of parentSHA and moves branch to the new
// commit without forcing, so a branch a human pushed to is never overwritten.
func (o *PROpener) PushCommit(ctx context.Context, branch, parentSHA string, files map[string]string, message string) (string, error) {
	for p, content := range files {
		if !utf8.ValidString(content) {
			return "", fmt.Errorf("github: %s is not valid UTF-8", p)
		}
	}
	var parent struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if _, err := o.doJSON(ctx, "get parent commit", http.MethodGet, o.repoURL("git", "commits", parentSHA), nil, &parent, http.StatusOK); err != nil {
		return "", err
	}
	var tree, commit struct {
		SHA string `json:"sha"`
	}
	if _, err := o.doJSON(ctx, "create tree", http.MethodPost, o.repoURL("git", "trees"),
		map[string]any{"base_tree": parent.Tree.SHA, "tree": o.treeEntries(files)}, &tree, http.StatusCreated); err != nil {
		return "", err
	}
	if _, err := o.doJSON(ctx, "create commit", http.MethodPost, o.repoURL("git", "commits"),
		map[string]any{"message": message, "tree": tree.SHA, "parents": []string{parentSHA}}, &commit, http.StatusCreated); err != nil {
		return "", err
	}
	status, err := o.doJSON(ctx, "update ref", http.MethodPatch, o.repoURL("git", "refs", "heads", branch),
		map[string]any{"sha": commit.SHA, "force": false}, nil, http.StatusOK, http.StatusUnprocessableEntity)
	if err != nil {
		return "", err
	}
	if status == http.StatusUnprocessableEntity {
		return "", fmt.Errorf("github update ref %s: %w", branch, ports.ErrNotFastForward)
	}
	return commit.SHA, nil
}
