package ports

import (
	"context"
	"errors"
)

// ErrFileNotFound is wrapped by FetchFile when the file does not exist.
var ErrFileNotFound = errors.New("file not found")

// FileFetcher reads files of the target repository.
type FileFetcher interface {
	FetchFile(ctx context.Context, path string) (string, error)
}
