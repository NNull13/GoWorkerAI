package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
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
		{"empty findings", []stepReview{{Step: "review", Verdict: "approve", Findings: json.RawMessage(`""`)}}, "review review: approve\n"},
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

func TestDiffCommand(t *testing.T) {
	const patch = "diff --git a/a.go b/a.go\n+new line\n\x1b[0m\x00end"
	body := func(raw string) string {
		return `{"step":"implement","snapshot":"s1","patch":"` + base64.StdEncoding.EncodeToString([]byte(raw)) + `"}`
	}
	tests := []struct {
		name     string
		args     []string
		answer   canned
		wantReq  []recorded
		wantOut  string
		wantExit int
		wantText string
		wantNote string
	}{
		{"patch is written as stored", []string{"diff", "t_1"}, canned{body: body(patch)},
			[]recorded{{Method: "GET", URI: "/tasks/t_1/diff"}}, patch, 0, "", ""},
		{"empty patch", []string{"diff", "t_1"}, canned{body: `{"step":"implement","snapshot":"s1","patch":""}`},
			[]recorded{{Method: "GET", URI: "/tasks/t_1/diff"}}, "", 0, "", "task t_1 changed nothing: its diff is empty\n"},
		{"no stored diff", []string{"diff", "t_1"}, errorAnswer(http.StatusNotFound, "NOT_FOUND", "task has no diff"),
			[]recorded{{Method: "GET", URI: "/tasks/t_1/diff"}}, "", 3, "NOT_FOUND: task has no diff", ""},
		{"daemon refuses", []string{"diff", "t_1"}, errorAnswer(http.StatusForbidden, "SCOPE_DENIED", "not allowed"),
			[]recorded{{Method: "GET", URI: "/tasks/t_1/diff"}}, "", 6, "SCOPE_DENIED: not allowed", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, seen := startRecordingDaemon(t, map[string]canned{"GET /tasks/t_1/diff": tt.answer})
			var err error
			var out string
			note := captureStderr(t, func() { out = captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, tt.args, "") }) })
			if note != tt.wantNote {
				t.Errorf("stderr = %q, want %q", note, tt.wantNote)
			}
			if got := exitCode(err); got != tt.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			if err != nil && err.Error() != tt.wantText {
				t.Errorf("error = %q, want %q", err, tt.wantText)
			}
			if got := seen(); !slices.Equal(got, tt.wantReq) {
				t.Errorf("requests = %+v, want %+v", got, tt.wantReq)
			}
			if out != tt.wantOut {
				t.Errorf("stdout = %q, want %q", out, tt.wantOut)
			}
		})
	}
}

func TestDiffCommandUsage(t *testing.T) {
	const wantLine = "usage: goworker diff TASK"
	for _, args := range [][]string{{"diff"}, {"diff", ""}, {"diff", "--all"}, {"diff", "t_1", "t_2"}} {
		c, seen := startRecordingDaemon(t, nil)
		var err error
		out := captureStdout(t, func() { err = Run(t.Context(), Deps{}, c, args, "") })
		if err == nil || ExitStatus(err) != 2 || err.Error() != wantLine {
			t.Errorf("%q = %v, want exit 2 and %q", args, err, wantLine)
		}
		if out != "" || len(seen()) != 0 {
			t.Errorf("%q printed %q and sent %+v", args, out, seen())
		}
	}
}

func TestPrintGateDecisionsAndReviewsEmpty(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	printGateDecisions(&out, nil)
	printReviews(&out, []stepReview{})
	if out.Len() != 0 {
		t.Errorf("empty input printed %q", out.String())
	}
	if got := gateDecisions([]client.Event{{Kind: "step_completed", Data: json.RawMessage(`{}`)}}); len(got) != 0 {
		t.Errorf("gateDecisions of a task with no gate = %+v", got)
	}
}
