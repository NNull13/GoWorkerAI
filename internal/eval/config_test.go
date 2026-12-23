package eval

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

func TestScratchConfig(t *testing.T) {
	t.Parallel()
	const active = `{"apiVersion":"goworker/v1","max_slots":3,
		"projects":{"real":{"root":"/real"}},
		"team":{"dev":{"profile":"p","role":"Dev"}},"rails":{"criteria":"c"},"triggers":{"t":{}},
		"workflows":{
			"w":{"projects":["real"],"steps":[{"id":"a","type":"agent","role":"Dev","cross_provider":true},{"id":"c","type":"check"}]},
			"other":{"projects":["real"],"steps":[{"id":"a","type":"agent","role":"Dev"}]}}}`
	for _, tt := range []struct {
		name, profile, steps string
	}{
		{name: "own team", steps: `[{"id":"a","type":"agent","role":"Dev","cross_provider":true},{"id":"c","type":"check"}]`},
		{name: "profile", profile: "solo", steps: `[{"id":"a","type":"agent","profile":"solo"},{"id":"c","type":"check"}]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := scratchConfig(json.RawMessage(active), "eval-0", manifest.Project{Root: "/scratch"}, "w", tt.profile)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"apiVersion":"goworker/v1","max_slots":3,
				"projects":{"real":{"root":"/real"},"eval-0":{"root":"/scratch"}},
				"team":{"dev":{"profile":"p","role":"Dev"}},"rails":{"criteria":"c"},
				"workflows":{
					"w":{"projects":["eval-0"],"steps":` + tt.steps + `},
					"other":{"projects":["eval-0"],"steps":[{"id":"a","type":"agent","role":"Dev"}]}}}`
			var gotValue, wantValue any
			if err := json.Unmarshal(got, &gotValue); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotValue, wantValue) {
				t.Errorf("config = %s\nwant %s", got, want)
			}
		})
	}
}

func TestScratchConfigRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"config":    `[]`,
		"projects":  `{"projects":[],"workflows":{}}`,
		"workflows": `{"projects":{},"workflows":[]}`,
		"steps":     `{"workflows":{"w":{"steps":{}}}}`,
		"step type": `{"workflows":{"w":{"steps":[{"type":1}]}}}`,
	} {
		if _, err := scratchConfig(json.RawMessage(raw), "eval-0", manifest.Project{}, "w", "p"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
