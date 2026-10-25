package domain

// Patch is the LLM's remediation output: search/replace edits against files
// it was given as context. An empty Edits list means the model judged that the
// fix is not a source change.
type Patch struct {
	Edits   []FileEdit `json:"edits"`
	PRTitle string     `json:"pr_title"`
	PRBody  string     `json:"pr_body"`
}

// FileEdit is a single search/replace edit proposed by the LLM. OldText must
// match exactly one location in the current file content.
type FileEdit struct {
	Path    string `json:"path"`
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}
