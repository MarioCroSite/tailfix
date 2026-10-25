package ports

import "context"

// RepoTree lists the files of a repository's base branch.
type RepoTree interface {
	ListFiles(ctx context.Context) (paths []string, truncated bool, err error)
}
