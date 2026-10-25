package github_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/adapters/scm/github"
	"tailfix/internal/domain"
	"tailfix/internal/ports"
	"tailfix/internal/resilience"
)

// fakeGitHub implements the subset of the GitHub REST API used by OpenDraftPR.
type fakeGitHub struct {
	mu         sync.Mutex
	requests   []string // "METHOD /path"
	trees      []map[string]any
	commits    []map[string]any
	refs       []string
	prs        []map[string]any
	existingPR string
	refStatus  int // status for POST /git/refs; 0 = 201
}

func (f *fakeGitHub) countRequests(method, suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, method+" ") && strings.HasSuffix(r, suffix) {
			n++
		}
	}
	return n
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	var body map[string]any
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls"):
		if f.existingPR == "" {
			json.NewEncoder(w).Encode([]any{})
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{{"html_url": f.existingPR}})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/ref/heads/main"):
		json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": "base-sha"}})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/commits/base-sha"):
		json.NewEncoder(w).Encode(map[string]any{"tree": map[string]string{"sha": "base-tree"}})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/trees"):
		f.trees = append(f.trees, body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"sha": "new-tree"})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/commits"):
		f.commits = append(f.commits, body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"sha": "new-commit"})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/refs"):
		f.refs = append(f.refs, body["ref"].(string))
		status := f.refStatus
		if status == 0 {
			status = http.StatusCreated
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/pulls"):
		f.prs = append(f.prs, body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"html_url": "https://github.com/o/r/pull/42"})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newTestOpener(url string) *github.PROpener {
	return github.NewWithBaseURL(github.Config{Token: "tok", Owner: "o", Repo: "r", BaseBranch: "main"}, url)
}

func changeSet(files map[string]string) domain.ChangeSet {
	return domain.ChangeSet{IncidentID: "inc-1", Files: files, PRTitle: "fix: null check", PRBody: "body"}
}

func TestOpenDraftPRSingleAtomicCommit(t *testing.T) {
	fake := &fakeGitHub{}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	prURL, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(),
		changeSet(map[string]string{"src/A.java": "class A {}", "src/B.java": "class B {}"}))
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/o/r/pull/42", prURL)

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

func TestOpenDraftPRBranchNameDeterministic(t *testing.T) {
	fake := &fakeGitHub{}
	ts := httptest.NewServer(fake)
	defer ts.Close()
	opener := newTestOpener(ts.URL)

	files := map[string]string{"src/A.java": "class A {}", "src/B.java": "class B {}"}
	_, err := opener.OpenDraftPR(context.Background(), changeSet(files))
	require.NoError(t, err)
	_, err = opener.OpenDraftPR(context.Background(), changeSet(files))
	require.NoError(t, err)
	_, err = opener.OpenDraftPR(context.Background(), changeSet(map[string]string{"src/A.java": "class A { }"}))
	require.NoError(t, err)

	require.Len(t, fake.refs, 3)
	assert.Regexp(t, `^refs/heads/tailfix/inc-1-[0-9a-f]{8}$`, fake.refs[0])
	assert.Equal(t, fake.refs[0], fake.refs[1])
	assert.NotEqual(t, fake.refs[0], fake.refs[2])
	assert.Equal(t, strings.TrimPrefix(fake.refs[0], "refs/heads/"), fake.prs[0]["head"])
}

func TestOpenDraftPRReturnsExistingOpenPR(t *testing.T) {
	fake := &fakeGitHub{existingPR: "https://github.com/o/r/pull/7"}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	prURL, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/o/r/pull/7", prURL)
	assert.Zero(t, fake.countRequests(http.MethodPost, ""))
}

func TestOpenDraftPRRefAlreadyExistsContinues(t *testing.T) {
	fake := &fakeGitHub{refStatus: http.StatusUnprocessableEntity}
	ts := httptest.NewServer(fake)
	defer ts.Close()

	prURL, err := newTestOpener(ts.URL).OpenDraftPR(context.Background(), changeSet(map[string]string{"a.go": "x"}))
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/o/r/pull/42", prURL)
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
		json.NewEncoder(w).Encode(map[string]interface{}{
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
