package patch_test

import (
	"strings"
	"testing"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/patch"

	"github.com/stretchr/testify/assert"
)

func TestIsTestFile(t *testing.T) {
	tests := []string{
		"src/test/java/a/UserServiceTest.java", "app/UserServiceTest.kt", "web/src/cart.test.ts",
		"web/src/cart.spec.tsx", "web/__tests__/x.js", "billing/test_charge.py", "billing/charge_test.py",
		"internal/x/handler_test.go", "tests/integration/a.py", "src/a/UserServiceTests.java",
		"web/src/Cart.test.jsx", "web/src/Cart.spec.jsx", "app/OrderTests.kt", "src/integrationTest/java/a/Flow.java",
		"app/src/androidTest/java/a/Ui.kt", "svc/src/a/OrderFlowIT.java", "web/e2e/cart.cy.ts", "billing/conftest.py",
	}
	for _, p := range tests {
		assert.True(t, patch.IsTestFile(p), p)
	}
	sources := []string{
		"src/main/java/a/UserService.java", "web/src/cart.ts", "billing/charge.py",
		"internal/x/handler.go", "src/main/java/a/TestData.java", "web/src/latest.ts",
	}
	for _, p := range sources {
		assert.False(t, patch.IsTestFile(p), p)
	}
}

const (
	testPath = "src/test/java/AT.java"
	testSrc  = "class AT {\n  @Test void a() { assertEquals(1, f()); }\n}\n"
	prodPath = "src/main/java/A.java"
	prodSrc  = "class A { int f() { return 1; } }\n"
	oldLine  = "  @Test void a() { assertEquals(1, f()); }"
)

func TestValidateTestFileRule(t *testing.T) {
	originals := map[string]string{testPath: testSrc, prodPath: prodSrc}
	cases := []struct {
		name    string
		edit    domain.FileEdit
		wantErr string
	}{
		{"append whole lines", domain.FileEdit{Path: testPath, OldText: oldLine, NewText: oldLine + "\n  @Test void b() { assertNull(g()); }"}, ""},
		{"prepend whole lines", domain.FileEdit{Path: testPath, OldText: oldLine, NewText: "  @Test void z() {}\n" + oldLine}, ""},
		{"modify assertion", domain.FileEdit{Path: testPath, OldText: oldLine, NewText: strings.Replace(oldLine, "1, f()", "2, f()", 1)}, "must not change"},
		{"delete test", domain.FileEdit{Path: testPath, OldText: oldLine, NewText: ""}, "must not change"},
		{"comment out", domain.FileEdit{Path: testPath, OldText: oldLine, NewText: "// " + oldLine}, "must not change"},
		{"wrap", domain.FileEdit{Path: testPath, OldText: oldLine, NewText: "if (false) {\n" + oldLine + "\n}"}, "must not change"},
		{"disable added test", domain.FileEdit{Path: testPath, OldText: oldLine, NewText: oldLine + "\n  @Disabled @Test void c() {}"}, "disables tests (@Disabled)"},
		{"free production edit", domain.FileEdit{Path: prodPath, OldText: "return 1", NewText: "return 2"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files, diags := patch.Validate(originals, []domain.FileEdit{tc.edit})
			if tc.wantErr == "" {
				assert.Empty(t, diags)
				assert.NotEmpty(t, files)
				return
			}
			assert.Nil(t, files)
			assert.Contains(t, strings.Join(diags, "\n"), tc.wantErr)
		})
	}
}

func TestValidateTestFileBypassesRejected(t *testing.T) {
	const jsPath = "web/src/cart.test.ts"
	const jsSrc = "it('x', () => { expect(f()).toBe(1) })\nit('y', () => { expect(g()).toBe(2) })\n"
	const pyPath = "billing/test_charge.py"
	const pySrc = "def test_charge():\n    assert charge(1) == 2\n"
	const goPath = "internal/x/h_test.go"
	const goSrc = "package x\n\nfunc TestA(t *testing.T) {\n\tif f() != 1 {\n\t\tt.Fatal()\n\t}\n}\n"
	originals := map[string]string{testPath: testSrc, jsPath: jsSrc, pyPath: pySrc, goPath: goSrc}
	cases := []struct {
		name  string
		edits []domain.FileEdit
		want  string
	}{
		{"mid-line insertion empties a test body", []domain.FileEdit{
			{Path: jsPath, OldText: "it('x', () => {", NewText: "it('x', () => {\n})//"}}, "whole-line"},
		{"two edits wrap lines in a block comment", []domain.FileEdit{
			{Path: jsPath, OldText: "it('x', () => { expect(f()).toBe(1) })", NewText: "/*\nit('x', () => { expect(f()).toBe(1) })"},
			{Path: jsPath, OldText: "it('y', () => { expect(g()).toBe(2) })", NewText: "it('y', () => { expect(g()).toBe(2) })\n*/"}}, "comment"},
		{"python bare return before an assert", []domain.FileEdit{
			{Path: pyPath, OldText: "    assert charge(1) == 2", NewText: "    return\n    assert charge(1) == 2"}}, "return"},
		{"go TestMain skips the package", []domain.FileEdit{
			{Path: goPath, OldText: "func TestA(t *testing.T) {", NewText: "func TestMain(m *testing.M) { os.Exit(0) }\nfunc TestA(t *testing.T) {"}}, "disables tests"},
		{"focused test hides the others", []domain.FileEdit{
			{Path: jsPath, OldText: "it('y', () => { expect(g()).toBe(2) })", NewText: "it('y', () => { expect(g()).toBe(2) })\nfit('z', () => {})"}}, "disables tests"},
		{"assumption that never holds", []domain.FileEdit{
			{Path: testPath, OldText: oldLine, NewText: "  @BeforeEach void s() { Assumptions.assumeTrue(false); }\n" + oldLine}}, "disables tests"},
		{"python importorskip", []domain.FileEdit{
			{Path: pyPath, OldText: "def test_charge():", NewText: "pytest.importorskip('nothing')\ndef test_charge():"}}, "disables tests"},
		{"multi-line string swallows code", []domain.FileEdit{
			{Path: pyPath, OldText: "def test_charge():", NewText: "\"\"\"\ndef test_charge():"}}, "comment"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files, diags := patch.Validate(originals, tc.edits)
			assert.Nil(t, files)
			assert.Contains(t, strings.Join(diags, "\n"), tc.want)
		})
	}
}

func TestValidateTestFileLegitAdditionStillAllowed(t *testing.T) {
	const pyPath = "billing/test_charge.py"
	originals := map[string]string{pyPath: "def test_charge():\n    assert charge(1) == 2\n"}
	_, diags := patch.Validate(originals, []domain.FileEdit{{Path: pyPath,
		OldText: "    assert charge(1) == 2",
		NewText: "    assert charge(1) == 2\n\n\ndef test_charge_none():\n    assert charge(None) == 0"}})
	assert.Empty(t, diags)
}
