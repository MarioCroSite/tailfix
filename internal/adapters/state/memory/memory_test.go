package memory_test

import (
	"testing"

	"tailfix/internal/adapters/state/memory"
	"tailfix/internal/adapters/state/statetest"
	"tailfix/internal/ports"
)

func TestMemoryContract(t *testing.T) {
	statetest.Run(t, func(*testing.T) ports.StateStore { return memory.New() })
}

func TestMemoryClose(t *testing.T) {
	if err := memory.New().Close(); err != nil {
		t.Fatal(err)
	}
}
