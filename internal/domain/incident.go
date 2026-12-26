// Package domain holds the types every layer shares. It depends on nothing else.
package domain

import "time"

// Incident is a group of equal errors from one service.
type Incident struct {
	ID          string
	Service     string
	StartedAt   time.Time
	Events      []LogEvent
	Pattern     string       // common error signature, safe to send to LLM
	Summary     string       // one-sentence count summary, safe to send to LLM
	SourceFiles []SourceFile // populated by app layer before pipeline; empty when unavailable

	Repo           string   // target repository ("owner/repo") the incident is routed to
	Signature      string   // 16-hex signature key
	SignatureShort string   // 6-hex display form
	Slug           string   // human-readable error summary for branch names
	ErrorType      string   // e.g. "NullPointerException"
	Location       string   // "<file>:<function>" of the first in-repo frame, "" if none
	Occurrences    int      // events of this signature since the previous incident
	Frames         []string // resolved in-repo files from the stack trace, for enrichment
}
