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

// fakeAnthropic answers /v1/messages by the requested output schema. With no scripted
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
		ToolChoice   any `json:"tool_choice"`
		OutputConfig struct {
			Format struct {
				Schema struct {
					Properties map[string]any `json:"properties"`
				} `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	json.Unmarshal(raw, &req) //nolint:errcheck
	if req.ToolChoice != nil {
		// Like Claude 5.5+ models, which do not support forced tool use.
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	name := ""
	for property, schema := range map[string]string{
		"actionable": "TriageResult", "root_cause": "Analysis", "edits": "Patch",
		"caused_by_change": "CIClassification", "suggestion": "CISuggestion",
	} {
		if _, ok := req.OutputConfig.Format.Schema.Properties[property]; ok {
			name = schema
		}
	}

	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	n := f.calls[name]
	f.calls[name]++
	f.mu.Unlock()

	stop := "end_turn"
	var input map[string]any
	switch name {
	case "TriageResult":
		input = map[string]any{"actionable": !f.notActionable, "severity": "high", "summary": "NPE in UserService"}
	case "Analysis":
		input = map[string]any{"root_cause": "value may be null", "affected_files": []string{}, "plan": "guard against null"}
	case "CIClassification":
		input = map[string]any{"caused_by_change": true, "cause": "UserServiceTest expects unknown for null"}
	case "CISuggestion":
		input = map[string]any{"suggestion": "Decide what name() should return for a missing user."}
	case "Patch":
		var reply patchReply
		switch {
		case strings.Contains(string(raw), "Your earlier pull request broke CI"):
			reply = editsReply("return user == null ? null : user.getName();", "return user == null ? \"unknown\" : user.getName();")
			reply.input["pr_title"] = "return unknown for a null user"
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
	text, _ := json.Marshal(input)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
		"stop_reason": stop,
		"content":     []map[string]any{{"type": "thinking", "thinking": ""}, {"type": "text", "text": string(text)}},
	})
}

// ghItem is a PR or issue held by fakeGitHub.
type ghItem struct {
	number  int
	isPR    bool
	head    string
	headSHA string
	title   string
	body    string
	labels  []string
	open    bool
	merged  bool
}

// fakeGitHub keeps PR, issue, label and ref state for the REST calls tailfix makes.
type fakeGitHub struct {
	mu          sync.Mutex
	treeCalls   int
	tree        []map[string]any
	items       []*ghItem
	labels      map[string]bool
	refs        map[string]string // branch → sha
	prOpened    chan struct{}
	issueOpened chan struct{}

	trees      map[string]map[string]string // tree sha → path → content
	commitTree map[string]string            // commit sha → tree sha
	nextSHA    int
	checkRuns  map[string][]any // commit sha → check runs JSON
	jobLogs    map[string]string
	comments   []string
	ciPushes   []string // commit messages pushed onto an existing branch
	reruns     int
	commitMsgs map[string]string
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		labels: map[string]bool{}, refs: map[string]string{},
		prOpened: make(chan struct{}, 10), issueOpened: make(chan struct{}, 10),
		trees: map[string]map[string]string{"base-tree": e2eFiles}, commitTree: map[string]string{"base-sha": "base-tree"},
		checkRuns: map[string][]any{}, jobLogs: map[string]string{}, commitMsgs: map[string]string{},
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

// setChecks scripts the check runs reported for a commit.
func (f *fakeGitHub) setChecks(sha string, runs ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkRuns[sha] = runs
}

func actionsRun(id int, conclusion string) map[string]any {
	return map[string]any{"id": id, "name": "build / test", "status": "completed", "conclusion": conclusion,
		"app": map[string]any{"slug": "github-actions"}, "details_url": "https://github.com/o/r/actions/runs/7/job/" + strconv.Itoa(id)}
}

func (f *fakeGitHub) ciState() (comments, pushes []string, bodies []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, it := range f.items {
		if it.isPR {
			bodies = append(bodies, it.body)
		}
	}
	return append([]string(nil), f.comments...), append([]string(nil), f.ciPushes...), bodies
}

func (f *fakeGitHub) fileAt(ref, path string) (string, bool) {
	files := e2eFiles
	if tree, ok := f.commitTree[ref]; ok {
		files = f.trees[tree]
	}
	c, ok := files[path]
	return c, ok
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
		"draft": it.open && it.isPR, "merged": it.merged,
		"head": map[string]any{"sha": it.headSHA}, "base": map[string]any{"ref": "main"},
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
		content, ok := f.fileAt(r.URL.Query().Get("ref"), strings.TrimPrefix(path, "/contents/"))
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
	case get && strings.HasPrefix(path, "/git/commits/"):
		tree, ok := f.commitTree[strings.TrimPrefix(path, "/git/commits/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enc.Encode(map[string]any{"tree": map[string]string{"sha": tree}}) //nolint:errcheck
	case get && strings.HasPrefix(path, "/git/ref/heads/") && path != "/git/ref/heads/main":
		sha, ok := f.refs[strings.TrimPrefix(path, "/git/ref/heads/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enc.Encode(map[string]any{"object": map[string]string{"sha": sha}}) //nolint:errcheck
	case post && path == "/git/trees":
		f.treeCalls++
		files := map[string]string{}
		for p, c := range f.trees[body["base_tree"].(string)] {
			files[p] = c
		}
		for _, e := range body["tree"].([]any) {
			entry := e.(map[string]any)
			f.tree = append(f.tree, entry)
			files[entry["path"].(string)] = entry["content"].(string)
		}
		f.nextSHA++
		sha := "t" + strconv.Itoa(f.nextSHA)
		f.trees[sha] = files
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": sha}) //nolint:errcheck
	case post && path == "/git/commits":
		f.nextSHA++
		sha := "c" + strconv.Itoa(f.nextSHA)
		f.commitTree[sha] = body["tree"].(string)
		f.commitMsgs[sha] = body["message"].(string)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{"sha": sha}) //nolint:errcheck
	case post && path == "/git/refs":
		ref := strings.TrimPrefix(body["ref"].(string), "refs/heads/")
		if _, exists := f.refs[ref]; exists {
			w.WriteHeader(http.StatusUnprocessableEntity)
			enc.Encode(map[string]any{}) //nolint:errcheck
			return
		}
		f.refs[ref] = body["sha"].(string)
		w.WriteHeader(http.StatusCreated)
		enc.Encode(map[string]any{}) //nolint:errcheck
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/git/refs/heads/"):
		branch := strings.TrimPrefix(path, "/git/refs/heads/")
		sha := body["sha"].(string)
		f.refs[branch] = sha
		if force, _ := body["force"].(bool); !force {
			f.ciPushes = append(f.ciPushes, f.commitMsgs[sha])
		}
		for _, it := range f.items {
			if it.isPR && it.head == branch {
				it.headSHA = sha
			}
		}
		enc.Encode(map[string]any{}) //nolint:errcheck
	case get && strings.HasSuffix(path, "/check-runs"):
		sha := strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs")
		runs := f.checkRuns[sha]
		enc.Encode(map[string]any{"total_count": len(runs), "check_runs": append([]any{}, runs...)}) //nolint:errcheck
	case get && strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/status"):
		enc.Encode(map[string]any{"state": "success", "statuses": []any{}}) //nolint:errcheck
	case get && strings.HasPrefix(path, "/actions/jobs/"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/actions/jobs/"), "/logs")
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(f.jobLogs[id])) //nolint:errcheck
	case post && strings.HasPrefix(path, "/actions/runs/"):
		f.reruns++
		w.WriteHeader(http.StatusCreated)
	case get && strings.HasPrefix(path, "/pulls/") && strings.HasSuffix(path, "/files"):
		enc.Encode([]any{map[string]any{"filename": e2eFilePath, "patch": "-    return user.getName();\n+    return user == null ? null : user.getName();"}}) //nolint:errcheck
	case get && strings.HasPrefix(path, "/pulls/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
		for _, it := range f.items {
			if it.isPR && it.number == n {
				enc.Encode(f.itemJSON(it)) //nolint:errcheck
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/pulls/"):
		n, _ := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
		for _, it := range f.items {
			if it.number == n {
				it.body = body["body"].(string)
			}
		}
		enc.Encode(map[string]any{}) //nolint:errcheck
	case post && strings.HasPrefix(path, "/issues/") && strings.HasSuffix(path, "/comments"):
		f.comments = append(f.comments, body["body"].(string))
		w.WriteHeader(http.StatusCreated)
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
		head := body["head"].(string)
		it := &ghItem{number: len(f.items) + 1, isPR: true, head: head, headSHA: f.refs[head], title: body["title"].(string),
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
