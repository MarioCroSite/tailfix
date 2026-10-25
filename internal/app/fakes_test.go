package app_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	e2eFilePath    = "src/main/java/com/example/UserService.java"
	e2eFileContent = "class UserService {\n  String name(User user) {\n    return user.getName();\n  }\n}\n"
	e2eStackTrace  = "java.lang.NullPointerException: user is null\n\tat com.example.UserService.getUser(UserService.java:42)"
)

// fakeLoki returns one burst of error events on the first query, then nothing.
type fakeLoki struct {
	mu     sync.Mutex
	served bool
}

func (f *fakeLoki) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var values [][]string
	if !f.served {
		f.served = true
		for i := 0; i < 5; i++ {
			ts := strconv.FormatInt(time.Now().UnixNano()+int64(i), 10)
			values = append(values, []string{ts, e2eStackTrace})
		}
	}
	result := []any{}
	if len(values) > 0 {
		result = append(result, map[string]any{
			"stream": map[string]string{"service": "user-service", "level": "error"},
			"values": values,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
		"status": "success",
		"data":   map[string]any{"resultType": "streams", "result": result},
	})
}

// patchReply is one scripted Patch response from fakeAnthropic.
type patchReply struct {
	truncated bool
	input     map[string]any
}

func editsReply(oldText, newText string) patchReply {
	return patchReply{input: map[string]any{
		"edits":    []map[string]string{{"path": e2eFilePath, "old_text": oldText, "new_text": newText}},
		"pr_title": "fix: guard against null user",
		"pr_body":  "Adds a null check.",
	}}
}

// fakeAnthropic answers /v1/messages by tool_choice name.
type fakeAnthropic struct {
	mu      sync.Mutex
	patches []patchReply
	calls   map[string]int
}

func (f *fakeAnthropic) callCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *fakeAnthropic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ToolChoice struct {
			Name string `json:"name"`
		} `json:"tool_choice"`
	}
	json.NewDecoder(r.Body).Decode(&req) //nolint:errcheck
	name := req.ToolChoice.Name

	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	n := f.calls[name]
	f.calls[name]++
	f.mu.Unlock()

	stop := "tool_use"
	var input map[string]any
	switch name {
	case "TriageResult":
		input = map[string]any{"actionable": true, "severity": "high", "summary": "NPE in UserService"}
	case "Analysis":
		input = map[string]any{"root_cause": "user may be null", "affected_files": []string{e2eFilePath}, "plan": "guard against null"}
	case "Patch":
		reply := f.patches[min(n, len(f.patches)-1)]
		input = reply.input
		if reply.truncated {
			stop = "max_tokens"
			input = map[string]any{}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
		"stop_reason": stop,
		"content":     []map[string]any{{"type": "tool_use", "name": name, "input": input}},
	})
}

// fakeGitHub serves the Contents API for one file and the Git Data + Pulls API.
type fakeGitHub struct {
	mu        sync.Mutex
	treeCalls int
	tree      []map[string]any
	prs       []map[string]any
	prOpened  chan struct{}
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{prOpened: make(chan struct{}, 10)}
}

func (f *fakeGitHub) snapshot() (treeCalls int, tree []map[string]any, prs []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.treeCalls, f.tree, f.prs
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/contents/"+e2eFilePath):
		enc.Encode(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(e2eFileContent))}) //nolint:errcheck
	case r.Method == http.MethodGet && strings.Contains(path, "/contents/"):
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls"):
		enc.Encode([]any{}) //nolint:errcheck
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/ref/heads/main"):
		enc.Encode(map[string]any{"object": map[string]string{"sha": "base-sha"}}) //nolint:errcheck
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/git/commits/base-sha"):
		enc.Encode(map[string]any{"tree": map[string]string{"sha": "base-tree"}}) //nolint:errcheck
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/trees"):
		f.treeCalls++
		for _, e := range body["tree"].([]any) {
			f.tree = append(f.tree, e.(map[string]any))
		}
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": "new-tree"}) //nolint:errcheck
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/commits"):
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": "new-commit"}) //nolint:errcheck
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/git/refs"):
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{}) //nolint:errcheck
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/pulls"):
		f.prs = append(f.prs, body)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"html_url": "https://github.com/o/r/pull/1"}) //nolint:errcheck
		f.prOpened <- struct{}{}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
