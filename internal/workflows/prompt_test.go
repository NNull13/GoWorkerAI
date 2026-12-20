package workflows

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPromptSelectsEvidenceInStepOrder(t *testing.T) {
	step := Step{Prompt: "Fix the issue.", From: []string{"second", "missing", "first"}}
	evidence := map[string]StepEvidence{
		"first": {Step: "first"}, "second": {Step: "second"}, "unrelated": {Step: "unrelated"},
	}
	got := Prompt("Instructions.", step, json.RawMessage(`{"issue":"example"}`), evidence)
	want := `{"inputs":{"issue":"example"},"evidence":[{"step":"second","snapshot":"","report":"","log":""},{"step":"first","snapshot":"","report":"","log":""}]}`
	if !strings.HasPrefix(got, "Instructions.\n\nFix the issue.\n\n") || !strings.HasSuffix(got, want) {
		t.Fatalf("prompt = %s", got)
	}
}
