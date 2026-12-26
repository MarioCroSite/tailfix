package ciwatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

// scriptedLLM answers by schema name; Patch and CIClassification replies are
// consumed in order (the last one repeats). A reply may be an error.
type scriptedLLM struct {
	mu       sync.Mutex
	replies  map[string][]any
	used     map[string]int
	requests []ports.LLMRequest
}

func newLLM() *scriptedLLM { return &scriptedLLM{replies: map[string][]any{}, used: map[string]int{}} }

func (s *scriptedLLM) on(schema string, replies ...any) *scriptedLLM {
	s.replies[schema] = append(s.replies[schema], replies...)
	return s
}

func (s *scriptedLLM) Complete(_ context.Context, req ports.LLMRequest) (ports.LLMResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	list := s.replies[req.SchemaName]
	if len(list) == 0 {
		return ports.LLMResponse{}, errors.New("no scripted reply for " + req.SchemaName)
	}
	item := list[min(s.used[req.SchemaName], len(list)-1)]
	s.used[req.SchemaName]++
	if err, ok := item.(error); ok {
		return ports.LLMResponse{}, err
	}
	b, _ := json.Marshal(item)
	return ports.LLMResponse{Content: string(b)}, nil
}

func (s *scriptedLLM) calls(schema string) []ports.LLMRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ports.LLMRequest
	for _, r := range s.requests {
		if r.SchemaName == schema {
			out = append(out, r)
		}
	}
	return out
}

// fakeHost is a scriptable ports.CIHost.
type fakeHost struct {
	mu         sync.Mutex
	prs        []ports.PRState // GetPR replies in order (the last repeats)
	prCalls    int
	checks     map[string][]ports.CheckResult
	branchHead map[string]string
	prFiles    []ports.PRFile
	logs       map[int64]string
	files      map[string]string // path → content (any ref)
	fetches    []string          // "path@ref"
	reruns     []int64
	comments   []string
	bodies     []string
	pushes     []push
	pushErr    error
	pushSHA    string
	prErr      error
	checksErr  error
	commentErr error
	respectCtx bool // fail calls whose context has ended
}

type push struct {
	branch, parent, message string
	files                   map[string]string
}

func (f *fakeHost) GetPR(context.Context, int) (ports.PRState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.prErr != nil {
		return ports.PRState{}, f.prErr
	}
	pr := f.prs[min(f.prCalls, len(f.prs)-1)]
	f.prCalls++
	return pr, nil
}

func (f *fakeHost) Checks(_ context.Context, sha string) ([]ports.CheckResult, error) {
	if f.checksErr != nil {
		return nil, f.checksErr
	}
	return f.checks[sha], nil
}

func (f *fakeHost) BranchHead(_ context.Context, b string) (string, error) {
	return f.branchHead[b], nil
}
func (f *fakeHost) PRFiles(context.Context, int) ([]ports.PRFile, error) { return f.prFiles, nil }
func (f *fakeHost) JobLog(_ context.Context, id int64) (string, error)   { return f.logs[id], nil }

func (f *fakeHost) FetchFileAt(_ context.Context, path, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches = append(f.fetches, path+"@"+ref)
	c, ok := f.files[path]
	if !ok {
		return "", ports.ErrFileNotFound
	}
	return c, nil
}

func (f *fakeHost) RerunFailedJobs(_ context.Context, id int64) error {
	f.reruns = append(f.reruns, id)
	return nil
}

func (f *fakeHost) Comment(ctx context.Context, _ int, body string) error {
	if f.respectCtx && ctx.Err() != nil {
		return ctx.Err()
	}
	if f.commentErr != nil {
		return f.commentErr
	}
	f.comments = append(f.comments, body)
	return nil
}

func (f *fakeHost) UpdatePRBody(_ context.Context, _ int, body string) error {
	f.bodies = append(f.bodies, body)
	return nil
}

func (f *fakeHost) PushCommit(_ context.Context, branch, parent string, files map[string]string, msg string) (string, error) {
	f.pushes = append(f.pushes, push{branch, parent, msg, files})
	if f.pushErr != nil {
		return "", f.pushErr
	}
	return f.pushSHA, nil
}

var _ ports.CIHost = (*fakeHost)(nil)

func watchFixture() domain.CIWatch {
	return domain.CIWatch{Repo: "o/r", PRNumber: 57, Signature: "3f9a1c7d20be4e81", Branch: "bug/T-3f9a1c-x",
		LastSHA: "sha1", State: domain.WatchWatching}
}
