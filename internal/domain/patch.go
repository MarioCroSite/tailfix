package domain

type Patch struct {
	Files   map[string]string `json:"files"`
	PRTitle string            `json:"pr_title"`
	PRBody  string            `json:"pr_body"`
}
