package patch_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/patch"

	"github.com/stretchr/testify/assert"
)

func TestCheckPath(t *testing.T) {
	allowed := []string{
		"src/A.java", "app/x.kt", "web/a.tsx", "web/a.jsx", "lib/b.js",
		"svc/c.py", "internal/d.go", "web/e.ts",
	}
	for _, p := range allowed {
		assert.NoError(t, patch.CheckPath(p), p)
	}
	rejected := []string{
		"pom.xml", "build.gradle.kts", "package.json", "go.mod", "Dockerfile", "Makefile",
		".github/workflows/ci.yml", ".github/x.go", ".git/config", "../x.go",
		"src/../../x.go", "/etc/x.go", "README.md",
		"./.github/actions/x/index.js", "src//A.java", "src/./A.java", "src/A.java/",
	}
	for _, p := range rejected {
		assert.Error(t, patch.CheckPath(p), p)
	}
}

func TestNormalizePath(t *testing.T) {
	assert.Equal(t, "src/A.java", patch.NormalizePath("./src/A.java"))
	assert.Equal(t, "src/A.java", patch.NormalizePath("  src/A.java "))
	assert.Equal(t, "/src/A.java", patch.NormalizePath("/src/A.java"))
}
