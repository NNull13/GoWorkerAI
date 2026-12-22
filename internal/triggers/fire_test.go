package triggers

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestFireFieldsTreatsNullAsAbsent(t *testing.T) {
	for _, raw := range []string{"", "null", " null\n"} {
		fields, err := FireFields("r1", json.RawMessage(raw))
		data, ok := fields["data"].(map[string]any)
		if err != nil || !ok || len(data) != 0 || fields["request_id"] != "r1" {
			t.Errorf("FireFields(%q) = %+v, %v, want empty data", raw, fields, err)
		}
	}
}

func TestFireFieldsRejectsWithFixedErrors(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
		is   error // the sentinel the error wraps, nil for the other fixed messages
	}{
		{"duplicate field", `{"secret-key":1,"secret-key":2}`, "data has a duplicate field", errDuplicateField},
		{"truncated value", `{"secret-key":`, "data is not valid JSON", errInvalidJSON},
		{"bad value", `{"secret-key":tru}`, "data is not valid JSON", errInvalidJSON},
		{"missing close", `{"secret-key":1`, "data is not valid JSON", errInvalidJSON},
		{"array", `[]`, "data must be a JSON object", nil},
		{"string", `"x"`, "data must be a JSON object", nil},
		{"trailing object", `{"a":1} {}`, "data must be a single JSON object", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := FireFields("r1", json.RawMessage(tt.raw))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("FireFields(%s) error = %v, want %q", tt.raw, err, tt.want)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Fatalf("FireFields(%s) error = %v, want %v", tt.raw, err, tt.is)
			}
		})
	}
}
