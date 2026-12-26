package domain

import "time"

// Backoff is how long an error signature is left alone after failed runs.
type Backoff struct {
	Until    time.Time
	Failures int // consecutive failed runs that cost LLM calls
}
