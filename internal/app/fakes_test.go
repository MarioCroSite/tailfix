package app_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	e2eFilePath     = "src/main/java/com/example/UserService.java"
	e2eFileContent  = "class UserService {\n  String name(User user) {\n    return user.getName();\n  }\n}\n"
	e2eStackTrace   = "java.lang.NullPointerException: user is null\n\tat com.example.UserService.getUser(UserService.java:42)"
	e2eOrderPath    = "src/main/java/com/example/OrderService.java"
	e2eOrderContent = "class OrderService {\n  void place(Order o) {\n    o.submit();\n  }\n}\n"
	e2eOrderTrace   = "java.lang.NullPointerException: order is null\n\tat com.example.OrderService.place(OrderService.java:3)"
)

// fakeLoki serves queued entries once each, whatever the query range.
type fakeLoki struct {
	mu      sync.Mutex
	seq     int64
	pending [][]string
}

func (f *fakeLoki) queue(msg string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := 0; i < n; i++ {
		f.seq++
		ts := strconv.FormatInt(time.Now().UnixNano()+f.seq, 10)
		f.pending = append(f.pending, []string{ts, msg})
	}
}

func (f *fakeLoki) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	values := f.pending
	f.pending = nil
	f.mu.Unlock()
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
	return editsReplyFor(e2eFilePath, oldText, newText)
}

func editsReplyFor(path, oldText, newText string) patchReply {
	return patchReply{input: map[string]any{
		"edits":    []map[string]any{{"path": path, "old_text": oldText, "new_text": newText}},
		"pr_title": "fix: guard against null",
		"pr_body":  "Adds a null check.",
	}}
}

// fakeAnthropic answers /v1/messages by tool_choice name. With no scripted
// patches it fixes whichever known file the prompt is about.
type fakeAnthropic struct {
	mu            sync.Mutex
	patches       []patchReply
	notActionable bool
	calls         map[string]int
}

func (f *fakeAnthropic) callCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *fakeAnthropic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		ToolChoice struct {
			Name string `json:"name"`
		} `json:"tool_choice"`
	}
	json.Unmarshal(raw, &req) //nolint:errcheck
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
		input = map[string]any{"actionable": !f.notActionable, "severity": "high", "summary": "NPE in UserService"}
	case "Analysis":
		input = map[string]any{"root_cause": "value may be null", "affected_files": []string{}, "plan": "guard against null"}
	case "Patch":
		var reply patchReply
		switch {
		case len(f.patches) > 0:
			reply = f.patches[min(n, len(f.patches)-1)]
		case strings.Contains(string(raw), e2eOrderPath):
			reply = editsReplyFor(e2eOrderPath, "o.submit();", "if (o != null) o.submit();")
		default:
			reply = editsReply("return user.getName();", "return user == null ? null : user.getName();")
		}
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

// ghItem is a PR or issue held by fakeGitHub.
type ghItem struct {
	number int
	isPR   bool
	head   string
	title  string
	body   string
	labels []string
	open   bool
	merged bool
}

// fakeGitHub keeps PR, issue, label and ref state for the REST calls tailfix makes.
type fakeGitHub struct {
	mu          sync.Mutex
	treeCalls   int
	tree        []map[string]any
	items       []*ghItem
	labels      map[string]bool
	refs        map[string]bool
	prOpened    chan struct{}
	issueOpened chan struct{}
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		labels: map[string]bool{}, refs: map[string]bool{},
		prOpened: make(chan struct{}, 10), issueOpened: make(chan struct{}, 10),
	}
}

var e2eFiles = map[string]string{e2eFilePath: e2eFileContent, e2eOrderPath: e2eOrderContent}

func (f *fakeGitHub) snapshot() (treeCalls int, tree []map[string]any, prs []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, it := range f.items {
		if it.isPR {
			prs = append(prs, map[string]any{"number": it.number, "head": it.head, "title": it.title, "body": it.body,
				"labels": append([]string(nil), it.labels...), "draft": true})
		}
	}
	return f.treeCalls, f.tree, prs
}

func (f *fakeGitHub) issues() []ghItem {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ghItem
	for _, it := range f.items {
		if !it.isPR {
			out = append(out, *it)
		}
	}
	return out
}

func (f *fakeGitHub) markMerged(number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, it := range f.items {
		if it.number == number {
			it.open, it.merged = false, true
		}
	}
}

