package github

// SetMaxJobLogBytes shrinks the job log cap for tests and returns a restore func.
func SetMaxJobLogBytes(n int) func() {
	old := maxJobLogBytes
	maxJobLogBytes = n
	return func() { maxJobLogBytes = old }
}
