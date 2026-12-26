package domain

import "time"

// Watch states. Only "watching" is active; the others are terminal.
const (
	WatchWatching = "watching"
	WatchPassed   = "passed"
	WatchGaveUp   = "gave_up"
	WatchStopped  = "stopped"
)

// CIAttempt records one CI fix commit pushed by tailfix.
type CIAttempt struct {
	Attempt     int       `json:"attempt"`
	At          time.Time `json:"at"`
	FailedCheck string    `json:"failed_check"`
	Cause       string    `json:"cause"`
	Change      string    `json:"change"`
	Commit      string    `json:"commit"`
}

// CIWatch is tailfix following the CI of one of its draft PRs.
type CIWatch struct {
	Repo      string
	PRNumber  int
	Signature string
	Branch    string
	LastSHA   string // tailfix's latest commit on Branch; any other head means a human pushed
	Attempts  int
	Failures  int  // consecutive visits that failed after spending an LLM call
	RerunDone bool // the one re-run for LastSHA is used
	State     string
	StartedAt time.Time
	HeadSince time.Time // when LastSHA became the head; the CI start timeout counts from here
	CheckedAt time.Time
	History   []CIAttempt
}
