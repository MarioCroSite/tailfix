package config

import (
	"fmt"
	"os"
	"strings"
)

// Secret returns the value of the env var name, or the content of the file
// named by name+"_FILE" (the Docker/Kubernetes secrets convention), with one
// trailing newline trimmed. It returns "" when neither is set and an error
// when both are. Errors never include the secret itself.
func Secret(name string) (string, error) {
	fileVar := name + "_FILE"
	value, hasValue := os.LookupEnv(name)
	path, hasFile := os.LookupEnv(fileVar)
	if hasValue && value != "" && hasFile && path != "" {
		return "", fmt.Errorf("both %s and %s are set; use only one", name, fileVar)
	}
	if hasFile && path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", fileVar, err)
		}
		s := strings.TrimSuffix(string(b), "\n")
		return strings.TrimSuffix(s, "\r"), nil
	}
	return value, nil
}
