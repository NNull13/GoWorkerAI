package manifest

import (
	"strings"
	"testing"
)

func TestProfileLimits(t *testing.T) {
	turnAdapters := append(Adapters{}, testAdapters...)
	for i := range turnAdapters {
		if turnAdapters[i].Name == adapterCodex {
			turnAdapters[i].MaxTurns = true
		}
	}
	for _, tt := range []struct {
		name, field string
		adapters    Adapters
		code, key   string
	}{
		{"turns valid", `"max_turns": 40`, turnAdapters, "", ""},
		{"turns zero", `"max_turns": 0`, turnAdapters, CodeInvalidValue, "max_turns"},
		{"turns too many", `"max_turns": 501`, turnAdapters, CodeInvalidValue, "max_turns"},
		{"turns unsupported", `"max_turns": 40`, testAdapters, CodeUnsupported, "max_turns"},
		{"output valid", `"max_output_bytes": 1048576`, testAdapters, "", ""},
		{"output too small", `"max_output_bytes": 1023`, testAdapters, CodeInvalidValue, "max_output_bytes"},
		{"output too large", `"max_output_bytes": 16777217`, testAdapters, CodeInvalidValue, "max_output_bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(specJSON, `"adapter": "codex",`, `"adapter": "codex", `+tt.field+`,`, 1)
			cat, _, err := ParseSnapshot([]byte(data), tt.adapters)
			if tt.code == "" {
				p := cat.Profiles["senior-dev"]
				if err != nil || (p.MaxTurns != 40 && p.MaxOutputBytes != 1048576) {
					t.Fatalf("profile = %+v, %v", p, err)
				}
				return
			}
			if problems, ok := err.(Errors); ok {
				for _, problem := range problems {
					if problem.Path == "profiles.senior-dev."+tt.key && problem.Code == tt.code {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at profiles.senior-dev.%s", err, tt.code, tt.key)
		})
	}
}
