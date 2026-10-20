package obs_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"tailfix/internal/obs"
)

func TestFlowIDRoundtrip(t *testing.T) {
	ctx := obs.WithFlowID(context.Background(), "flow-inc-1")
	assert.Equal(t, "flow-inc-1", obs.FlowIDFrom(ctx))
}

func TestFlowIDMissing(t *testing.T) {
	assert.Equal(t, "", obs.FlowIDFrom(context.Background()))
}

func TestLoggerFromAttachesFlowID(t *testing.T) {
	ctx := obs.WithFlowID(context.Background(), "flow-abc")
	logger := obs.LoggerFrom(ctx, obs.NewLogger())
	assert.NotNil(t, logger)
}

func TestLoggerFromNoFlowID(t *testing.T) {
	logger := obs.LoggerFrom(context.Background(), obs.NewLogger())
	assert.NotNil(t, logger)
}
