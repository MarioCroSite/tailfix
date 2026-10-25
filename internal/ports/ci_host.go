package ports

import (
	"context"
	"errors"
)

// ErrNotFastForward means the branch moved since tailfix's last commit.
var ErrNotFastForward = errors.New("branch moved: not a fast-forward")

// PRState is what CI watching needs to know about a pull request.
type PRState struct {
	Draft, Open, Merged bool
	HeadSHA             string
	BaseRef             string
	Body                string
}

// CheckResult is one check run or legacy commit status on a commit.
type CheckResult struct {
	Name       string
	Completed  bool
	Conclusion string // success, failure, neutral, skipped, cancelled, timed_out, action_required, error
	Actions    bool   // a GitHub Actions job: its log can be read and it can be re-run
	JobID      int64
	RunID      int64
	Summary    string
}

// PRFile is one file changed by a pull request, with its unified diff.
type PRFile struct {
	Path  string
	Patch string
}

// CIHost reads and acts on the CI of a pull request.
type CIHost interface {
	GetPR(ctx context.Context, number int) (PRState, error)
	Checks(ctx context.Context, sha string) ([]CheckResult, error)
	BranchHead(ctx context.Context, branch string) (string, error)
	PRFiles(ctx context.Context, number int) ([]PRFile, error)
	JobLog(ctx context.Context, jobID int64) (string, error)
	FetchFileAt(ctx context.Context, path, ref string) (string, error)
	RerunFailedJobs(ctx context.Context, runID int64) error
	Comment(ctx context.Context, number int, body string) error
	UpdatePRBody(ctx context.Context, number int, body string) error
	// PushCommit commits files on top of parentSHA and moves branch to it
	// without forcing; ErrNotFastForward when the branch has moved.
	PushCommit(ctx context.Context, branch, parentSHA string, files map[string]string, message string) (string, error)
}
