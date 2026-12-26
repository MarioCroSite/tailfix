package ports_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/stretchr/testify/assert"
)

func TestIsOutage(t *testing.T) {
	assert.True(t, ports.IsOutage(fmt.Errorf("triage: %w", ports.ErrUnavailable)))
	assert.True(t, ports.IsOutage(fmt.Errorf("triage: %w", context.Canceled)))
	// The model may have been working, and been billed, until the timeout.
	assert.False(t, ports.IsOutage(context.DeadlineExceeded))
	assert.False(t, ports.IsOutage(errors.New("bad request")))
	assert.False(t, ports.IsOutage(nil))
}
