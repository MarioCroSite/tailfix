package domain

import "time"

type LogEvent struct {
	Timestamp time.Time
	Level     string
	Service   string
	Message   string
	Labels    map[string]string
}
