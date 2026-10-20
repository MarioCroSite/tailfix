package domain

type Analysis struct {
	RootCause     string   `json:"root_cause"`
	AffectedFiles []string `json:"affected_files"`
	Plan          string   `json:"plan"`
}
