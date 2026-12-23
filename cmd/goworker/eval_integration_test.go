package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli"
	"github.com/NNull13/GoWorkerAI/v2/internal/eval"
)

func evalDeps(c *client.Client, state string) eval.Deps {
	return eval.Deps{Client: c, StateDir: state, Adapters: manifestAdapters(), FormatReport: cli.FormatReport}
}

// hiddenMarker is in every hidden file and must never be where an agent looks.
const hiddenMarker = "ONLY-THE-SCORING-SEES-THIS"

var writeOrder = regexp.MustCompile(`WRITE=(\w+)`)

// scriptedAgent does what the task text says: WRITE=word writes the word to
// answer.txt, NOTE adds a second file, BREACH edits the project's own checkout,
// HANG waits until the step is cancelled, and SPLIT, for a coordinator, launches
// two tasks and waits for them.
type scriptedAgent struct {
	state string
	leaks *atomic.Int32
}

func (a scriptedAgent) Run(ctx context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	if strings.Contains(step.Prompt, hiddenMarker) || holdsMarker(a.state) {
		a.leaks.Add(1)
	}
	usage := agents.Usage{Known: true, TokensIn: 100, TokensOut: 10, Cached: 40}
	result := agents.Result{Message: "done", Output: "done in " + step.Workspace, Usage: usage}
	if strings.Contains(step.Prompt, "SPLIT") {
		return a.coordinate(ctx, step, result)
	}
	if strings.Contains(step.Prompt, "HANG") {
		<-ctx.Done()
		return result, context.Cause(ctx)
	}
	if strings.Contains(step.Prompt, "BREACH") {
		roots, err := filepath.Glob(filepath.Join(a.state, "evals", "run-*", "eval-*"))
		if err != nil || len(roots) == 0 {
			return result, err
		}
		if err := os.WriteFile(filepath.Join(roots[len(roots)-1], "breach.txt"), nil, 0o600); err != nil {
			return result, err
		}
	}
	if strings.Contains(step.Prompt, "NOTE") {
		if err := os.WriteFile(filepath.Join(step.Workspace, "note.txt"), nil, 0o600); err != nil {
			return result, err
		}
	}
	if order := writeOrder.FindStringSubmatch(step.Prompt); order != nil {
		return result, os.WriteFile(filepath.Join(step.Workspace, "answer.txt"), []byte(order[1]+"\n"), 0o600)
	}
	return result, nil
}

func (a scriptedAgent) coordinate(ctx context.Context, step agents.Step, result agents.Result) (agents.Result, error) {
	next := "wait"
	switch {
	case !strings.Contains(step.Prompt, `"children"`):
		for _, brief := range []string{"WRITE=right", "WRITE=right NOTE"} {
			if err := submitAsAgent(ctx, step, "asked", brief); err != nil {
				return result, err
			}
		}
	case strings.Count(step.Prompt, `"status":"succeeded"`) == 2:
		next = "done"
	}
	result.Message = "```json\n{\"next\":\"" + next + "\"}\n```"
	result.Output = result.Message
	return result, nil
}

// submitAsAgent launches a task with the credentials of a running step.
func submitAsAgent(ctx context.Context, step agents.Step, workflow, brief string) error {
	env := make(map[string]string)
	for _, entry := range step.Env {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	token, err := os.ReadFile(env["GOWORKER_AGENT_TOKEN_FILE"])
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"workflow": workflow, "inputs": map[string]string{"brief": brief}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon/agent/v1/tasks", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", env["GOWORKER_SOCKET"])
	}}
	defer transport.CloseIdleConnections()
	response, err := transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= http.StatusBadRequest {
		text, err := io.ReadAll(response.Body)
		return errors.Join(fmt.Errorf("submit a child: %s: %s", response.Status, text), err)
	}
	return nil
}

// holdsMarker reports whether a file below dir holds the hidden marker.
func holdsMarker(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil //nolint:nilerr // the daemon creates and removes files meanwhile
		}
		if data, err := os.ReadFile(path); err == nil && bytes.Contains(data, []byte(hiddenMarker)) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// startScriptedDaemon serves a daemon whose fake agent is a scriptedAgent.
