package branchname_test

import (
	"strings"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/branchname"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var day = time.Date(2026, 10, 25, 21, 0, 0, 0, time.UTC)

func vars() branchname.Vars {
	return branchname.Vars{Prefix: "bug", Team: "PAY", Signature: "3f9a1c", Slug: "nullpointer-findbyuser", Service: "payment-api", Date: day}
}

func render(t *testing.T, tmpl string, v branchname.Vars, attempt int) string {
	t.Helper()
	tp, err := branchname.Parse(tmpl)
	require.NoError(t, err)
	got, err := tp.Render(v, attempt)
	require.NoError(t, err)
	return got
}

func TestRenderDefault(t *testing.T) {
	assert.Equal(t, "bug/PAY-3f9a1c-nullpointer-findbyuser", render(t, "{prefix}/{team}-{signature}-{slug}", vars(), 1))
	assert.Equal(t, "bug/PAY-3f9a1c-nullpointer-findbyuser-2", render(t, "{prefix}/{team}-{signature}-{slug}", vars(), 2))
}

func TestRenderCustom(t *testing.T) {
	v := vars()
	v.Signature = "c41d9f"
	assert.Equal(t, "hotfix/c41d9f", render(t, "hotfix/{signature}", v, 1))
	v.Service = "Payment API"
	assert.Equal(t, "fix/payment-api/c41d9f", render(t, "fix/{service}/{signature}", v, 1))
	assert.Equal(t, "fix/20261025-c41d9f", render(t, "fix/{date}-{signature}", v, 1))
}

func TestParseRequiresSignature(t *testing.T) {
	_, err := branchname.Parse("bug/{team}-{slug}")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "{signature}")
}

func TestParseRejectsUnknownVar(t *testing.T) {
	_, err := branchname.Parse("{prefix}/{ticket}-{signature}")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "{ticket}")
}

func TestRenderRejectsInvalidRef(t *testing.T) {
	for _, tmpl := range []string{"bad name/{signature}", "a..b/{signature}", "x/{signature}.lock", "-x/{signature}", "x/{signature}/", "x~/{signature}", "x/{signature}@{", "x:y/{signature}"} {
		tp, err := branchname.Parse(tmpl)
		require.NoError(t, err, tmpl)
		_, err = tp.Render(vars(), 1)
		assert.Error(t, err, tmpl)
	}
	tp, err := branchname.Parse(strings.Repeat("a", 95) + "/{signature}")
	require.NoError(t, err)
	_, err = tp.Render(vars(), 1)
	assert.Error(t, err, "longer than 100 chars")
}

func TestValidateTeam(t *testing.T) {
	assert.NoError(t, branchname.ValidateTeam("PAY"))
	assert.NoError(t, branchname.ValidateTeam("TEAM-1"))
	for _, bad := range []string{"pay", "PA Y", ""} {
		assert.Error(t, branchname.ValidateTeam(bad), bad)
	}
}

func TestTemplateString(t *testing.T) {
	tp, err := branchname.Parse("hotfix/{signature}")
	require.NoError(t, err)
	assert.Equal(t, "hotfix/{signature}", tp.String())
}
