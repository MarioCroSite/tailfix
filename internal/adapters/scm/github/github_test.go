package github_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/adapters/scm/github"
	"tailfix/internal/domain"
)

func TestOpenDraftPRSuccess(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/git/refs/heads/main"):
			json.NewEncoder(w).Encode(map[string]interface{}{
				"object": map[string]string{"sha": "abc123"},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{})
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/contents/"):
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls"):
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"html_url": "https://github.com/owner/repo/pull/42",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	opener := github.NewWithBaseURL(github.Config{
		Token:      "test-token",
		Owner:      "owner",
		Repo:       "repo",
		BaseBranch: "main",
	}, ts.URL)

	patch := domain.Patch{
		Files:   map[string]string{"src/Fix.java": "// fixed"},
		PRTitle: "fix: add null check",
		PRBody:  "Auto-generated patch",
	}

	prURL, err := opener.OpenDraftPR(context.Background(), patch)
	require.NoError(t, err)
	assert.Equal(t, "https://github.com/owner/repo/pull/42", prURL)
	assert.Equal(t, 4, calls) // get ref + create branch + upsert 1 file + create PR
}

func TestOpenDraftPRMultipleFiles(t *testing.T) {
	upsertCount := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(map[string]interface{}{
				"object": map[string]string{"sha": "abc123"},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{})
		case r.Method == http.MethodPut:
			upsertCount++
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{})
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]interface{}{"html_url": "https://github.com/o/r/pull/1"})
		}
	}))
	defer ts.Close()

	opener := github.NewWithBaseURL(github.Config{
		Token: "tok", Owner: "o", Repo: "r", BaseBranch: "main",
	}, ts.URL)

	patch := domain.Patch{
		Files:   map[string]string{"a.java": "a", "b.java": "b"},
		PRTitle: "fix: two files",
		PRBody:  "body",
	}
	_, err := opener.OpenDraftPR(context.Background(), patch)
	require.NoError(t, err)
	assert.Equal(t, 2, upsertCount)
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
	require.Error(t, err)
	assert.Contains(t, err.Error(), "404")
}
