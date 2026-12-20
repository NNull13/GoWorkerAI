package workflows

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFixPromptPreservesOriginalAndQuotesCheckOutput(t *testing.T) {
	original := "Original prompt\n\n{\"inputs\":{}}"
	got := FixPrompt(original, "failure\nnext line")
	if !strings.HasPrefix(got, original+"\n\n") ||
		!strings.Contains(got, "Fix the failure without making unrelated changes.") ||
		!strings.HasSuffix(got, `"failure\nnext line"`) {
		t.Fatalf("fix prompt = %q", got)
	}
}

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
