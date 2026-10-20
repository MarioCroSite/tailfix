package validator

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"tailfix/internal/ports"
)

const patchFileName = "patch.go"

// GoValidator validates Go patches with the local toolchain.
// Other languages are skipped (OK=true). Construct with NewGo.
type GoValidator struct{}

func NewGo() *GoValidator { return &GoValidator{} }

// Validate runs syntax, gofmt, and go vet gates for lang=="go".
// Any other lang returns OK=true immediately.
func (v *GoValidator) Validate(ctx context.Context, patch, lang string) (ports.ValidationResult, error) {
	if !strings.EqualFold(strings.TrimSpace(lang), "go") {
		return ports.ValidationResult{OK: true, Diagnostics: []string{
			fmt.Sprintf("validation skipped: unsupported language %q", lang),
		}}, nil
	}
	return v.validateGo(ctx, patch)
}

func (v *GoValidator) validateGo(ctx context.Context, patch string) (ports.ValidationResult, error) {
	var diags []string

	// Syntax gate — fast, no temp dir needed.
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, patchFileName, patch, parser.AllErrors); err != nil {
		return ports.ValidationResult{OK: false, Diagnostics: []string{"syntax: " + err.Error()}}, nil
	}

	dir, err := os.MkdirTemp("", "tailfix-validate-*")
	if err != nil {
		return ports.ValidationResult{}, fmt.Errorf("validate: create temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	if err := os.WriteFile(filepath.Join(dir, patchFileName), []byte(patch), 0o600); err != nil {
		return ports.ValidationResult{}, fmt.Errorf("validate: write patch: %w", err)
	}

	env := sandboxEnv(dir)

	// gofmt gate.
	gofmtCmd := exec.CommandContext(ctx, "gofmt", "-l", filepath.Join(dir, patchFileName))
	gofmtCmd.Env = env
	if out, err := gofmtCmd.Output(); err != nil {
		diags = append(diags, "gofmt: gate could not run ("+err.Error()+")")
	} else if strings.TrimSpace(string(out)) != "" {
		diags = append(diags, "format: file is not gofmt-formatted")
	}

	// go vet gate in a minimal throwaway module.
	initCmd := exec.CommandContext(ctx, "go", "mod", "init", "tailfixvalidate")
	initCmd.Dir = dir
	initCmd.Env = env
	if out, err := initCmd.CombinedOutput(); err != nil {
		diags = append(diags, "vet: go mod init failed ("+strings.TrimSpace(string(out))+")")
	} else {
		vetCmd := exec.CommandContext(ctx, "go", "vet", "./...")
		vetCmd.Dir = dir
		vetCmd.Env = env
		if out, err := vetCmd.CombinedOutput(); err != nil {
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
					diags = append(diags, "vet: "+line)
				}
			}
			if len(diags) == 0 {
				diags = append(diags, "vet: failed ("+err.Error()+")")
			}
		}
	}

	return ports.ValidationResult{OK: len(diags) == 0, Diagnostics: diags}, nil
}

// sandboxEnv builds a minimal subprocess environment.
// GOPROXY=off prevents network module fetches from untrusted generated code.
// CGO_ENABLED=0 prevents cgo invocation (arbitrary C compilation).
// GOTOOLCHAIN=local prevents toolchain auto-download.
func sandboxEnv(dir string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"GOPATH=" + filepath.Join(dir, "gopath"),
		"GOCACHE=" + filepath.Join(dir, "gocache"),
		"GOFLAGS=-mod=mod",
		"GOPROXY=off",
		"GOTOOLCHAIN=local",
		"CGO_ENABLED=0",
		"GONOSUMCHECK=1",
		"GOSUMDB=off",
	}
}
