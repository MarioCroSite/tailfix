package ports

import (
	"context"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
)

// TrackedItem is the current state of a tailfix PR or issue on GitHub.
type TrackedItem struct {
	Ref       domain.ItemRef
	Open      bool
	Merged    bool
	Labels    []string
	CreatedAt time.Time
}

// IssueRequest is an issue to open.
type IssueRequest struct {
	Title, Body string
	Labels      []string
}

// IssueTracker finds and opens tailfix items (PRs and issues) on GitHub.
type IssueTracker interface {
	// FindBySignature scans items carrying label for the signature marker.
	FindBySignature(ctx context.Context, label, sigKey string) ([]TrackedItem, error)
	GetItems(ctx context.Context, numbers []int) ([]TrackedItem, error)
	OpenIssue(ctx context.Context, req IssueRequest) (domain.ItemRef, error)
}

// Marker is the hidden line that ties a PR or issue body to a signature.
func Marker(sigKey string) string { return "<!-- tailfix:signature=" + sigKey + " -->" }
