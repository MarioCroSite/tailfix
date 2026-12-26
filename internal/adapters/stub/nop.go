package stub

import (
	"context"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"
)

var (
	_ ports.LLMProvider = (*Stub)(nil)
	_ ports.LogSource   = Source{}
	_ ports.PRTarget    = Target{}
)

// Source is a log source without events (ingest.kind: nop).
type Source struct{}

// Events returns a channel that stays empty and closes when ctx ends.
func (Source) Events(ctx context.Context) (<-chan domain.LogEvent, error) {
	ch := make(chan domain.LogEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// Target accepts change sets without publishing them (scm.kind: nop).
type Target struct{}

// OpenDraftPR returns a placeholder link.
func (Target) OpenDraftPR(context.Context, domain.ChangeSet) (domain.ItemRef, error) {
	return domain.ItemRef{URL: "local://stub-pr"}, nil
}
