package triggers

import (
	"encoding/json"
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
	for _, raw := range []string{"[]", `"x"`, `{"a":1,"a":2}`, `{"a":1} {}`} {
		if _, err := FireFields("r1", json.RawMessage(raw)); err == nil {
			t.Errorf("FireFields(%q) accepted invalid data", raw)
		}
	}
}
