package loki

import "time"

// SetAliveTimeout shortens the lock liveness check for tests.
func SetAliveTimeout(d time.Duration) func() {
	old := aliveTimeout
	aliveTimeout = d
	return func() { aliveTimeout = old }
}
