package github_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/scm/github"
	"github.com/MarioCroSite/tailfix/internal/ports"
	"github.com/MarioCroSite/tailfix/internal/resilience"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ciServer routes exact "METHOD path" keys to handlers and records requests.
type ciServer struct {
	mu       sync.Mutex
	routes   map[string]http.HandlerFunc
	requests []*http.Request
}

func newCIServer(t *testing.T, routes map[string]http.HandlerFunc) (*ciServer, *github.PROpener) {
	t.Helper()
	s := &ciServer{routes: routes}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s, newTestOpener(ts.URL)
}

func (s *ciServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Clone(context.Background()))
	h, ok := s.routes[r.Method+" "+r.URL.Path]
	s.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	h(w, r)
}

func jsonReply(v any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
}

func TestGetPR(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/pulls/57": jsonReply(map[string]any{
			"draft": true, "state": "open", "merged": false, "body": "b",
			"head": map[string]any{"sha": "h1"}, "base": map[string]any{"ref": "main"},
		}),
	})
	pr, err := o.GetPR(context.Background(), 57)
	require.NoError(t, err)
	assert.Equal(t, ports.PRState{Draft: true, Open: true, HeadSHA: "h1", BaseRef: "main", Body: "b"}, pr)
}

func TestChecksMergesRunsAndStatuses(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": jsonReply(map[string]any{"total_count": 2, "check_runs": []any{
			map[string]any{"id": 88, "name": "build / test", "status": "completed", "conclusion": "failure",
				"app": map[string]any{"slug": "github-actions"}, "details_url": "https://github.com/o/r/actions/runs/77/job/88",
				"output": map[string]any{"summary": "1 test failed"}},
			map[string]any{"id": 5, "name": "codecov", "status": "in_progress", "conclusion": nil,
				"app": map[string]any{"slug": "codecov"}, "details_url": "https://codecov.io/x"},
		}}),
		"GET /repos/o/r/commits/h1/status": jsonReply(map[string]any{"state": "pending", "statuses": []any{
			map[string]any{"context": "jenkins", "state": "pending", "description": "running"},
		}}),
	})
	checks, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	require.Len(t, checks, 3)
	assert.Equal(t, ports.CheckResult{Name: "build / test", Completed: true, Conclusion: "failure", Actions: true, JobID: 88, RunID: 77, Summary: "1 test failed"}, checks[0])
	assert.False(t, checks[1].Completed)
	assert.False(t, checks[1].Actions)
	assert.Equal(t, ports.CheckResult{Name: "jenkins", Completed: false, Conclusion: "", Summary: "running"}, checks[2])
}

func TestChecksPaginates(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": func(w http.ResponseWriter, r *http.Request) {
			n := 100
			if r.URL.Query().Get("page") == "2" {
				n = 1
			}
			runs := make([]any, n)
			for i := range runs {
				runs[i] = map[string]any{"id": i, "name": fmt.Sprintf("c%d", i), "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "x"}}
			}
			jsonReply(map[string]any{"total_count": 101, "check_runs": runs})(w, r)
		},
		"GET /repos/o/r/commits/h1/status": jsonReply(map[string]any{"state": "success", "statuses": []any{}}),
	})
	checks, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	assert.Len(t, checks, 101)
}

func TestChecksUsesETag(t *testing.T) {
	calls := 0
	s, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.Header.Get("If-None-Match") == `"e1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"e1"`)
			jsonReply(map[string]any{"total_count": 1, "check_runs": []any{
				map[string]any{"id": 1, "name": "c", "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "x"}},
			}})(w, r)
		},
		"GET /repos/o/r/commits/h1/status": jsonReply(map[string]any{"state": "success", "statuses": []any{}}),
	})
	first, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	second, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Equal(t, 2, calls)
	s.mu.Lock()
	defer s.mu.Unlock()
	var sawConditional bool
	for _, r := range s.requests {
		if r.Header.Get("If-None-Match") == `"e1"` {
			sawConditional = true
		}
	}
	assert.True(t, sawConditional)
}

