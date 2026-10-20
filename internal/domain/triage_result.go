package domain

type TriageResult struct {
	Actionable bool   `json:"actionable"`
	Severity   string `json:"severity"`
	Summary    string `json:"summary"`
}
