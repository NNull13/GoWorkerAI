package tools

import (
	"encoding/json"
	"testing"
)

func TestValidate(t *testing.T) {
	schema := map[string]any{"type": "object", "required": []any{"s"}, "additionalProperties": false, "properties": map[string]any{"s": map[string]any{"type": "string", "maxLength": 2}, "a": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}}}
	for _, tt := range []struct {
		input string
		valid bool
	}{{`{"s":"éx","a":[1,2]}`, true}, {`{}`, false}, {`{"s":"abc"}`, false}, {`{"s":"x","a":[1.5]}`, false}, {`{"s":"x","extra":1}`, false}, {`{} {}`, false}} {
		err := Validate(schema, json.RawMessage(tt.input))
		if (err == nil) != tt.valid {
			t.Errorf("%s: %v", tt.input, err)
		}
	}
}
