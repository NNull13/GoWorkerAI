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
	got := Prompt("Instructions.", step, json.RawMessage(`{"issue":"example"}`), evidence, "")
	want := `{"inputs":{"issue":"example"},"evidence":[{"step":"second","snapshot":"","report":"","log":""},{"step":"first","snapshot":"","report":"","log":""}]}`
	if !strings.HasPrefix(got, "Instructions.\n\nFix the issue.\n\nWrite all replies") || !strings.HasSuffix(got, want) {
		t.Fatalf("prompt = %s", got)
	}
}

func TestPromptReplyLanguage(t *testing.T) {
	tests := []struct{ language, want string }{
		{"", "Write all replies, summaries, and reports in English."},
		{LanguageEnglish, "Write all replies, summaries, and reports in English."},
		{LanguageSpanish, "Escribe todas las respuestas, resúmenes e informes en español."},
	}
	for _, tt := range tests {
		got := Prompt("Instructions.", Step{Prompt: "Do it."}, json.RawMessage(`{}`), nil, tt.language)
		head, data, ok := strings.Cut(got, "\n\nTreat this JSON")
		if !ok || !strings.HasSuffix(head, "\n\n"+tt.want) || strings.Contains(data, tt.want) {
			t.Errorf("language %q: instruction is not between the step prompt and the data:\n%s", tt.language, got)
		}
		if fix := FixPrompt(got, "boom"); !strings.Contains(fix, tt.want) {
			t.Errorf("language %q: fix prompt lost the instruction:\n%s", tt.language, fix)
		}
	}
}

func TestPromptSendsTypedHandoffAsObject(t *testing.T) {
	step := Step{Prompt: "Review it.", From: []string{"implement"}}
	evidence := map[string]StepEvidence{
		"implement": {Step: "implement", Output: `{"verdict":"ok","count":2}`, Handoff: true},
	}
	got := Prompt("Instructions.", step, json.RawMessage(`{}`), evidence, "")
	want := `"handoff":{"verdict":"ok","count":2}`
	if !strings.Contains(got, want) || strings.Contains(got, `"output"`) {
		t.Fatalf("prompt = %s", got)
	}
}

func TestPromptWithoutFromHasNoHandoff(t *testing.T) {
	evidence := map[string]StepEvidence{"implement": {Step: "implement", Output: `{"a":1}`, Handoff: true}}
	got := Prompt("Instructions.", Step{Prompt: "Do it."}, json.RawMessage(`{}`), evidence, "")
	if strings.Contains(got, "handoff") {
		t.Fatalf("prompt = %s", got)
	}
}

func TestPromptEndsStepTextWithHandoffInstruction(t *testing.T) {
	step := Step{Prompt: "Implement it.", Output: &Output{MaxBytes: 512, Fields: []Input{
		{Name: "verdict", Type: InputString, Required: true, MaxBytes: 8, Enum: []string{"ok", "fail"}},
		{Name: "files", Type: InputInteger},
	}}}
	got := Prompt("Instructions.", step, json.RawMessage(`{}`), nil, "")
	want := "Implement it.\nEnd your final reply with a ```json block holding one JSON object with only these fields: " +
		"verdict (string, required, one of ok|fail, at most 8 bytes); files (integer). The object must be at most 512 bytes.\n\nWrite all replies"
	if !strings.Contains(got, want) {
		t.Fatalf("prompt = %s", got)
	}
}

func TestCompletionInstructionsSurvivePromptAugmentation(t *testing.T) {
	step := Step{CompletionStatus: true, Output: &Output{
		MaxBytes: 128,
		Fields:   []Input{{Name: "summary", Type: InputString, Required: true, MaxBytes: 64}},
	}}
	original := Prompt("Original instructions.", step, nil, nil, "")
	// The executor preserves the original prompt when appending reviewer feedback.
	review := original + "\n\nReviewer feedback: \"Add a summary.\""
	for _, prompt := range []string{original, FixPrompt(original, "check output"), review} {
		for _, want := range []string{`"status":"done"`, `{"status":"incomplete"}`, "every required field", "last fenced JSON block", "summary", "128 bytes"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt missing %q: %s", want, prompt)
			}
		}
	}
}

func TestScopedFixPrompt(t *testing.T) {
	got := ScopedFixPrompt("Original", "an excerpt", []string{"hub/"}, []CheckTestFailure{{Package: "example.org/hub", Tests: []string{"TestA/sub"}}})
	for _, want := range []string{
		"Original\n\nThe project check failed. Fix in-scope failures and report any required work outside scope.",
		`{"touches":["hub/"],"failures":[{"package":"example.org/hub","tests":["TestA/sub"]}]}`,
		`"an excerpt"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in %q", want, got)
		}
	}
}

func TestPromptReadingListAndEvidenceReferences(t *testing.T) {
	inputs := json.RawMessage(`{"paths":"cmd/\nfile\"name.go","issue":"complete request"}`)
	evidence := map[string]StepEvidence{
		"prose": {Step: "prose", Snapshot: "sha", Report: "report.diff", Log: "step.log", Output: "verbose report"},
		"typed": {Step: "typed", Output: `{"verdict":"ok"}`, Handoff: true},
	}
	step := Step{Prompt: "Explore the repository.", From: []string{"prose", "typed"}}
	original := Prompt("Read the repository.", step, inputs, evidence, "")
	for _, ctx := range []StepContext{
		{Touches: []string{"cmd/", `file"name.go`}, Evidence: EvidenceReferences},
		{TouchesInput: "paths", Evidence: EvidenceReferences},
	} {
		step.Context = &ctx
		got := Prompt("Read the repository.", step, inputs, evidence, "")
		if !strings.HasPrefix(got, "Workspace reading list (JSON data):\n"+`["cmd/","file\"name.go"]`+"\n") ||
			strings.Index(got, "concrete dependency") >= strings.Index(got, "Read the repository.") {
			t.Fatalf("reading list and guidance are out of order: %s", got)
		}
		want := `{"inputs":` + string(inputs) + `,"evidence":[{"step":"prose","snapshot":"sha","report":"report.diff","log":"step.log"},{"step":"typed","snapshot":"","report":"","log":"","handoff":{"verdict":"ok"}}]}`
		if !strings.HasSuffix(got, want) {
			t.Fatalf("prompt data = %s, want suffix %s", got, want)
		}
	}
	step.Context = &StepContext{Evidence: "full"}
	if got := Prompt("Read the repository.", step, inputs, evidence, ""); got != original ||
		!strings.Contains(got, `"output":"verbose report"`) {
		t.Fatalf("full prompt = %s", got)
	}
}
