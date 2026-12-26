package github_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/scm/github"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/resilience"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGitHub implements the subset of the GitHub REST API tailfix uses.
type fakeGitHub struct {
	mu            sync.Mutex
	requests      []string // "METHOD /path?query"
	trees         []map[string]any
	commits       []map[string]any
	refs          []string
	refPatches    []map[string]any
	prs           []map[string]any
	labelAdds     []map[string]any // bodies of POST /issues/{n}/labels
	labelCreates  int
	labelExists   bool
	existingPR    map[string]any // returned by GET /pulls when set
	refStatus     int            // status for POST /git/refs; 0 = 201
	issuePages    [][]map[string]any
	issuesByNum   map[string]map[string]any
	createdIssues []map[string]any
	gitTree       map[string]any
}

func (f *fakeGitHub) countRequests(method, suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		path, _, _ := strings.Cut(r, "?")
		if strings.HasPrefix(r, method+" ") && strings.HasSuffix(path, suffix) {
			n++
		}
	}
	return n
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	w.Header().Set("Content-Type", "application/json")
	var body map[string]any
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&body)
	}
	enc := json.NewEncoder(w)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls"):
		if f.existingPR == nil {
			enc.Encode([]any{})
			return
		}
		enc.Encode([]map[string]any{f.existingPR})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/ref/heads/main"):
		enc.Encode(map[string]any{"object": map[string]string{"sha": "base-sha"}})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/commits/base-sha"):
		enc.Encode(map[string]any{"tree": map[string]string{"sha": "base-tree"}})
	case r.Method == http.MethodGet && strings.Contains(path, "/git/trees/"):
		enc.Encode(f.gitTree)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/trees"):
		f.trees = append(f.trees, body)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": "new-tree"})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/commits"):
		f.commits = append(f.commits, body)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": "new-commit"})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/refs"):
		f.refs = append(f.refs, body["ref"].(string))
		status := f.refStatus
		if status == 0 {
			status = http.StatusCreated
		}
		w.WriteHeader(status)
		enc.Encode(map[string]any{})
	case r.Method == http.MethodPatch && strings.Contains(path, "/git/refs/heads/"):
		f.refPatches = append(f.refPatches, body)
		enc.Encode(map[string]any{})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/pulls"):
		f.prs = append(f.prs, body)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"html_url": "https://github.com/o/r/pull/42", "number": 42})
	case r.Method == http.MethodGet && strings.Contains(path, "/labels/"):
		if !f.labelExists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enc.Encode(map[string]any{"name": "tailfix"})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/labels") && !strings.Contains(path, "/issues/"):
		f.labelCreates++
		f.labelExists = true
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{})
	case r.Method == http.MethodPost && strings.Contains(path, "/issues/") && strings.HasSuffix(path, "/labels"):
		f.labelAdds = append(f.labelAdds, body)
		enc.Encode([]any{})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/issues"):
		page := 1
		if p := r.URL.Query().Get("page"); p != "" {
			page, _ = strconv.Atoi(p)
		}
		if page > len(f.issuePages) {
			enc.Encode([]any{})
			return
		}
		enc.Encode(f.issuePages[page-1])
	case r.Method == http.MethodGet && strings.Contains(path, "/issues/"):
		num := path[strings.LastIndex(path, "/")+1:]
		it, ok := f.issuesByNum[num]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enc.Encode(it)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/issues"):
		f.createdIssues = append(f.createdIssues, body)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"html_url": "https://github.com/o/r/issues/77", "number": 77})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newTestOpener(url string) *github.PROpener {
	return github.NewWithBaseURL(github.Config{Token: "tok", Owner: "o", Repo: "r", BaseBranch: "main"}, url)
}

func changeSet(files map[string]string) domain.ChangeSet {
	return domain.ChangeSet{IncidentID: "inc-1", Files: files, PRTitle: "fix: null check", PRBody: "body",
		Branch: "bug/TAILFIX-3f9a1c-nullpointer-find", Labels: []string{"tailfix"}}
}

const marker = "<!-- tailfix:signature=3f9a1c0000000000 -->"

func TestOpenDraftPRSingleAtomicCommit(t *testing.T) {
	fake := &fakeGitHub{}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	pr, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(),
		changeSet(map[string]string{"src/A.java": "class A {}", "src/B.java": "class B {}"}))
	require.NoError(t, err)
	assert.Equal(t, domain.ItemRef{Number: 42, URL: "https://github.com/o/r/pull/42", IsPR: true, HeadSHA: "new-commit"}, pr)

	require.Len(t, fake.trees, 1)
	assert.Equal(t, "base-tree", fake.trees[0]["base_tree"])
	entries := fake.trees[0]["tree"].([]any)
	require.Len(t, entries, 2)
	got := map[string]string{}
	for _, e := range entries {
		m := e.(map[string]any)
		assert.Equal(t, "100644", m["mode"])
		assert.Equal(t, "blob", m["type"])
		got[m["path"].(string)] = m["content"].(string)
	}
	assert.Equal(t, map[string]string{"src/A.java": "class A {}", "src/B.java": "class B {}"}, got)

	require.Len(t, fake.commits, 1)
	assert.Equal(t, []any{"base-sha"}, fake.commits[0]["parents"])
	assert.Equal(t, "new-tree", fake.commits[0]["tree"])
	assert.Zero(t, fake.countRequests(http.MethodPut, ""))

	require.Len(t, fake.prs, 1)
	assert.Equal(t, true, fake.prs[0]["draft"])
	assert.Equal(t, "main", fake.prs[0]["base"])
}

