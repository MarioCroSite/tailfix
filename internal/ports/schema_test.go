package ports_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailfix/internal/ports"
)

type sampleOutput struct {
	Actionable bool   `json:"actionable"`
	Severity   string `json:"severity"`
}

func TestSchemaForProducesProperties(t *testing.T) {
	schema, err := ports.SchemaFor[sampleOutput]()
	require.NoError(t, err)
	props, ok := schema["properties"].(map[string]any)
	require.True(t, ok, "expected properties map")
	assert.Contains(t, props, "actionable")
	assert.Contains(t, props, "severity")
}
