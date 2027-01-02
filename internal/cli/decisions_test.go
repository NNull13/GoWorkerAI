package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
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
	if err := Run(t.Context(), Deps{}, c, []string{"choose", "t_2", "big"}, ""); ExitStatus(err) != 4 || !strings.Contains(err.Error(), "t_2 is running and does not wait for a path") {
		t.Errorf("choose for a running task = %v", err)
	}
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"no task", []string{"choose"}},
		{"no path", []string{"choose", "t_1"}},
		{"too many", []string{"choose", "t_1", "big", "more"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := Run(t.Context(), Deps{}, c, tt.args, ""); ExitStatus(err) != 2 {
				t.Errorf("%v = %v, want a usage error", tt.args, err)
			}
		})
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
	amount := "1850"
	decision := func(by string) client.TaskDecision { return client.TaskDecision{Step: "route", Path: "big", By: by} }
	first, kept := decision(client.DecidedByRules), decision(client.DecidedByRound)
	first.Readings = []client.DecisionReading{{Path: "big", Field: "classify.amount", Is: "greater_than", Value: "1000", Got: &amount, Met: "yes"}}
	kept.Now = "else"
	kept.Readings = []client.DecisionReading{{Path: "big", Field: "classify.amount", Is: "greater_than", Value: "1000", Met: "unknown"}}
	got := FormatReport(client.TaskReport{Decisions: []client.TaskDecision{first, kept, decision(client.DecidedByUnknown), decision(client.DecidedByPerson)}})
	want := `
DECISIONS
  route: big, by its rules
    big: classify.amount greater_than "1000"? yes ("1850")
  route: big, kept from an earlier round; the rules would now give else
    big: classify.amount greater_than "1000"? unknown (no value)
  route: big, because a value was missing
  route: big, chosen by a person because a value was missing
`
	if !strings.Contains(got, want) {
		t.Errorf("report =\n%s\nwant in it\n%s", got, want)
	}
}

// setStdin gives the test a standard input with the text.
func setStdin(t *testing.T, text string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdin
	os.Stdin = input
	t.Cleanup(func() {
		os.Stdin = previous
		_ = input.Close()
	})
}

