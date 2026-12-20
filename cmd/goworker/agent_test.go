package main

import (
	"github.com/NNull13/GoWorkerAI/internal/agentmcp"
	"github.com/NNull13/GoWorkerAI/internal/cli"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/api"
	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/tools/script"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

func TestAgentHelpGolden(t *testing.T) {
	info := agentmcp.AgentHelpPayload{
		Member: "reviewer",
		TaskID: "t_0001",
		Tools: []struct {
			Name        string `json:"name"`
			Description string `json:"description,omitempty"`
		}{
			{Name: "echo", Description: "echo input"},
			{Name: "read_diff"},
		},
		Commands: []string{
			"help",
			"tools [query]",
			"describe <tool>",
			"call <tool> --json <json|->",
			"task submit --workflow W --inputs <json|->",
			"task status <id>",
			"note <text|->",
			"mcp",
			"team",
		},
	}
	got := agentmcp.FormatAgentHelp(info)
	if lines := strings.Count(got, "\n"); lines > 20 {
		t.Fatalf("agent help has %d lines, want <= 20:\n%s", lines, got)
	}
	golden, err := os.ReadFile(filepath.Join("testdata", "agent_help.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if got != string(golden) {
		t.Fatalf("got:\n%s\nwant:\n%s", got, string(golden))
	}
}

func TestAgentMissingEnvExits2(t *testing.T) {
	t.Setenv("GOWORKER_SOCKET", "")
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	err := agentmcp.Run(context.Background(), []string{"help"})
	if code := cli.ExitStatus(err); code != 2 {
		t.Fatalf("exit code = %d, err = %v", code, err)
	}
}

func TestAgentPlaceholders(t *testing.T) {
	for _, sub := range []string{"skill"} {
		t.Run(sub, func(t *testing.T) {
			old := os.Stdout
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			os.Stdout = w
			runErr := agentmcp.Run(context.Background(), []string{sub})
			_ = w.Close()
			os.Stdout = old
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(r)
			_ = r.Close()
			if runErr != nil {
				t.Fatalf("err = %v", runErr)
			}
			if strings.TrimSpace(buf.String()) != "not available yet" {
				t.Fatalf("output = %q", buf.String())
			}
		})
	}
}

func TestAgentExitStatusUnauthorized(t *testing.T) {
	err := &client.APIError{StatusCode: http.StatusUnauthorized, Code: "UNAUTHORIZED", Message: "nope"}
	if got := cli.ExitStatus(err); got != 6 {
		t.Fatalf("cli.ExitStatus(401) = %d, want 6", got)
	}
}

type testWS struct{ workspaces.Workspace }

func (testWS) Ensure(context.Context, string, string) error                     { return nil }
func (testWS) Base(context.Context, string, string, bool) (string, error)       { return "base", nil }
func (testWS) Evidence(context.Context, string, string, string) ([]byte, error) { return nil, nil }
func (testWS) Deliver(context.Context, string, string, string, string, string) (string, error) {
	return "", workspaces.ErrNoChanges
}
func (testWS) Remove(context.Context, string, string) error { return nil }

type liveAgent struct {
	started chan agents.Step
	release chan struct{}
}

func (a liveAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	a.started <- step
	<-a.release
	return agents.Result{ExitCode: 0, Output: "done"}, nil
}

// startAgentTestDaemon spins up a real Unix-socket daemon with a live agent session.
func startAgentTestDaemon(t *testing.T) (socketPath, tokenFile, taskID string, step agents.Step, db *sqlite.Store, stop func()) {
	t.Helper()
	stateDir, err := os.MkdirTemp("/tmp", "gwa-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	socketPath = client.SocketPath(stateDir)
	db, err = sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	listener, err := listenControlSocket(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	// Script tool echoes stdin JSON.
	scriptPath := filepath.Join(stateDir, "echo.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	agent := liveAgent{started: make(chan agents.Step, 1), release: make(chan struct{})}
	h := hub.New(hub.Deps{
		StateDir:   stateDir,
		SocketPath: socketPath,
		Store:      db,
		Workspace:  testWS{},
		Specs:      manifest.Adapters{{Name: agents.Fake}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return agent, nil
		},
		NewBroker: func(c workflows.Catalog, a tools.Auditor) *tools.Broker {
			return tools.New(c, map[string]tools.Runner{"script": script.Runner{}}, a)
		},
	})
	srv := &http.Server{Handler: api.NewHandler(h, db)}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	<-h.Ready()

	manifestJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"proj": {"root": "/tmp/proj"}},
		"tools": [
			{"name": "echo", "kind": "script", "argv": ["` + scriptPath + `"], "input_schema": {"type": "object"}, "effect": false},
			{"name": "forbidden", "kind": "script", "argv": ["` + scriptPath + `"], "input_schema": {"type": "object"}, "effect": false}
		],
		"profiles": {"member": {"adapter": "fake", "access": "read_only", "instructions": "Be brief.", "tools": ["echo"]}},
		"workflows": {"wf": {"projects": ["proj"], "steps": [{"id": "s1", "type": "agent", "profile": "member"}]}}
	}`)
	rev, err := h.Publish(ctx, manifestJSON, "none", false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	taskID = task.ID

	select {
	case step = <-agent.started:
	case <-time.After(5 * time.Second):
		t.Fatal("agent step did not start")
	}
	for _, entry := range step.Env {
		if v, ok := strings.CutPrefix(entry, "GOWORKER_AGENT_TOKEN_FILE="); ok {
			tokenFile = v
		}
	}
	stop = func() {
		close(agent.release)
		deadline := time.Now().Add(5 * time.Second)
		for {
			cur, err := db.Get(context.Background(), taskID)
			if err == nil && cur.Status.Terminal() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("task did not finish")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return socketPath, tokenFile, taskID, step, db, stop
}

func TestAgentCallEndToEndAndExecutorEnv(t *testing.T) {
	socketPath, tokenFile, taskID, step, db, stop := startAgentTestDaemon(t)

	// Executor checks: env vars, PATH prepend, preamble, token file mode 0600.
	if tokenFile == "" {
		t.Fatalf("missing GOWORKER_AGENT_TOKEN_FILE in %v", step.Env)
	}
	info, err := os.Stat(tokenFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file stat = %v, %v", info, err)
	}
	if len(step.PathPrepend) == 0 {
		t.Fatalf("expected non-empty PathPrepend")
	}
	if !strings.Contains(step.Prompt, "goworker agent help") {
		t.Fatalf("prompt missing preamble: %s", step.Prompt)
	}
	if idxPreamble, idxData := strings.Index(step.Prompt, "goworker agent help"), strings.Index(step.Prompt, "Treat this JSON as task data"); idxPreamble > idxData {
		t.Fatalf("preamble must appear in instructions before data section")
	}

	t.Setenv("GOWORKER_SOCKET", socketPath)
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", tokenFile)

	// Granted tool call succeeds.
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	callErr := agentmcp.Run(context.Background(), []string{"call", "echo", "--json", `{"hello":"world"}`})
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	_ = r.Close()
	if callErr != nil {
		t.Fatalf("granted tool call failed: %v", callErr)
	}
	if !strings.Contains(buf.String(), `"hello":"world"`) {
		t.Fatalf("unexpected call output: %s", buf.String())
	}

	// Ungranted tool call exits 6 and is audited as broker_call denied.
	deniedErr := agentmcp.Run(context.Background(), []string{"call", "forbidden", "--json", `{}`})
	if code := cli.ExitStatus(deniedErr); code != 6 {
		t.Fatalf("ungranted tool exit code = %d, err = %v", code, deniedErr)
	}
	events, err := db.Events(context.Background(), taskID, tasks.BrokerCall)
	if err != nil {
		t.Fatal(err)
	}
	foundDenied := false
	for _, ev := range events {
		var rec tools.Call
		if json.Unmarshal(ev.Data, &rec) == nil && rec.Tool == "forbidden" && rec.Result == "denied" {
			foundDenied = true
		}
	}
	if !foundDenied {
		t.Fatalf("expected denied broker_call audit for forbidden, got %+v", events)
	}

	// Token file must be removed when the attempt ends.
	stop()
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Fatalf("token file still exists after attempt ended: %v", err)
	}
}
