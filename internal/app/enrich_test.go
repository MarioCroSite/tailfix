package app

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

type countingFetcher struct {
	files map[string]string
	calls []string
}

func (c *countingFetcher) FetchFile(_ context.Context, path string) (string, error) {
	c.calls = append(c.calls, path)
	if content, ok := c.files[path]; ok {
		return content, nil
	}
	return "", errors.New("not found")
}

func TestEnrichNilFetcher(t *testing.T) {
	assert.Nil(t, enrich(context.Background(), []string{"a.go"}, nil))
}

func TestEnrichFetchesResolvedFramesSkippingMisses(t *testing.T) {
	f := &countingFetcher{files: map[string]string{"src/A.java": "class A {}", "src/C.java": "class C {}"}}
	got := enrich(context.Background(), []string{"src/A.java", "src/B.java", "src/C.java"}, f)
	assert.Len(t, got, 2)
	assert.Equal(t, "src/A.java", got[0].Path)
	assert.Equal(t, "class C {}", got[1].Content)
}

func TestEnrichCapsFiles(t *testing.T) {
	files := map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"}
	f := &countingFetcher{files: files}
	got := enrich(context.Background(), []string{"a", "b", "c", "d"}, f)
	assert.Len(t, got, maxEnrichFiles)
	assert.Len(t, f.calls, maxEnrichFiles, "stops fetching once the cap is reached")
}
