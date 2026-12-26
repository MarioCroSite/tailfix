package memory_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/adapters/state/memory"
	"github.com/MarioCroSite/tailfix/internal/adapters/state/statetest"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

func TestMemoryContract(t *testing.T) {
	statetest.Run(t, func(*testing.T) ports.StateStore { return memory.New() })
}

func TestMemoryClose(t *testing.T) {
	if err := memory.New().Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryWatchesOrderedByRepoAndPR(t *testing.T) {
	s := memory.New()
	ctx := context.Background()
	for _, w := range []domain.CIWatch{
		{Repo: "b/r", PRNumber: 1, State: domain.WatchWatching},
		{Repo: "a/r", PRNumber: 9, State: domain.WatchWatching},
		{Repo: "a/r", PRNumber: 2, State: domain.WatchWatching},
	} {
		if err := s.SaveWatch(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := s.Watches(ctx, domain.WatchWatching)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, w := range ws {
		got = append(got, fmt.Sprintf("%s#%d", w.Repo, w.PRNumber))
	}
	if strings.Join(got, ",") != "a/r#2,a/r#9,b/r#1" {
		t.Fatalf("order = %v", got)
	}
}
