// Package obs provides the logger and ties log lines of one run together.
package obs

import (
	"context"
	"log/slog"
	"os"
)

type contextKey struct{}

// WithFlowID stores a flow ID in ctx. Use FlowIDFrom to retrieve it.
func WithFlowID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, contextKey{}, id)
}

// FlowIDFrom returns the flow ID stored by WithFlowID, or "" if not set.
func FlowIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(contextKey{}).(string)
	return v
}

// LoggerFrom returns base with a flow_id attribute attached when ctx carries
// one. When no flow ID is present it returns base unchanged.
func LoggerFrom(ctx context.Context, base *slog.Logger) *slog.Logger {
	if id := FlowIDFrom(ctx); id != "" {
		return base.With("flow_id", id)
	}
	return base
}

// NewLogger returns a JSON logger on stderr; stdout is left to status lines.
func NewLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
}
