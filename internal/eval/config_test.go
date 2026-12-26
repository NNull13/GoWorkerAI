package eval

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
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

func TestScratchConfigReachesTheStepsOfADecision(t *testing.T) {
	t.Parallel()
	const active = `{"projects":{},"workflows":{"w":{"projects":["real"],"steps":[{"id":"d","type":"decision","unknown":"p",
		"paths":[{"name":"p","rules":[{"field":"files","is":"contains","value":"a"}],"steps":[{"id":"a","type":"agent","role":"Dev"},{"id":"e","type":"decision","paths":[],"else":{"steps":[{"id":"b","type":"agent","profile":"x"}]}}]},{"name":"q"}],
		"else":{"steps":[{"id":"c","type":"agent","profile":"x"}],"then":"finish"}},{"id":"f","type":"decision","paths":[]}]}}}`
	want := strings.NewReplacer(`"role":"Dev"`, `"profile":"solo"`, `"profile":"x"`, `"profile":"solo"`).Replace(active)
	got, err := scratchConfig(json.RawMessage(active), "real", manifest.Project{}, "w", "solo")
	if err != nil {
		t.Fatal(err)
	}
	var gotConfig, wantConfig struct{ Workflows any }
	if err := errors.Join(json.Unmarshal(got, &gotConfig), json.Unmarshal([]byte(want), &wantConfig)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotConfig, wantConfig) {
		t.Errorf("workflows = %s\nwant %s", got, want)
	}
	for name, steps := range map[string]string{"paths": `{"type":"decision","paths":{}}`, "else": `{"type":"decision","else":[]}`, "steps": `{"type":"decision","else":{"steps":{}}}`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := scratchConfig(json.RawMessage(`{"workflows":{"w":{"steps":[`+steps+`]}}}`), "eval-0", manifest.Project{}, "w", "p"); err == nil {
				t.Error("no error")
			}
		})
	}
}

func TestScratchConfigKeepsNestedWorkflowSendsInScratch(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"workflows":{"a":{"projects":["real"],"steps":[{"id":"route","type":"decision","else":{"steps":[{"id":"send","type":"workflow","workflow":"b","project":"real"}]}}]},"b":{"projects":["real"],"steps":[{"id":"read","type":"agent","profile":"reader"}]}}}`)
	got, err := scratchConfig(raw, "scratch", manifest.Project{}, "a", "")
	if err != nil || strings.Contains(string(got), `"project":"real"`) || !strings.Contains(string(got), `"type":"workflow","workflow":"b"`) {
		t.Fatalf("scratch config = %s, %v", got, err)
	}
}
