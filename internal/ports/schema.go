package ports

import (
	"encoding/json"
	"fmt"

	"github.com/invopop/jsonschema"
)

// SchemaFor generates a JSON Schema map[string]any for type T.
// The returned map is suitable for use as an Anthropic tool input_schema.
func SchemaFor[T any]() (map[string]any, error) {
	r := &jsonschema.Reflector{DoNotReference: true, ExpandedStruct: true}
	schema := r.Reflect((*T)(nil))
	b, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("schema marshal: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("schema unmarshal: %w", err)
	}
	delete(m, "$schema")
	delete(m, "$id")
	return m, nil
}
