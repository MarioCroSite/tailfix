package ports

import "tailfix/internal/domain"

type StatusReporter interface {
	Detected(inc domain.Incident)
	Planned(plan string)
	Fixing()
	Done(prURL string)
	Skipped(incID, reason string)
}