func TestOpenDraftPRUsesChangeSetBranchAndLabels(t *testing.T) {
	fake := &fakeGitHub{labelExists: true}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	_, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	require.Len(t, fake.refs, 1)
	assert.Equal(t, "refs/heads/bug/TAILFIX-3f9a1c-nullpointer-find", fake.refs[0])
	assert.Equal(t, "bug/TAILFIX-3f9a1c-nullpointer-find", fake.prs[0]["head"])
	require.Len(t, fake.labelAdds, 1)
	assert.Equal(t, []any{"tailfix"}, fake.labelAdds[0]["labels"])
	assert.Equal(t, 1, fake.countRequests(http.MethodPost, "/issues/42/labels"))
}

func TestOpenDraftPRForceUpdatesLeftoverBranch(t *testing.T) {
	fake := &fakeGitHub{refStatus: http.StatusUnprocessableEntity, labelExists: true}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	pr, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	assert.Equal(t, 42, pr.Number)
	require.Len(t, fake.refPatches, 1)
	assert.Equal(t, "new-commit", fake.refPatches[0]["sha"])
	assert.Equal(t, true, fake.refPatches[0]["force"])
	assert.Equal(t, 1, fake.countRequests(http.MethodPatch, "/git/refs/heads/bug/TAILFIX-3f9a1c-nullpointer-find"))
	require.Len(t, fake.prs, 1)
}

func TestOpenDraftPRRepairsMissingLabel(t *testing.T) {
	fake := &fakeGitHub{labelExists: true, existingPR: map[string]any{
		"html_url": "https://github.com/o/r/pull/7", "number": 7, "labels": []any{},
	}}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	pr, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	assert.Equal(t, domain.ItemRef{Number: 7, URL: "https://github.com/o/r/pull/7", IsPR: true}, pr)
	assert.Empty(t, fake.trees)
	assert.Empty(t, fake.refs)
	assert.Empty(t, fake.prs)
	assert.Equal(t, 1, fake.countRequests(http.MethodPost, "/issues/7/labels"))
}

func TestLabelsCreatedOnce(t *testing.T) {
	fake := &fakeGitHub{}
	ts := httptest.NewServer(fake)
	defer ts.Close()
	opener := newTestOpener(ts.URL)

	_, err := opener.OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	_, err = opener.OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "y"}))
	require.NoError(t, err)
	assert.Equal(t, 1, fake.labelCreates)
	assert.Equal(t, 1, fake.countRequests(http.MethodGet, "/labels/tailfix"))
}

func TestListFiles(t *testing.T) {
	fake := &fakeGitHub{gitTree: map[string]any{"truncated": true, "tree": []any{
		map[string]any{"path": "src/A.java", "type": "blob"},
		map[string]any{"path": "src", "type": "tree"},
		map[string]any{"path": "go.mod", "type": "blob"},
	}}}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	paths, truncated, err := newTestOpener(ts.URL).ListFiles(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"src/A.java", "go.mod"}, paths)
	assert.True(t, truncated)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	assert.Contains(t, fake.requests[0], "/git/trees/main?recursive=1")
}

func issueJSON(num int, body string, pr bool, merged bool, state string) map[string]any {
	it := map[string]any{"number": num, "html_url": "https://github.com/o/r/issues/" + strconv.Itoa(num),
		"body": body, "state": state, "labels": []any{map[string]any{"name": "tailfix"}},
		"created_at": "2026-10-25T10:00:00Z"}
	if pr {
		p := map[string]any{"merged_at": nil}
		if merged {
			p["merged_at"] = "2026-10-25T11:00:00Z"
		}
		it["pull_request"] = p
	}
	return it
}

func TestFindBySignatureFiltersByMarkerAndPaginates(t *testing.T) {
	page1 := make([]map[string]any, 0, 100)
	page1 = append(page1, issueJSON(1, "x\n"+marker, false, false, "closed"))
	for i := 2; i <= 100; i++ {
		page1 = append(page1, issueJSON(i, "<!-- tailfix:signature=ffffff0000000000 -->", false, false, "open"))
	}
	fake := &fakeGitHub{issuePages: [][]map[string]any{page1, {issueJSON(101, marker, true, true, "closed")}}}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	items, err := newTestOpener(ts.URL).FindBySignature(context.Background(), "tailfix", "3f9a1c0000000000")
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, 1, items[0].Ref.Number)
	assert.False(t, items[0].Ref.IsPR)
	assert.False(t, items[0].Open)
	assert.Equal(t, 101, items[1].Ref.Number)
	assert.True(t, items[1].Ref.IsPR)
	assert.True(t, items[1].Merged)
	assert.Equal(t, []string{"tailfix"}, items[1].Labels)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	assert.Contains(t, fake.requests[0], "labels=tailfix")
	assert.Contains(t, fake.requests[0], "state=all")
	assert.Len(t, fake.requests, 2, "stops after a short page")
}