func TestJobLogFollowsRedirect(t *testing.T) {
	var authAtTarget string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authAtTarget = r.Header.Get("Authorization")
		w.Write([]byte("line 1\nFAIL x\n"))
	}))
	defer target.Close()
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/actions/jobs/88/logs": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/signed-log", http.StatusFound)
		},
	})
	log, err := o.JobLog(context.Background(), 88)
	require.NoError(t, err)
	assert.Equal(t, "line 1\nFAIL x\n", log)
	assert.Empty(t, authAtTarget, "the token must not reach the log storage host")
}

func TestFetchFileAtRef(t *testing.T) {
	var ref string
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/contents/src/A.java": func(w http.ResponseWriter, r *http.Request) {
			ref = r.URL.Query().Get("ref")
			jsonReply(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte("class A {}"))})(w, r)
		},
	})
	got, err := o.FetchFileAt(context.Background(), "src/A.java", "e4d91a0")
	require.NoError(t, err)
	assert.Equal(t, "class A {}", got)
	assert.Equal(t, "e4d91a0", ref)
}

func TestPRFiles(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/pulls/57/files": jsonReply([]any{map[string]any{"filename": "src/A.java", "patch": "@@ -1 +1 @@"}}),
	})
	files, err := o.PRFiles(context.Background(), 57)
	require.NoError(t, err)
	assert.Equal(t, []ports.PRFile{{Path: "src/A.java", Patch: "@@ -1 +1 @@"}}, files)
}

func TestBranchHead(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/git/ref/heads/main": jsonReply(map[string]any{"object": map[string]any{"sha": "base1"}}),
	})
	sha, err := o.BranchHead(context.Background(), "main")
	require.NoError(t, err)
	assert.Equal(t, "base1", sha)
}

var _ ports.CIHost = (*github.PROpener)(nil)

func decodeBody(r *http.Request) map[string]any {
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	return body
}

func TestRerunFailedJobs(t *testing.T) {
	called := false
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"POST /repos/o/r/actions/runs/77/rerun-failed-jobs": func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusCreated)
		},
	})
	require.NoError(t, o.RerunFailedJobs(context.Background(), 77))
	assert.True(t, called)
}

func TestComment(t *testing.T) {
	var got map[string]any
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"POST /repos/o/r/issues/57/comments": func(w http.ResponseWriter, r *http.Request) {
			got = decodeBody(r)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte("{}"))
		},
	})
	require.NoError(t, o.Comment(context.Background(), 57, "hello"))
	assert.Equal(t, "hello", got["body"])
}

func TestUpdatePRBody(t *testing.T) {
	var got map[string]any
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"PATCH /repos/o/r/pulls/57": func(w http.ResponseWriter, r *http.Request) {
			got = decodeBody(r)
			w.Write([]byte("{}"))
		},
	})
	require.NoError(t, o.UpdatePRBody(context.Background(), 57, "new body"))
	assert.Equal(t, "new body", got["body"])
}

func pushRoutes(refStatus int, captured map[string]map[string]any) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /repos/o/r/git/commits/p1": jsonReply(map[string]any{"tree": map[string]any{"sha": "t1"}}),
		"POST /repos/o/r/git/trees": func(w http.ResponseWriter, r *http.Request) {
			captured["tree"] = decodeBody(r)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"sha":"t2"}`))
		},
		"POST /repos/o/r/git/commits": func(w http.ResponseWriter, r *http.Request) {
			captured["commit"] = decodeBody(r)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"sha":"c2"}`))
		},
		"PATCH /repos/o/r/git/refs/heads/bug/x": func(w http.ResponseWriter, r *http.Request) {
			captured["ref"] = decodeBody(r)
			w.WriteHeader(refStatus)
			w.Write([]byte("{}"))
		},
	}
}

