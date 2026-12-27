package tasks

import (
	"encoding/json"
	"testing"
)

func TestMainText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, inputs, key, line string
	}{
		{"preferred key first", `{"a":"other","goal":"goal line","brief":"\n brief line \nmore"}`, "brief", "brief line"},
		{"other keys in name order", `{"zeta":"z","alpha":"a"}`, "alpha", "a"},
		{"never the board ID", `{"board_id":"B-1"}`, "", ""},
		{"only preferred keys beside a summary", `{"summary":"Do it","secret":"x"}`, "", ""},
		{"preferred key beside a summary", `{"summary":"Do it","issue":"Crash"}`, "issue", "Crash"},
		{"no text", `{"brief":7,"issue":" \n"}`, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var inputs map[string]any
			if err := json.Unmarshal([]byte(tt.inputs), &inputs); err != nil {
				t.Fatal(err)
			}
			if key, line := MainText(inputs); key != tt.key || line != tt.line {
				t.Fatalf("MainText(%s) = %q, %q; want %q, %q", tt.inputs, key, line, tt.key, tt.line)
			}
		})
	}
}
