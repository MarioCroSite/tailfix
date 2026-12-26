package ports_test

import (
	"testing"

	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeStripsMarkdownFences(t *testing.T) {
	var v struct {
		A int `json:"a"`
	}
	for _, content := range []string{
		`{"a":1}`,
		"```json\n{\"a\":1}\n```",
		"```\n{\"a\":1}\n```",
		"  ```JSON\n{\"a\":1}\n```  ",
	} {
		v.A = 0
		require.NoError(t, ports.LLMResponse{Content: content}.Decode(&v), content)
		assert.Equal(t, 1, v.A, content)
	}
	assert.Error(t, ports.LLMResponse{Content: "not json"}.Decode(&v))
}

func TestMarker(t *testing.T) {
	assert.Equal(t, "<!-- tailfix:signature=3f9a1c7d20be4e81 -->", ports.Marker("3f9a1c7d20be4e81"))
}