func TestPushCommitFastForward(t *testing.T) {
	captured := map[string]map[string]any{}
	_, o := newCIServer(t, pushRoutes(http.StatusOK, captured))
	sha, err := o.PushCommit(context.Background(), "bug/x", "p1", map[string]string{"src/A.java": "class A {}"}, "fix(ci): tailfix attempt 1/3 — x")
	require.NoError(t, err)
	assert.Equal(t, "c2", sha)
	assert.Equal(t, "t1", captured["tree"]["base_tree"])
	assert.Equal(t, []any{"p1"}, captured["commit"]["parents"])
	assert.Equal(t, "fix(ci): tailfix attempt 1/3 — x", captured["commit"]["message"])
	assert.Equal(t, "c2", captured["ref"]["sha"])
	assert.Equal(t, false, captured["ref"]["force"])
}

func TestPushCommitRejectsNonFastForward(t *testing.T) {
	_, o := newCIServer(t, pushRoutes(http.StatusUnprocessableEntity, map[string]map[string]any{}))
	_, err := o.PushCommit(context.Background(), "bug/x", "p1", map[string]string{"src/A.java": "x"}, "m")
	assert.ErrorIs(t, err, ports.ErrNotFastForward)
}

func TestCIReadErrorsAreTyped(t *testing.T) {
	fail := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/pulls/1":                           fail,
		"GET /repos/o/r/commits/h1/check-runs":             fail,
		"GET /repos/o/r/actions/jobs/9/logs":               fail,
		"GET /repos/o/r/commits/h2/check-runs":             jsonReply(map[string]any{"total_count": 0, "check_runs": []any{}}),
		"GET /repos/o/r/commits/h2/status":                 fail,
		"GET /repos/o/r/pulls/1/files":                     fail,
		"POST /repos/o/r/issues/1/comments":                fail,
		"POST /repos/o/r/actions/runs/7/rerun-failed-jobs": fail,
	})
	ctx := context.Background()
	_, err := o.GetPR(ctx, 1)
	assert.Contains(t, err.Error(), "502")
	_, err = o.Checks(ctx, "h1")
	assert.Contains(t, err.Error(), "502")
	_, err = o.Checks(ctx, "h2")
	assert.Contains(t, err.Error(), "502", "a failing status read fails the whole check read")
	_, err = o.JobLog(ctx, 9)
	assert.Contains(t, err.Error(), "502")
	_, err = o.PRFiles(ctx, 1)
	assert.Error(t, err)
	assert.Error(t, o.Comment(ctx, 1, "x"))
	assert.Error(t, o.RerunFailedJobs(ctx, 7))
	_, err = o.BranchHead(ctx, "missing")
	assert.Error(t, err)
	_, err = o.FetchFileAt(ctx, "src/Missing.java", "sha")
	assert.ErrorIs(t, err, ports.ErrFileNotFound)
}

func TestPushCommitRejectsNonUTF8(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{})
	_, err := o.PushCommit(context.Background(), "b", "p", map[string]string{"a.java": "caf\xe9"}, "m")
	assert.ErrorContains(t, err, "UTF-8")
}

func TestJobLogKeepsOnlyTheTail(t *testing.T) {
	defer github.SetMaxJobLogBytes(1000)()
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/actions/jobs/9/logs": func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(strings.Repeat("a", 5000) + "FAIL at the end"))
		},
	})
	log, err := o.JobLog(context.Background(), 9)
	require.NoError(t, err)
	assert.Len(t, log, 1000)
	assert.True(t, strings.HasSuffix(log, "FAIL at the end"))
}

func TestChecksPaginatesStatuses(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": jsonReply(map[string]any{"total_count": 0, "check_runs": []any{}}),
		"GET /repos/o/r/commits/h1/status": func(w http.ResponseWriter, r *http.Request) {
			n, state := 100, "success"
			if r.URL.Query().Get("page") == "2" {
				n, state = 1, "failure"
			}
			statuses := make([]any, n)
			for i := range statuses {
				statuses[i] = map[string]any{"context": fmt.Sprintf("s%d", i), "state": state}
			}
			jsonReply(map[string]any{"total_count": 101, "statuses": statuses})(w, r)
		},
	})
	checks, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	require.Len(t, checks, 101)
	assert.Equal(t, "failure", checks[100].Conclusion)
}