func (f *fakeGitHub) itemJSON(it *ghItem) map[string]any {
	labels := []any{}
	for _, l := range it.labels {
		labels = append(labels, map[string]any{"name": l})
	}
	state := "closed"
	if it.open {
		state = "open"
	}
	out := map[string]any{
		"number": it.number, "html_url": "https://github.com/o/r/" + strconv.Itoa(it.number),
		"body": it.body, "state": state, "labels": labels, "created_at": "2026-10-25T10:00:00Z",
	}
	if it.isPR {
		pr := map[string]any{"merged_at": nil}
		if it.merged {
			pr["merged_at"] = "2026-10-25T11:00:00Z"
		}
		out["pull_request"] = pr
	}
	return out
}

func stringsOf(v any) []string {
	var out []string
	if list, ok := v.([]any); ok {
		for _, x := range list {
			out = append(out, x.(string))
		}
	}
	return out
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	path := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
	get, post := r.Method == http.MethodGet, r.Method == http.MethodPost
	switch {
	case get && strings.HasPrefix(path, "/contents/"):
		content, ok := e2eFiles[strings.TrimPrefix(path, "/contents/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enc.Encode(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}) //nolint:errcheck
	case get && path == "/git/trees/main":
		var tree []any
		for p := range e2eFiles {
			tree = append(tree, map[string]any{"path": p, "type": "blob"})
		}
		enc.Encode(map[string]any{"tree": tree, "truncated": false}) //nolint:errcheck
	case get && path == "/git/ref/heads/main":
		enc.Encode(map[string]any{"object": map[string]string{"sha": "base-sha"}}) //nolint:errcheck
	case get && path == "/git/commits/base-sha":
		enc.Encode(map[string]any{"tree": map[string]string{"sha": "base-tree"}}) //nolint:errcheck
	case post && path == "/git/trees":
		f.treeCalls++
		for _, e := range body["tree"].([]any) {
			f.tree = append(f.tree, e.(map[string]any))
		}
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": "new-tree"}) //nolint:errcheck
	case post && path == "/git/commits":
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": "new-commit"}) //nolint:errcheck
	case post && path == "/git/refs":
		ref := body["ref"].(string)
		if f.refs[ref] {
			w.WriteHeader(http.StatusUnprocessableEntity)
			enc.Encode(map[string]any{}) //nolint:errcheck
			return
		}
		f.refs[ref] = true
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{}) //nolint:errcheck
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/git/refs/heads/"):
		enc.Encode(map[string]any{}) //nolint:errcheck
	case get && path == "/pulls":
		head := strings.TrimPrefix(r.URL.Query().Get("head"), "o:")
		out := []any{}
		for _, it := range f.items {
			if it.isPR && it.open && it.head == head {
				out = append(out, f.itemJSON(it))
			}
		}
		enc.Encode(out) //nolint:errcheck
	case post && path == "/pulls":
		it := &ghItem{number: len(f.items) + 1, isPR: true, head: body["head"].(string), title: body["title"].(string),
			body: body["body"].(string), open: true}
		f.items = append(f.items, it)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(f.itemJSON(it)) //nolint:errcheck
		f.prOpened <- struct{}{}
	case get && strings.HasPrefix(path, "/labels/"):
		if !f.labels[strings.TrimPrefix(path, "/labels/")] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enc.Encode(map[string]any{}) //nolint:errcheck
	case post && path == "/labels":
		f.labels[body["name"].(string)] = true
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{}) //nolint:errcheck
	case post && strings.HasPrefix(path, "/issues/") && strings.HasSuffix(path, "/labels"):
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/issues/"), "/labels"))
		for _, it := range f.items {
			if it.number == n {
				it.labels = append(it.labels, stringsOf(body["labels"])...)
			}
		}
		enc.Encode([]any{}) //nolint:errcheck
	case get && path == "/issues":
		out := []any{}
		if r.URL.Query().Get("page") == "1" {
			label := r.URL.Query().Get("labels")
			for _, it := range f.items {
				for _, l := range it.labels {
					if l == label {
						out = append(out, f.itemJSON(it))
						break
					}
				}
			}
		}
		enc.Encode(out) //nolint:errcheck
	case get && strings.HasPrefix(path, "/issues/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(path, "/issues/"))
		for _, it := range f.items {
			if it.number == n {
				enc.Encode(f.itemJSON(it)) //nolint:errcheck
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case post && path == "/issues":
		it := &ghItem{number: len(f.items) + 1, title: body["title"].(string), body: body["body"].(string),
			labels: stringsOf(body["labels"]), open: true}
		f.items = append(f.items, it)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(f.itemJSON(it)) //nolint:errcheck
		f.issueOpened <- struct{}{}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
