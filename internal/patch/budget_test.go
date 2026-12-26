package patch_test

import (
	"strings"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/patch"

	"github.com/stretchr/testify/assert"
)

func TestBudget(t *testing.T) {
	var b patch.Budget
	assert.False(t, b.Take(strings.Repeat("x", patch.MaxFileBytes+1)), "one file over the limit")
	file := strings.Repeat("x", patch.MaxFileBytes)
	for range patch.MaxTotalBytes / patch.MaxFileBytes {
		assert.True(t, b.Take(file))
	}
	assert.False(t, b.Take("x"), "total reached")
}