func TestGetItemsSkips404(t *testing.T) {
	fake := &fakeGitHub{issuesByNum: map[string]map[string]any{"5": issueJSON(5, marker, true, false, "open")}}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	items, err := newTestOpener(ts.URL).GetItems(context.Background(), []int{4, 5})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, 5, items[0].Ref.Number)
	assert.True(t, items[0].Open)
}

func TestOpenIssueWithLabels(t *testing.T) {
	fake := &fakeGitHub{labelExists: true}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	ref, err := newTestOpener(ts.URL).OpenIssue(context.Background(), ports.IssueRequest{Title: "t", Body: "b", Labels: []string{"tailfix"}})
	require.NoError(t, err)
	assert.Equal(t, domain.ItemRef{Number: 77, URL: "https://github.com/o/r/issues/77", IsPR: false}, ref)
	require.Len(t, fake.createdIssues, 1)
	assert.Equal(t, []any{"tailfix"}, fake.createdIssues[0]["labels"])
}

func TestOpenDraftPRReturnsExistingOpenPR(t *testing.T) {
	fake := &fakeGitHub{existingPR: map[string]any{"html_url": "https://github.com/o/r/pull/7", "number": 7,
		"labels": []any{map[string]any{"name": "tailfix"}}}}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	pr, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/o/r/pull/7", pr.URL)
	assert.Zero(t, fake.countRequests(http.MethodPost, ""), "labels already present: nothing to write")
}

func TestOpenDraftPRForbiddenNotRetried(t *testing.T) {
	fake := &fakeGitHub{refStatus: http.StatusForbidden}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	opener := newTestOpener(ts.URL)
	opener.WithResilience(resilience.Config{
		Retry: resilience.RetryConfig{Enabled: true, MaxRetries: 3, InitialDelay: time.Millisecond},
	})
	_, err := opener.OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.Equal(t, 1, fake.countRequests(http.MethodPost, "/git/refs"))
}

func TestFetchFileEscapesPath(t *testing.T) {
	var escaped string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escaped = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"content":  base64.StdEncoding.EncodeToString([]byte("x")),
			"encoding": "base64",
		})
	}))
	defer ts.Close()

	_, err := newTestOpener(ts.URL).FetchFile(context.Background(), "src/My File.java")
	require.NoError(t, err)
	assert.Contains(t, escaped, "/contents/src/My%20File.java")
}

func TestNewRequiresToken(t *testing.T) {
	_, err := github.New(github.Config{Owner: "o", Repo: "r"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TAILFIX_GITHUB_TOKEN")
}

func TestNewRequiresOwnerAndRepo(t *testing.T) {
	_, err := github.New(github.Config{Token: "tok"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scm.owner")
}

func TestNewDefaultsBaseBranch(t *testing.T) {
	p, err := github.New(github.Config{Token: "tok", Owner: "o", Repo: "r"})
	require.NoError(t, err)
	assert.NotNil(t, p)
}

func TestFetchFileSuccess(t *testing.T) {
	import64 := base64.StdEncoding.EncodeToString([]byte("package main\n"))
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Contains(t, r.URL.Path, "/contents/")
		assert.Equal(t, "main", r.URL.Query().Get("ref"))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"content":  import64 + "\n",
			"encoding": "base64",
		})
	}))
	defer ts.Close()

	opener := github.NewWithBaseURL(github.Config{
		Token: "tok", Owner: "o", Repo: "r", BaseBranch: "main",
	}, ts.URL)

	content, err := opener.FetchFile(context.Background(), "src/Main.java")
	require.NoError(t, err)
	assert.Equal(t, "package main\n", content)
}

func TestFetchFileNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	opener := github.NewWithBaseURL(github.Config{
		Token: "tok", Owner: "o", Repo: "r", BaseBranch: "main",
	}, ts.URL)

	_, err := opener.FetchFile(context.Background(), "src/Missing.java")
	assert.ErrorIs(t, err, ports.ErrFileNotFound)
}

func TestOpenDraftPRRejectsNonUTF8Content(t *testing.T) {
	fake := &fakeGitHub{}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	_, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.java": "caf\xe9"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UTF-8")
	assert.Empty(t, fake.trees)
}

func TestOpenDraftPRReturnsHeadSHA(t *testing.T) {
	fake := &fakeGitHub{labelExists: true}
	ts := httptest.NewServer(fake)
	defer ts.Close()
	pr, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	assert.Equal(t, "new-commit", pr.HeadSHA)

	reused := &fakeGitHub{labelExists: true, existingPR: map[string]any{
		"html_url": "https://github.com/o/r/pull/7", "number": 7,
		"labels": []any{map[string]any{"name": "tailfix"}}, "head": map[string]any{"sha": "h7"},
	}}
	ts2 := httptest.NewServer(reused)
	defer ts2.Close()
	pr, err = newTestOpener(ts2.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	assert.Equal(t, "h7", pr.HeadSHA)
}
