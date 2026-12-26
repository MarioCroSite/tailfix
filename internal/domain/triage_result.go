package domain

// TriageResult says whether an incident is worth analysing.
type TriageResult struct {
	Actionable bool   `json:"actionable"`
	Severity   string `json:"severity"`
	Summary    string `json:"summary"`
}
