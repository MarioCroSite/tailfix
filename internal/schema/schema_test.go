package schema_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/schema"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sampleOutput struct {
	Actionable bool   `json:"actionable"`
	Severity   string `json:"severity"`
}

func TestForProducesProperties(t *testing.T) {
	got, err := schema.For[sampleOutput]()
	require.NoError(t, err)
	props, ok := got["properties"].(map[string]any)
	require.True(t, ok, "expected properties map")
	assert.Contains(t, props, "actionable")
	assert.Contains(t, props, "severity")
}

func TestMustFor(t *testing.T) {
	assert.Contains(t, schema.MustFor[sampleOutput](), "properties")
}
