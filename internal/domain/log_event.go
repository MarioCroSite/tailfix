package domain

import "time"

// LogEvent is one log entry, with a multi-line stack trace joined.
type LogEvent struct {
	Timestamp time.Time
	Level     string
	Service   string
	Message   string
	Labels    map[string]string
}
