package ports

import "github.com/MarioCroSite/tailfix/internal/domain"

// StatusReporter tells a human what a run is doing.
type StatusReporter interface {
	Detected(inc domain.Incident)
	Planned(plan string)
	Fixing()
	Done(prURL string)
	Skipped(incID, reason string)
}
