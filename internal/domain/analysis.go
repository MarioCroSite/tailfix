package domain

// Analysis is the root cause and the plan the model proposes.
type Analysis struct {
	RootCause     string   `json:"root_cause"`
	AffectedFiles []string `json:"affected_files"`
	Plan          string   `json:"plan"`
}