func TestJobLogMissingIsEmpty(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		_, o := newCIServer(t, map[string]http.HandlerFunc{
			"GET /repos/o/r/actions/jobs/9/logs": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) },
		})
		log, err := o.JobLog(context.Background(), 9)
		require.NoError(t, err, "an expired log must not block the watch")
		assert.Empty(t, log)
	}
}

func TestPushCommitKeepsExecutableBit(t *testing.T) {
	captured := map[string]map[string]any{}
	routes := pushRoutes(http.StatusOK, captured)
	routes["GET /repos/o/r/git/trees/main"] = jsonReply(map[string]any{"tree": []any{
		map[string]any{"path": "bin/run.py", "type": "blob", "mode": "100755"},
		map[string]any{"path": "a.py", "type": "blob", "mode": "100644"},
		map[string]any{"path": "link.py", "type": "blob", "mode": "120000"},
	}})
	_, o := newCIServer(t, routes)
	paths, _, err := o.ListFiles(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"bin/run.py", "a.py"}, paths, "symlinks are not editable files")
	_, err = o.PushCommit(context.Background(), "bug/x", "p1", map[string]string{"bin/run.py": "x", "a.py": "y"}, "m")
	require.NoError(t, err)
	entries := captured["tree"]["tree"].([]any)
	assert.Equal(t, "100644", entries[0].(map[string]any)["mode"])
	assert.Equal(t, "100755", entries[1].(map[string]any)["mode"])
}

func TestDedupLookupsAreRetried(t *testing.T) {
	calls := 0
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/issues/7": func(w http.ResponseWriter, r *http.Request) {
			if calls++; calls == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			jsonReply(map[string]any{"number": 7, "state": "open"})(w, r)
		},
	})
	o.WithResilience(resilience.Config{Retry: resilience.RetryConfig{Enabled: true, MaxRetries: 2, InitialDelay: time.Millisecond}})
	items, err := o.GetItems(context.Background(), []int{7})
	require.NoError(t, err)
	assert.Len(t, items, 1)
}

func TestErrorsCarryGitHubMessage(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/pulls/1/files": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
		},
	})
	_, err := o.PRFiles(context.Background(), 1)
	assert.ErrorContains(t, err, "403: Resource not accessible")
}

// GitHub creates the check run of a job with needs: only when the job is ready,
// so green check runs alone do not mean the workflow is done.
func TestChecksReportUnfinishedWorkflowRuns(t *testing.T) {
	green := jsonReply(map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"name": "build", "status": "completed", "conclusion": "success"}}})
	var query string
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": green,
		"GET /repos/o/r/commits/h1/status":     jsonReply(map[string]any{"statuses": []any{}}),
		"GET /repos/o/r/actions/runs": func(w http.ResponseWriter, r *http.Request) {
			query = r.URL.Query().Get("head_sha")
			jsonReply(map[string]any{"total_count": 2, "workflow_runs": []any{
				map[string]any{"id": 7, "name": "ci", "status": "in_progress"},
				map[string]any{"id": 8, "name": "lint", "status": "completed", "conclusion": "success"},
			}})(w, r)
		},
	})
	checks, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	assert.Equal(t, "h1", query)
	require.Len(t, checks, 2)
	assert.Equal(t, ports.CheckResult{Name: "ci"}, checks[1])
}

func TestChecksWorkWithoutActionsAccess(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": jsonReply(map[string]any{"check_runs": []any{map[string]any{"name": "b", "status": "completed", "conclusion": "success"}}}),
		"GET /repos/o/r/commits/h1/status":     jsonReply(map[string]any{"statuses": []any{}}),
		"GET /repos/o/r/actions/runs":          func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
	})
	checks, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	assert.Len(t, checks, 1)
}

func TestChecksDoNotMistakeARateLimitForMissingAccess(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": jsonReply(map[string]any{"check_runs": []any{map[string]any{"name": "b", "status": "completed", "conclusion": "success"}}}),
		"GET /repos/o/r/commits/h1/status":     jsonReply(map[string]any{"statuses": []any{}}),
		"GET /repos/o/r/actions/runs": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for user ID 1."}`)
		},
	})
	_, err := o.Checks(context.Background(), "h1")
	assert.Error(t, err, "CI must not be reported as passed")
}

