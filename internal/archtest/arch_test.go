// Package archtest keeps the hexagonal architecture intact: dependencies
// point inwards, from adapters to ports to the domain.
package archtest_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helpers are small packages of pure functions that any layer may use.
var helpers = []string{
	"internal/branchname", "internal/cilog", "internal/ghtext", "internal/logparse",
	"internal/obs", "internal/patch", "internal/repomap", "internal/sanitizer",
	"internal/schema", "internal/signature", "internal/stacktrace",
}

type rule struct {
	layer      string
	allowed    []string
	thirdParty bool // may import packages from outside the module
}

// rules lists what each layer may import from this module; a trailing "/"
// matches every package below. The first matching layer applies.
var rules = []rule{
	{layer: "internal/domain"},
	{layer: "internal/ports", allowed: []string{"internal/domain"}},
	{layer: "internal/usecases/", allowed: append([]string{"internal/domain", "internal/ports"}, helpers...)},
	{layer: "internal/schema", thirdParty: true},
	{layer: "internal/resilience", allowed: []string{"internal/ports"}, thirdParty: true},
	{layer: "internal/adapters/", allowed: append([]string{"internal/domain", "internal/ports", "internal/resilience"}, helpers...), thirdParty: true},
	{layer: "internal/config", allowed: []string{"internal/branchname", "internal/resilience"}, thirdParty: true},
	{layer: "internal/app", allowed: []string{"internal/"}, thirdParty: true},
	{layer: "cmd/", allowed: []string{"internal/app"}, thirdParty: true},
	// Helpers know the domain and the ports, never adapters or use cases.
	{layer: "internal/", allowed: append([]string{"internal/domain", "internal/ports"}, helpers...)},
}

func matches(pattern, pkg string) bool {
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(pkg, pattern)
	}
	return pkg == pattern
}

func TestDependenciesPointInwards(t *testing.T) {
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	require.NoError(t, err)
	firstLine, _, _ := strings.Cut(string(raw), "\n")
	module, ok := strings.CutPrefix(firstLine, "module ")
	require.True(t, ok, "go.mod must start with the module line")

	checked := 0
	for pkg, imports := range packageImports(t, root) {
		i := slices.IndexFunc(rules, func(r rule) bool { return matches(r.layer, pkg) })
		require.GreaterOrEqual(t, i, 0, "no rule covers %s", pkg)
		r := rules[i]
		checked++
		for _, imp := range imports {
			local, isLocal := strings.CutPrefix(imp, module+"/")
			switch {
			case isLocal:
				ok := slices.ContainsFunc(r.allowed, func(p string) bool { return matches(p, local) })
				assert.True(t, ok, "%s must not import %s", pkg, local)
			case strings.Contains(strings.SplitN(imp, "/", 2)[0], "."):
				assert.True(t, r.thirdParty, "%s must not import the third-party package %s", pkg, imp)
			}
		}
	}
	assert.Greater(t, checked, 20, "the walk should find the module's packages")
}

// packageImports maps each package directory to the imports of its non-test files.
func packageImports(t *testing.T, root string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, top := range []string{"cmd", "internal"} {
		err := fs.WalkDir(os.DirFS(root), top, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, p), nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			pkg := path.Dir(p)
			for _, spec := range f.Imports {
				imp, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				out[pkg] = append(out[pkg], imp)
			}
			return nil
		})
		require.NoError(t, err)
	}
	return out
}
