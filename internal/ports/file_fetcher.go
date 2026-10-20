package ports

import "context"

type FileFetcher interface {
	FetchFile(ctx context.Context, path string) (string, error)
}
