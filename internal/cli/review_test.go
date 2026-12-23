package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

func TestLatestDiff(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	dir := filepath.Join(state, "artifacts", "t_0001")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"dev.diff": "first\n", "fix.diff": "second\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, ".fix-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".fix-1", "dev.diff"), []byte("repaired\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := func(step string) string { return "artifacts/t_0001/" + step + ".diff" }
	for _, tt := range []struct {
		name     string
		steps    []workflows.StepEvidence
		want     string
		wantCode int
	}{
		{"latest wins", []workflows.StepEvidence{{Step: "dev", Report: report("dev")}, {Step: "fix", Report: report("fix")}}, "second\n", 0},
		{"skips steps without a diff", []workflows.StepEvidence{{Step: "dev", Report: report("dev")}, {Step: "check"}}, "first\n", 0},
		{"repair round", []workflows.StepEvidence{{Step: "dev", Report: "artifacts/t_0001/.fix-1/dev.diff"}}, "repaired\n", 0},
		{"no steps", nil, "", 3},
		{"no diff recorded", []workflows.StepEvidence{{Step: "check"}}, "", 3},
		{"file missing", []workflows.StepEvidence{{Step: "gone", Report: report("gone")}}, "", 3},
		{"other task", []workflows.StepEvidence{{Step: "dev", Report: "artifacts/t_0002/dev.diff"}}, "", 1},
		{"not a diff", []workflows.StepEvidence{{Step: "dev", Report: "artifacts/t_0001/dev.log"}}, "", 1},
		{"parent step inside", []workflows.StepEvidence{{Step: "dev", Report: "artifacts/t_0001/../t_0002/dev.diff"}}, "", 1},
		{"foreign path", []workflows.StepEvidence{{Step: "dev", Report: "../outside.diff"}}, "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := latestDiff(state, "t_0001", tt.steps)
			if tt.wantCode == 0 {
				if err != nil || string(got) != tt.want {
					t.Fatalf("latestDiff = %q, %v, want %q", got, err, tt.want)
				}
				return
			}
			var exit ExitError
			if err == nil || ExitStatus(err) != tt.wantCode || (tt.wantCode == 3 && !errors.As(err, &exit)) {
				t.Fatalf("latestDiff error = %v (exit %d), want exit %d", err, ExitStatus(err), tt.wantCode)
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