func TestConfigTry(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "goworker.json")
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":` + strconv.Quote(root) + `}},"profiles":{"p":{"adapter":"fake"}},"workflows":{"w":{"projects":["repo"],
		"inputs":{"amount":{"type":"decimal"}},"steps":[{"id":"route","type":"decision","paths":[{"name":"big","rules":[{"field":"input.amount","is":"greater_than","value":"1000"}],"steps":[{"id":"a","type":"agent","profile":"p"}]}]},
			{"id":"split","type":"parallel","branches":[{"name":"one","steps":[{"id":"inner","type":"decision","paths":[{"name":"small","rules":[{"field":"input.amount","is":"less_than","value":"10"}]}]}]},
				{"name":"two","steps":[{"id":"b","type":"agent","profile":"p"}]}]}]}}}`
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	deps := Deps{Adapters: manifest.Adapters{{Name: "fake"}}}
	for _, tt := range []struct {
		name, stdin string
		args        []string
		want        string
		status      int
	}{
		{"path of its rules", "", []string{"w", "route", "--values", `{"input.amount":1000.01}`}, `{"path":"big","readings":[`, 0},
		{"last path", "", []string{"w", "route", "--values", `{"input.amount":1000}`}, `{"path":"else","readings":[`, 0},
		{"no values", "", []string{"w", "route"}, `{"missing":["input.amount"],"readings":[`, 0},
		{"values from the input", `{"input.amount":2000}`, []string{"w", "route", "--values", "-"}, `{"path":"big","readings":[`, 0},
		{"decision in a parallel branch", "", []string{"w", "inner", "--values", `{"input.amount":1}`}, `{"path":"small","readings":[`, 0},
		{"no decision given", "", []string{"w"}, "", 2},
		{"too many arguments", "", []string{"w", "route", "extra"}, "", 2},
		{"values are no object", "", []string{"w", "route", "--values", "1000"}, "", 2},
		{"no such workflow", "", []string{"x", "route"}, "", 1},
		{"step of another type", "", []string{"w", "a"}, "", 1},
		{"field that no rule reads", "", []string{"w", "route", "--values", `{"amount":1}`}, "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setStdin(t, tt.stdin)
			var err error
			out := captureStdout(t, func() {
				err = Run(t.Context(), deps, nil, append([]string{"config", "try", file}, tt.args...), "")
			})
			if (err == nil) != (tt.status == 0) || err != nil && ExitStatus(err) != tt.status || !strings.HasPrefix(out, tt.want) || tt.want == "" && out != "" {
				t.Errorf("printed %q, %v, want %q and status %d", out, err, tt.want, tt.status)
			}
		})
	}
}

func TestAnswerTask(t *testing.T) {
	c, requests := startRecordingDaemon(t, map[string]canned{
		"GET /tasks/t_1":         {body: `{"id":"t_1","status":"paused","reason":"answer_needed","answer_needed":{"number":2,"step":"write","text":"Which order?"}}`},
		"POST /tasks/t_1/answer": {body: `{"id":"t_1","status":"ready"}`},
		"GET /tasks/t_2":         {body: `{"id":"t_2","status":"running"}`},
	})
	out := captureStdout(t, func() {
		if err := Run(t.Context(), Deps{}, c, []string{"answer", "t_1", "order 812"}, ""); err != nil {
			t.Error(err)
		}
	})
	sent := requests()
	if len(sent) != 2 || sent[1].Body != `{"number":2,"answer":"order 812"}` || !strings.Contains(out, `"status":"ready"`) {
		t.Errorf("sent %+v, printed %q", sent, out)
	}
	if err := Run(t.Context(), Deps{}, c, []string{"answer", "t_2", "812"}, ""); ExitStatus(err) != 4 || !strings.Contains(err.Error(), "t_2 is running and does not wait for an answer") {
		t.Errorf("answer for a running task = %v", err)
	}
	for _, args := range [][]string{{"answer"}, {"answer", "t_1"}, {"answer", "t_1", "order", "812"}, {"result"}, {"result", "t_1", "more"}, {"workflows", "a", "b"}} {
		if err := Run(t.Context(), Deps{}, c, args, ""); ExitStatus(err) != 2 {
			t.Errorf("%v = %v, want a usage error", args, err)
		}
	}
}

func TestWorkflowsCommand(t *testing.T) {
	c, _ := startRecordingDaemon(t, map[string]canned{
		"GET /workflows":        {body: `{"workflows":[{"name":"build","projects":["app"],"inputs":[],"returns":[],"actions":[]},{"name":"reply","projects":["app"],"inputs":[],"returns":[],"actions":[]}]}`},
		"GET /tasks/t_1/result": {body: `{"task":"t_1","status":"succeeded","finished":true,"text":"Done.","changed_files":[],"actions":[]}`},
	})
	for _, tt := range []struct {
		args       []string
		want, skip string
	}{
		{[]string{"workflows"}, `"name":"build"`, "{\n"},
		{[]string{"workflows", "reply"}, `"name":"reply"`, `"build"`},
		{[]string{"result", "t_1"}, `"text":"Done."`, "{\n"},
	} {
		out := captureStdout(t, func() {
			if err := Run(t.Context(), Deps{}, c, tt.args, ""); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, tt.want) || strings.Contains(out, tt.skip) {
			t.Errorf("%v printed %q", tt.args, out)
		}
	}
	if err := Run(t.Context(), Deps{}, c, []string{"workflows", "gone"}, ""); err == nil || !strings.Contains(err.Error(), "workflow not found") {
		t.Errorf("unknown workflow = %v", err)
	}
}