// noChecksAccess is GitHub's answer to every fine-grained token: they cannot be
// given access to the Checks API.
func noChecksAccess(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusForbidden)
	w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
}

func TestChecksFallBackToActionsJobs(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": noChecksAccess,
		"GET /repos/o/r/actions/runs": func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "h1", r.URL.Query().Get("head_sha"))
			jsonReply(map[string]any{"total_count": 3, "workflow_runs": []any{
				map[string]any{"id": 77, "name": "ci", "status": "completed", "conclusion": "failure"},
				map[string]any{"id": 78, "name": "deploy", "status": "in_progress", "conclusion": nil},
				map[string]any{"id": 79, "name": "broken.yml", "status": "completed", "conclusion": "startup_failure"},
			}})(w, r)
		},
		"GET /repos/o/r/actions/runs/77/jobs": jsonReply(map[string]any{"total_count": 1, "jobs": []any{
			map[string]any{"id": 88, "name": "test", "status": "completed", "conclusion": "failure"},
		}}),
		"GET /repos/o/r/actions/runs/78/jobs": jsonReply(map[string]any{"total_count": 1, "jobs": []any{
			map[string]any{"id": 89, "name": "build", "status": "queued", "conclusion": nil},
		}}),
		"GET /repos/o/r/actions/runs/79/jobs": jsonReply(map[string]any{"total_count": 0, "jobs": []any{}}),
		"GET /repos/o/r/commits/h1/status": jsonReply(map[string]any{"statuses": []any{
			map[string]any{"context": "jenkins", "state": "success"},
		}}),
	})
	checks, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	assert.Equal(t, []ports.CheckResult{
		{Name: "test", Completed: true, Conclusion: "failure", Actions: true, JobID: 88, RunID: 77},
		{Name: "build", Actions: true, JobID: 89, RunID: 78},
		{Name: "broken.yml", Completed: true, Conclusion: "startup_failure"},
		{Name: "jenkins", Completed: true, Conclusion: "success"},
		{Name: "deploy"},
	}, checks)
}

func TestChecksPaginateActionsJobs(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": noChecksAccess,
		"GET /repos/o/r/actions/runs": jsonReply(map[string]any{"workflow_runs": []any{
			map[string]any{"id": 77, "name": "ci", "status": "completed", "conclusion": "failure"},
		}}),
		"GET /repos/o/r/actions/runs/77/jobs": func(w http.ResponseWriter, r *http.Request) {
			n, conclusion := 100, "success"
			if r.URL.Query().Get("page") == "2" {
				n, conclusion = 1, "failure"
			}
			jobs := make([]any, n)
			for i := range jobs {
				jobs[i] = map[string]any{"id": i + 1, "name": fmt.Sprintf("j%d", i), "status": "completed", "conclusion": conclusion}
			}
			jsonReply(map[string]any{"total_count": 101, "jobs": jobs})(w, r)
		},
		"GET /repos/o/r/commits/h1/status": jsonReply(map[string]any{"statuses": []any{}}),
	})
	checks, err := o.Checks(context.Background(), "h1")
	require.NoError(t, err)
	require.Len(t, checks, 101)
	assert.Equal(t, "failure", checks[100].Conclusion)
}

// Without any access to CI, "no checks" would be read as "nothing to wait for".
func TestChecksFailWithoutChecksAndActionsAccess(t *testing.T) {
	_, o := newCIServer(t, map[string]http.HandlerFunc{
		"GET /repos/o/r/commits/h1/check-runs": noChecksAccess,
		"GET /repos/o/r/actions/runs":          noChecksAccess,
		"GET /repos/o/r/commits/h1/status":     jsonReply(map[string]any{"statuses": []any{}}),
	})
	_, err := o.Checks(context.Background(), "h1")
	assert.ErrorContains(t, err, "403")
	assert.ErrorContains(t, err, "Actions")
}
