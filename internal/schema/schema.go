// Package schema derives JSON Schemas from Go types for structured LLM output.
package schema

import (
	"encoding/json"
	"fmt"

	"github.com/invopop/jsonschema"
)

// For returns the JSON Schema of T.
func For[T any]() (map[string]any, error) {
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

// MustFor is For for package-level variables; it panics when T has no schema.
func MustFor[T any]() map[string]any {
	s, err := For[T]()
	if err != nil {
		panic(fmt.Sprintf("tailfix: schema of %T: %v", *new(T), err))
	}
	return s
}
