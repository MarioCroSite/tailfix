package domain

// ChangeSet is a validated patch ready for the SCM: the full new content of
// every changed file plus the PR metadata.
type ChangeSet struct {
	IncidentID string
	Files      map[string]string // path → full new content
	PRTitle    string
	PRBody     string
	Branch     string   // head branch name, deterministic per signature and attempt
	Labels     []string // added to the PR after it opens
}
