package cli

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestChoosePath(t *testing.T) {
	c, requests := startRecordingDaemon(t, map[string]canned{
		"GET /tasks/t_1":       {body: `{"id":"t_1","status":"paused","reason":"decision_needed","question":{"step":"route"}}`},
		"POST /tasks/t_1/path": {body: `{"id":"t_1","status":"ready"}`},
		"GET /tasks/t_2":       {body: `{"id":"t_2","status":"running"}`},
	})
	out := captureStdout(t, func() {
		if err := Run(t.Context(), Deps{}, c, []string{"choose", "t_1", "big"}, ""); err != nil {
			t.Error(err)
		}
	})
	sent := requests()
	if len(sent) != 2 || sent[1].Body != `{"decision":"route","path":"big"}` || !strings.Contains(out, `"status":"ready"`) {
		t.Errorf("sent %+v, printed %q", sent, out)
	}
	if err := Run(t.Context(), Deps{}, c, []string{"choose", "t_2", "big"}, ""); err == nil || !strings.Contains(err.Error(), "t_2 is running and does not wait for a path") {
		t.Errorf("choose for a running task = %v", err)
	}
	for _, args := range [][]string{{"choose"}, {"choose", "t_1"}, {"choose", "t_1", "big", "more"}} {
		if err := Run(t.Context(), Deps{}, c, args, ""); ExitStatus(err) != 2 {
			t.Errorf("%v = %v, want a usage error", args, err)
		}
	}
}

func TestInboxShowsTheQuestionOfADecision(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	printInboxItem(&out, client.InboxItem{
		Kind: client.InboxPaused, TaskID: "t_1", Workflow: "intake", Reason: client.PauseDecisionNeeded,
		Question: &client.TaskDecision{Step: "route", Missing: []string{"classify.amount", "input.\x1b[2J"}, Paths: []client.DecisionPath{
			{Name: "big", Label: "Big invoice"}, {Name: "other", Finish: true}, {Name: "else"},
		}},
		NextActions: []string{"goworker choose t_1 big"},
	}, "")
	want := "  path big: Big invoice\n  path other (ends the task)\n  path else\n  goworker choose t_1 big\n"
	if !strings.HasSuffix(out.String(), want) || !strings.Contains(out.String(), "  decision route is open: classify.amount, ") || strings.Contains(out.String(), "\x1b") {
		t.Errorf("item = %q, want it to end in %q", out.String(), want)
	}
}

func TestReportSaysWhyAPathWasTaken(t *testing.T) {
	t.Parallel()
	got := "1850"
	decision := func(by string) client.TaskDecision { return client.TaskDecision{Step: "route", Path: "big", By: by} }
	first, kept := decision(client.DecidedByRules), decision(client.DecidedByRound)
	first.Readings = []client.DecisionReading{{Path: "big", Field: "classify.amount", Is: "greater_than", Value: "1000", Got: &got, Met: "yes"}}
	kept.Now = "else"
	kept.Readings = []client.DecisionReading{{Path: "big", Field: "classify.amount", Is: "greater_than", Value: "1000", Met: "unknown"}}
	var out strings.Builder
	for _, d := range []client.TaskDecision{first, kept, decision(client.DecidedByUnknown), decision(client.DecidedByPerson)} {
		writeDecision(&out, d)
	}
	want := `  route: big, by its rules
    big: classify.amount greater_than "1000"? yes ("1850")
  route: big, kept from an earlier round; the rules would now give else
    big: classify.amount greater_than "1000"? unknown (no value)
  route: big, because a value was missing
  route: big, chosen by a person because a value was missing
`
	if out.String() != want {
		t.Errorf("decisions =\n%s\nwant\n%s", out.String(), want)
	}
}