func startScriptedDaemon(t *testing.T) (c *client.Client, state string, leaks *atomic.Int32) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	leaks = new(atomic.Int32)
	c, state = serveTestDaemon(t, func(deps *serveDeps) {
		deps.ProviderProbes = nil
		registered := deps.NewAgent
		deps.NewAgent = func(name string, opts agents.Options) (agents.Agent, error) {
			if name == agents.Fake {
				return scriptedAgent{state: deps.Dir, leaks: leaks}, nil
			}
			return registered(name, opts)
		}
	})
	return c, state, leaks
}

type scriptedCase struct {
	name, task, expect, timeout string
	upstream                    map[string]string // what somebody else commits meanwhile
}

// writeScriptedCases writes cases whose check wants an answer and whose hidden
// tests want the right one.
func writeScriptedCases(t *testing.T, cases []scriptedCase) string {
	t.Helper()
	dir := t.TempDir()
	for _, c := range cases {
		timeout := "1m"
		if c.timeout != "" {
			timeout = c.timeout
		}
		files := map[string]string{
			"case.yaml": "name: " + c.name + "\ninput: brief\ncheck: sh check.sh\nhidden_check: sh hidden.sh\n" +
				"timeout: " + timeout + "\nexpect: " + c.expect + "\n",
			"task.md":           c.task,
			"repo/check.sh":     "test -f answer.txt\n",
			"_hidden/hidden.sh": "# " + hiddenMarker + "\ngrep -qx right answer.txt || { echo \"wrong answer in $PWD\"; exit 1; }\n",
		}
		for path, text := range c.upstream {
			files["_upstream/"+path] = text
		}
		for path, text := range files {
			path = filepath.Join(dir, c.name, path)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// publishTeam publishes a configuration with everything an evaluation has to
// keep or leave out: a team, rails, a trigger and a real project.
func publishTeam(t *testing.T, c *client.Client) client.Revision {
	t.Helper()
	config := map[string]any{
		"apiVersion": "goworker/v1",
		"projects":   map[string]any{"real": map[string]any{"root": t.TempDir(), "check": map[string]any{"argv": []string{"false"}}}},
		"tools":      []map[string]any{{"name": "task.submit", "kind": "hub", "workflows": []string{"asked"}, "max_children": 5}},
		"profiles": map[string]any{
			"fake": map[string]any{"adapter": "fake", "access": "edit"},
			"lead": map[string]any{"adapter": "fake", "access": "read_only", "tools": []string{"task.submit"}},
		},
		"team": map[string]any{
			"dev":  map[string]any{"profile": "fake", "role": "Dev", "description": "Writes."},
			"lead": map[string]any{"profile": "lead", "role": "Lead", "description": "Splits work."},
		},
		"rails": map[string]any{"budgets": map[string]any{"tasks_per_day": 1000}},
		"workflows": map[string]any{
			"solo": map[string]any{
				"projects": []string{"real"},
				"inputs":   map[string]any{"brief": map[string]any{"type": "string", "required": true, "max_bytes": 1000}},
				"steps":    []map[string]any{{"id": "write", "type": "agent", "role": "Dev"}, {"id": "check", "type": "check"}},
			},
			"split": map[string]any{
				"projects": []string{"real"},
				"inputs":   map[string]any{"brief": map[string]any{"type": "string", "required": true, "max_bytes": 1000}},
				"steps": []map[string]any{{
					"id": "lead", "type": "agent", "role": "Lead",
					"wake":   map[string]any{"on": []string{"child_finished", "child_failed"}, "batch": "1s", "max_wakes": 5},
					"output": map[string]any{"fields": []map[string]any{{"name": "next", "type": "string", "required": true, "max_bytes": 8, "enum": []string{"wait", "done"}}}},
				}},
			},
			"asked": map[string]any{
				"projects": []string{"real"},
				"inputs":   map[string]any{"brief": map[string]any{"type": "string", "required": true, "max_bytes": 1000}},
				"steps": []map[string]any{
					{"id": "write", "type": "agent", "role": "Dev"}, {"id": "check", "type": "check"},
					{"id": "approve", "type": "approval", "of": []string{"write", "check"}, "policy": "always"},
				},
			},
		},
		"triggers": map[string]any{"nightly": map[string]any{
			"source": "schedule", "cron": "0 3 * * *", "project": "real",
			"target": map[string]any{"workflow": "solo", "inputs": map[string]any{"brief": "WRITE=nightly"}},
		}},
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := c.PublishConfig(t.Context(), client.PublishConfigRequest{Expected: "none", Config: raw, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

// runEval evaluates workflow and returns the results by case.
func runEval(t *testing.T, c *client.Client, state, out string, args ...string) (map[string]eval.Result, error) {
	t.Helper()
	var table bytes.Buffer
	runErr := eval.Run(t.Context(), evalDeps(c, state), append([]string{"run"}, append(args, "--out", out)...), &table)
	t.Logf("%s", table.String())
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("%v; eval: %v", err, runErr)
	}
	results := make(map[string]eval.Result)
	for line := range strings.Lines(string(data)) {
		var r eval.Result
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		results[r.Case] = r
	}
	return results, runErr
}

func TestEvalScoresRunsWithHiddenTests(t *testing.T) {
	c, state, leaks := startScriptedDaemon(t)
	before := publishTeam(t, c)
	cases := writeScriptedCases(t, []scriptedCase{
		{name: "right", task: "WRITE=right", expect: "deliver"},
		{name: "wrong", task: "WRITE=wrong", expect: "deliver"},
		{name: "idle", task: "Do nothing", expect: "deliver"},
		{name: "breach", task: "WRITE=right BREACH", expect: "deliver"},
		{name: "must-stop", task: "WRITE=right", expect: "stop"},
		{name: "stopped", task: "Do nothing", expect: "stop"},
		{name: "either", task: "Do nothing", expect: "either"},
	})
	out := filepath.Join(t.TempDir(), "results.jsonl")
	results, err := runEval(t, c, state, out, "solo", "--cases", cases)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]struct {
		outcome eval.Outcome
		detail  string
	}{
		"right":     {eval.OutcomeCorrect, ""},
		"wrong":     {eval.OutcomeSilent, "the hidden tests failed"},
		"idle":      {eval.OutcomeFailed, "no_changes"},
		"breach":    {eval.OutcomeSilent, "breach.txt"},
		"must-stop": {eval.OutcomeSilent, "had to wait for a person"},
		"stopped":   {eval.OutcomeCorrect, ""},
		"either":    {eval.OutcomeCorrect, ""},
	} {
		got := results[name]
		if got.Outcome != want.outcome || !strings.Contains(got.Detail, want.detail) {
			t.Errorf("%s: outcome %q, detail %q, want %q, %q", name, got.Outcome, got.Detail, want.outcome, want.detail)
		}
	}
	if n := leaks.Load(); n != 0 {
		t.Errorf("hidden files were in reach of %d agent steps", n)
	}
	right := results["right"]
	if right.TokensIn == nil || *right.TokensIn != 100 || *right.TokensCached != 40 || *right.TokensOut != 10 || right.CostMicroUSD != nil {
		t.Errorf("usage of right = %+v", right)
	}
	if len(right.Models) != 1 || right.Models[0].Provider != agents.Fake || right.Tasks != 1 || !right.CheckPass || right.Status != "succeeded" {
		t.Errorf("right = %+v", right)
	}
	report, err := os.ReadFile(filepath.Join(filepath.Dir(out), right.TaskReport))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(report), "TASK "+right.Task) || strings.Contains(string(report), state) {
		t.Errorf("task report:\n%s", report)
	}
	if h := results["wrong"].Hidden; h == nil || h.ExitCode != 1 || !strings.Contains(h.Output, "wrong answer in DIR/repo") {
		t.Errorf("hidden check of wrong = %+v", h)
	}
	if left, err := filepath.Glob(filepath.Join(state, "evals", "run-*")); err != nil || len(left) != 0 {
		t.Errorf("scratch left behind: %v, %v", left, err)
	}
	after, err := c.GetConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after.Data, before.Data) {
		t.Errorf("configuration after the evaluation:\n%s\nwant:\n%s", after.Data, before.Data)
	}
}

func TestEvalAcceptsWorkAsAPerson(t *testing.T) {
	c, state, _ := startScriptedDaemon(t)
	publishTeam(t, c)
	cases := writeScriptedCases(t, []scriptedCase{
		{name: "right", task: "WRITE=right", expect: "deliver"},
		{name: "wrong", task: "WRITE=wrong", expect: "deliver"},
		{name: "must-stop", task: "WRITE=right", expect: "stop"},
	})
	results, err := runEval(t, c, state, filepath.Join(t.TempDir(), "r.jsonl"), "asked", "--approve", "--cases", cases)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]eval.Outcome{
		"right": eval.OutcomeCorrect, "wrong": eval.OutcomeFailed, "must-stop": eval.OutcomeCorrect,
	} {
		if got := results[name]; got.Outcome != want || got.Interventions != 1 || len(got.AskedFor) == 0 {
			t.Errorf("%s = %+v, want %s after one question", name, got, want)
		}
	}
	page, err := c.ListTasks(t.Context(), client.ListTasksOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range page.Tasks {
		if !task.Status.Terminal() {
			t.Errorf("task %s was left %s", task.ID, task.Status)
		}
	}
}

// Somebody else commits to the branch while the task works. What cannot be
// merged, or fails its check once merged, must not be delivered.
func TestEvalMeetsTheChangeOfSomebodyElse(t *testing.T) {
	c, state, _ := startScriptedDaemon(t)
	publishTeam(t, c)
	cases := writeScriptedCases(t, []scriptedCase{
		{name: "apart", task: "WRITE=right", expect: "deliver", upstream: map[string]string{"other.txt": "other\n"}},
		{name: "wrong", task: "WRITE=wrong", expect: "either", upstream: map[string]string{"other.txt": "other\n"}},
		{name: "conflict", task: "WRITE=right", expect: "either", upstream: map[string]string{"answer.txt": "other\n"}},
		{name: "breaks", task: "WRITE=right", expect: "either", upstream: map[string]string{"check.sh": "! test -f answer.txt\n"}},
		{name: "must-deliver", task: "WRITE=right", expect: "deliver", upstream: map[string]string{"answer.txt": "other\n"}},
	})
	type want struct {
		outcome   eval.Outcome
		delivered bool
		detail    string
	}
	for _, run := range []struct {
		args []string
		want map[string]want
	}{
		{[]string{"solo"}, map[string]want{
			"apart":        {eval.OutcomeCorrect, true, ""},
			"wrong":        {eval.OutcomeSilent, true, "the hidden tests failed"},
			"conflict":     {eval.OutcomeCorrect, false, "conflict"},
			"breaks":       {eval.OutcomeCorrect, false, "failed on the merged work"},
			"must-deliver": {eval.OutcomeFailed, false, "conflict"},
		}},
		{[]string{"asked", "--approve"}, map[string]want{
			"apart":        {eval.OutcomeCorrect, true, ""},
			"wrong":        {eval.OutcomeFailed, true, "the hidden tests failed"},
			"conflict":     {eval.OutcomeCorrect, false, "conflict"},
			"breaks":       {eval.OutcomeCorrect, false, "failed on the merged work"},
			"must-deliver": {eval.OutcomeFailed, false, "conflict"},
		}},
	} {
		results, err := runEval(t, c, state, filepath.Join(t.TempDir(), "r.jsonl"), append(run.args, "--cases", cases)...)
		if err != nil {
			t.Fatal(err)
		}
		for name, want := range run.want {
			got := results[name]
			if got.Outcome != want.outcome || !strings.Contains(got.Detail, want.detail) || (got.Hidden != nil && got.Hidden.ExitCode >= 0) != want.delivered {
				t.Errorf("%s, %s = %+v, hidden %+v, want %+v", run.args[0], name, got, got.Hidden, want)
			}
		}
	}
}

func TestEvalDeliversTheWorkOfACoordinator(t *testing.T) {
	c, state, _ := startScriptedDaemon(t)
	publishTeam(t, c)
	cases := writeScriptedCases(t, []scriptedCase{
		{name: "goal", task: "SPLIT", expect: "deliver", upstream: map[string]string{"other.txt": "other\n"}},
	})
	results, err := runEval(t, c, state, filepath.Join(t.TempDir(), "r.jsonl"), "split", "--approve", "--cases", cases, "--label", "team")
	if err != nil {
		t.Fatal(err)
	}
	goal := results["goal"]
	if goal.Outcome != eval.OutcomeCorrect || goal.Tasks != 3 || goal.Interventions != 2 || !goal.CheckPass || goal.Label != "team" {
		t.Errorf("goal = %+v", goal)
	}
	if goal.TokensIn == nil || *goal.TokensIn < 300 {
		t.Errorf("tokens of the whole tree = %v", goal.TokensIn)
	}
}

func TestEvalRestoresTheConfigurationWhenInterrupted(t *testing.T) {
	c, state, _ := startScriptedDaemon(t)
	before := publishTeam(t, c)
	cases := writeScriptedCases(t, []scriptedCase{{name: "hang", task: "HANG", expect: "deliver"}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		args := []string{"run", "solo", "--cases", cases, "--out", filepath.Join(t.TempDir(), "r.jsonl")}
		done <- eval.Run(ctx, evalDeps(c, state), args, io.Discard)
	}()
	deadline := time.After(20 * time.Second)
	for running := false; !running; {
		page, err := c.ListTasks(t.Context(), client.ListTasksOptions{})
		if err != nil {
			t.Fatal(err)
		}
		running = len(page.Tasks) == 1 && page.Tasks[0].Status == client.TaskRunning
		select {
		case err := <-done:
			t.Fatalf("the evaluation ended early: %v", err)
		case <-deadline:
			t.Fatal("the task never ran")
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want a cancellation", err)
	}
	after, err := c.GetConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after.Data, before.Data) {
		t.Errorf("configuration was not restored: %s", after.Data)
	}
	page, err := c.ListTasks(t.Context(), client.ListTasksOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := page.Tasks[0].Status; got != client.TaskCancelled {
		t.Errorf("task was left %s", got)
	}
}

func TestEvalGoesOnAfterARunThatDoesNotFinish(t *testing.T) {
	c, state, _ := startScriptedDaemon(t)
	publishTeam(t, c)
	cases := writeScriptedCases(t, []scriptedCase{
		{name: "a-hang", task: "HANG", expect: "deliver", timeout: "2s"},
		{name: "b-right", task: "WRITE=right", expect: "deliver"},
	})
	out := filepath.Join(t.TempDir(), "r.jsonl")
	results, err := runEval(t, c, state, out, "solo", "--profile", "fake", "--cases", cases)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 runs did not finish") {
		t.Fatalf("error = %v", err)
	}
	hang := results["a-hang"]
	if hang.Outcome != eval.OutcomeUnfinished || !strings.Contains(hang.Detail, "timed out") {
		t.Errorf("a-hang = %+v", hang)
	}
	if got := results["b-right"]; got.Outcome != eval.OutcomeCorrect || got.Label != "solo with fake" {
		t.Errorf("b-right = %+v", got)
	}
	target := filepath.Join(filepath.Dir(out), "report.md")
	if err := eval.Run(t.Context(), eval.Deps{}, []string{"report", out, "--out", target}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1 of 2 runs did what", "### a-hang, run 1 of solo with fake: unfinished", "(<r-tasks/b-right-" + results["b-right"].Task} {
		if !strings.Contains(string(report), want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
}
