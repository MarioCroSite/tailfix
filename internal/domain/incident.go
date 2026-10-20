package domain

import "time"

type Incident struct {
	ID          string
	Service     string
	StartedAt   time.Time
	Events      []LogEvent
	ErrorRate   float64
	Pattern     string       // common error signature, safe to send to LLM
	Summary     string       // one-sentence count summary, safe to send to LLM
	SourceFiles []SourceFile // populated by app layer before pipeline; empty when unavailable
}
