package ports

import "context"

type ValidationResult struct {
	OK          bool
	Diagnostics []string
}

type CodeValidator interface {
	Validate(ctx context.Context, patch, lang string) (ValidationResult, error)
}
