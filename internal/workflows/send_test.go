package workflows

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSendInputs(t *testing.T) {
	t.Parallel()
	stringInput := func(name string, limit int) Input {
		return Input{Name: name, Type: InputString, MaxBytes: limit, Required: true}
	}
	parent := Workflow{Inputs: []Input{stringInput("shared", 8), {Name: "unused", Type: InputInteger}}}
	target := Workflow{ID: "child", Inputs: []Input{stringInput("shared", 8), stringInput("task", 4), stringInput("origin", 20), {Name: "unused", Type: InputString, MaxBytes: 20}}}
	step := Step{Send: &Send{ForEach: "split.tasks"}, With: map[string]Value{"task": {From: "item.text"}, "origin": {From: TaskID}}}
	for _, tt := range []struct {
		name, list string
		want       int
		problem    string
	}{
		{"two", `[{"text":"one"},{"text":"two"}]`, 2, ""},
		{"empty", `[]`, 0, ""},
		{"invalid second item", `[{"text":"one"},{"text":"longer"}]`, 0, "item 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			prior := map[string]StepEvidence{"split": {Handoff: true, Output: `{"tasks":` + tt.list + `}`}, "split.tasks": {Output: "unrelated whole answer"}}
			batch, err := step.SendInputs(parent, target, "t_0001", "repo", json.RawMessage(`{"shared":"same","unused":3}`), prior)
			if tt.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tt.problem) || batch != nil {
					t.Fatalf("batch = %s, error = %v", batch, err)
				}
				return
			}
			if err != nil || len(batch) != tt.want {
				t.Fatalf("batch = %s, error = %v", batch, err)
			}
			if len(batch) > 0 && string(batch[0]) != `{"origin":"t_0001","shared":"same","task":"one"}` {
				t.Fatalf("first request = %s", batch[0])
			}
		})
	}
}
