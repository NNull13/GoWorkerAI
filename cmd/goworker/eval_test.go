package main

import (
	"github.com/NNull13/GoWorkerAI/internal/eval"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestEvalGoldenCasesFail(t *testing.T) {
	if testing.Short() {
		t.Skip("runs Go tests in fixtures")
	}
	cases, err := eval.Cases("../../evals/cases")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("got %d cases", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			if err := eval.CopyRepo(c, repo); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("go", "test", "./...")
			cmd.Dir = repo
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("fixture unexpectedly passed: %s", output)
			}
		})
	}
}
func TestEvalList(t *testing.T) {
	var out bytes.Buffer
	err := eval.Run(t.Context(), nil, "", manifestAdapters(), []string{"list", "--cases", "../../evals/cases"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	want := "comparison\nerror-check\nnil-map\noff-by-one\noverflow\nstring-trim\n"
	if out.String() != want {
		t.Fatalf("got %q", out.String())
	}
}
func TestEvalRejectsApproval(t *testing.T) {
	d := startDaemonTest(t)
	d.publish(t, "none", "demo", "Fix it")
	c := client.New(client.SocketPath(d.state))
	defer c.CloseIdleConnections()
	err := eval.Run(t.Context(), c, d.state, manifestAdapters(), []string{"run", "demo", "--profile", "fake", "--cases", "../../evals/cases"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "approval") {
		t.Fatalf("got %v", err)
	}
}
func TestEvalRefusesWhileWorkIsUnfinished(t *testing.T) {
	d := startDaemonTest(t)
	d.publish(t, "none", "demo", "Fix it")
	c := client.New(client.SocketPath(d.state))
	defer c.CloseIdleConnections()
	if _, err := c.SubmitTask(t.Context(), client.SubmitTaskRequest{Workflow: "demo", Project: "sandbox", Inputs: json.RawMessage(`{"issue":"pending"}`)}); err != nil {
		t.Fatal(err)
	}
	err := eval.Run(t.Context(), c, d.state, manifestAdapters(), []string{"run", "demo", "--profile", "fake", "--cases", "../../evals/cases"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "idle hub") {
		t.Fatalf("got %v", err)
	}
}

func TestEvalRunFake(t *testing.T) {
	d := startDaemonTest(t)
	raw := d.manifest(t, "demo", "Fix it")
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	wf := cfg["workflows"].(map[string]any)["demo"].(map[string]any)
	wf["steps"] = wf["steps"].([]any)[:2]
	raw, _ = json.Marshal(cfg)
	c := client.New(client.SocketPath(d.state))
	defer c.CloseIdleConnections()
	if _, err := c.PublishConfig(context.Background(), client.PublishConfigRequest{Expected: "none", Config: raw}); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(t.TempDir(), "result.jsonl")
	var out bytes.Buffer
	err := eval.Run(t.Context(), c, d.state, manifestAdapters(), []string{"run", "demo", "--profile", "fake", "--cases", "../../evals/cases", "--out", report}, &out)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 6 {
		t.Fatalf("got %d rows: %s", len(lines), data)
	}
	for _, line := range lines {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"case", "check_pass", "fix_attempts", "tokens_in", "tokens_out", "cost_micro_usd", "wall_time_ms"} {
			if _, ok := row[key]; !ok {
				t.Fatalf("missing %s", key)
			}
		}
		if row["check_pass"] != false {
			t.Fatalf("fake unexpectedly fixed case: %s", line)
		}
	}
	if !strings.Contains(out.String(), "TOTAL") {
		t.Fatal(out.String())
	}
}
