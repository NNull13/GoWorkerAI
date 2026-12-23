package cli

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestStepReviews(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		steps []workflows.StepEvidence
		want  string
	}{
		{"no steps", nil, "null"},
		{"report text", []workflows.StepEvidence{{Step: "dev", Output: `{"verdict":"x"}`}}, "null"},
		{"handoff without verdict", []workflows.StepEvidence{{Step: "dev", Handoff: true, Output: `{"summary":"x"}`}}, "null"},
		{"string findings", []workflows.StepEvidence{
			{Step: "dev", Handoff: true, Output: `{"summary":"x"}`},
			{Step: "review", Handoff: true, Output: `{"verdict":"changes","findings":"fix it"}`},
		}, `[{"step":"review","verdict":"changes","findings":"fix it"}]`},
		{"structured findings", []workflows.StepEvidence{
			{Step: "review", Handoff: true, Output: `{"verdict":"pass","findings":["a","b"]}`},
		}, `[{"step":"review","verdict":"pass","findings":["a","b"]}]`},
		{"no findings", []workflows.StepEvidence{{Step: "review", Handoff: true, Output: `{"verdict":"pass"}`}}, `[{"step":"review","verdict":"pass"}]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(stepReviews(tt.steps))
			if err != nil || string(got) != tt.want {
				t.Fatalf("stepReviews = %s, %v, want %s", got, err, tt.want)
			}
		})
	}
}

func TestPrintReviews(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		reviews []stepReview
		want    string
	}{
		{"none", nil, ""},
		{"string findings", []stepReview{{Step: "review", Verdict: "changes", Findings: json.RawMessage(`"fix\nit"`)}}, "review review: changes\n  fix\n  it\n"},
		{"structured findings", []stepReview{{Step: "review", Verdict: "pass", Findings: json.RawMessage(`["a"]`)}}, "review review: pass\n  [\"a\"]\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			printReviews(&out, tt.reviews)
			if out.String() != tt.want {
				t.Fatalf("printReviews = %q, want %q", out.String(), tt.want)
			}
		})
	}
}

func TestGateDecisions(t *testing.T) {
	t.Parallel()
	events := []client.Event{
		{Kind: "step_completed", Data: json.RawMessage(`{"step":"implement"}`)},
		{Kind: "approval_auto", Data: json.RawMessage(`{"approval_id":"ap_0001","policy":"by_risk","outcome":"approve","facts":[]}`)},
		{Kind: "approval_auto", Data: json.RawMessage(`{"policy":"never","outcome":"request_changes","facts":["block secrets: private key in a.go"]}`)},
		{Kind: "approval_forced", Data: json.RawMessage(`{"approval_id":"ap_0002","policy":"by_risk","outcome":"approve","facts":["block paths.deny: .env matches .env*"],"reason":"fixture","actor":"operator"}`)},
	}
	decisions := gateDecisions(events)
	if len(decisions) != 3 || decisions[0].Kind != "approval_auto" || decisions[2].Reason != "fixture" {
		t.Fatalf("gateDecisions = %+v", decisions)
	}
	var out bytes.Buffer
	printGateDecisions(&out, decisions)
	want := "gate ap_0001: automatic approve (policy by_risk)\n" +
		"gate: automatic request_changes (policy never)\n  block secrets: private key in a.go\n" +
		"gate ap_0002: forced approval (policy by_risk)\n  block paths.deny: .env matches .env*\n  reason: fixture\n"
	if out.String() != want {
		t.Fatalf("printGateDecisions = %q, want %q", out.String(), want)
	}
}
