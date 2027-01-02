package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/client/repository"
	"github.com/NNull13/GoWorkerAI/v2/examples"
	"github.com/NNull13/GoWorkerAI/v2/internal/agentmcp"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/claude"
	"github.com/NNull13/GoWorkerAI/v2/internal/api"
	"github.com/NNull13/GoWorkerAI/v2/internal/cli"
	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
	"github.com/NNull13/GoWorkerAI/v2/internal/eval"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools/script"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

var (
	//go:embed testdata/agent_help.golden
	agentHelpGolden string
	//go:embed testdata/team_table.golden
	teamTableGolden string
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
	if got != agentHelpGolden {
		t.Fatalf("got:\n%s\nwant:\n%s", got, agentHelpGolden)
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

func (testWS) Ensure(context.Context, string, string, string, string) (string, error) { return "", nil }
func (testWS) Base(context.Context, string, string, string) (string, error)           { return "base", nil }
func (testWS) Evidence(context.Context, string, string, string, string) ([]byte, error) {
	return nil, nil
}

func (testWS) Deliver(context.Context, string, string, string, string, string, string) (name, commit string, err error) {
	return "", "", workspaces.ErrNoChanges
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

// agentTestDaemon is a real Unix-socket daemon with a live agent session.
type agentTestDaemon struct {
	socketPath, tokenFile, taskID string
	step                          agents.Step
	db                            *sqlite.Store
	// stop releases the agent and waits until the task finishes.
	stop func()
}

// startAgentTestDaemon spins up a real Unix-socket daemon with a live agent session.
func startAgentTestDaemon(t *testing.T) agentTestDaemon {
	t.Helper()
	stateDir, err := os.MkdirTemp("/tmp", "gwa-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	socketPath := client.SocketPath(stateDir)
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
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
	clitest.Write(t, scriptPath, "cat")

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
	operatorToken, err := writeOperatorToken(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: api.NewHandler(h, db, operatorToken)}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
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
	var step agents.Step
	select {
	case step = <-agent.started:
	case <-time.After(5 * time.Second):
		t.Fatal("agent step did not start")
	}
	var tokenFile string
	for _, entry := range step.Env {
		if v, ok := strings.CutPrefix(entry, "GOWORKER_AGENT_TOKEN_FILE="); ok {
			tokenFile = v
		}
	}
	stop := func() {
		close(agent.release)
		deadline := time.Now().Add(5 * time.Second)
		for {
			cur, err := db.Get(context.Background(), task.ID)
			if err == nil && cur.Status.Terminal() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("task did not finish")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return agentTestDaemon{socketPath: socketPath, tokenFile: tokenFile, taskID: task.ID, step: step, db: db, stop: stop}
}

func TestAgentCallEndToEndAndExecutorEnv(t *testing.T) {
	d := startAgentTestDaemon(t)

	// Executor checks: env vars, PATH prepend, preamble, token file mode 0600.
	if d.tokenFile == "" {
		t.Fatalf("missing GOWORKER_AGENT_TOKEN_FILE in %v", d.step.Env)
	}
	info, err := os.Stat(d.tokenFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file stat = %v, %v", info, err)
	}
	if len(d.step.PathPrepend) == 0 {
		t.Fatalf("expected non-empty PathPrepend")
	}
	if !strings.Contains(d.step.Prompt, "goworker agent help") {
		t.Fatalf("prompt missing preamble: %s", d.step.Prompt)
	}
	if idxPreamble, idxData := strings.Index(d.step.Prompt, "goworker agent help"), strings.Index(d.step.Prompt, "Treat this JSON as task data"); idxPreamble > idxData {
		t.Fatalf("preamble must appear in instructions before data section")
	}

	t.Setenv("GOWORKER_SOCKET", d.socketPath)
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", d.tokenFile)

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
	events, err := d.db.Events(context.Background(), d.taskID, tasks.BrokerCall)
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

	// Token file must be removed when the attempt ends, which is right after the
	// task says that it ended.
	d.stop()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		_, err := os.Stat(d.tokenFile)
		if os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("token file still exists after attempt ended: %v", err)
		}
	}
}

func TestAgentMCPStdio(t *testing.T) {
	d := startAgentTestDaemon(t)
	defer d.stop()

	t.Setenv("GOWORKER_SOCKET", d.socketPath)
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", d.tokenFile)

	ac, err := agentmcp.NewClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Close()

	requests := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"msg":"ping"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"forbidden","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := agentmcp.ServeMCP(context.Background(), ac, strings.NewReader(requests), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d responses, want 4:\n%s", len(lines), out.String())
	}

	var initResp, listResp, callResp, errResp struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil || !strings.Contains(string(initResp.Result), `"protocolVersion"`) {
		t.Fatalf("init = %s, %v", lines[0], err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil || !strings.Contains(string(listResp.Result), `"echo"`) || strings.Contains(string(listResp.Result), "forbidden") {
		t.Fatalf("tools/list = %s, %v", lines[1], err)
	}
	if err := json.Unmarshal([]byte(lines[2]), &callResp); err != nil || !strings.Contains(string(callResp.Result), `"isError":false`) || !strings.Contains(string(callResp.Result), `ping`) {
		t.Fatalf("tools/call ok = %s, %v", lines[2], err)
	}
	if err := json.Unmarshal([]byte(lines[3]), &errResp); err != nil || !strings.Contains(string(errResp.Result), `"isError":true`) {
		t.Fatalf("tools/call err = %s, %v", lines[3], err)
	}
}

// TestCLIProcess lets the parent observe main's exit code and stderr.
func TestCLIProcess(_ *testing.T) {
	if len(os.Args) < 3 || os.Args[2] != "--" {
		return
	}
	os.Args = append([]string{"goworker"}, os.Args[3:]...)
	main()
	os.Exit(0)
}

func cliProcess(t *testing.T, wantCode int, args ...string) (stdout, stderr string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestCLIProcess$", "--"}, args...)...)
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	err = cmd.Run()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode || ctx.Err() != nil {
		t.Fatalf("%q: want exit %d, got %v (%v)\nstdout: %s\nstderr: %s",
			args, wantCode, cmd.ProcessState, err, &out, &diagnostic)
	}
	return out.String(), diagnostic.String()
}

func requireCLIFailure(t *testing.T, code int, hint string, args ...string) {
	t.Helper()
	stdout, stderr := cliProcess(t, code, args...)
	if stdout != "" || !strings.Contains(stderr, hint) {
		t.Fatalf("%q: stdout = %q, stderr = %q, want empty stdout and stderr containing %q", args, stdout, stderr, hint)
	}
}

func cliSuccess(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stderr = captureCLIStream(t, &os.Stderr, func() {
		stdout = captureStdout(t, func() {
			if err := run(ctx, args); err != nil {
				t.Fatalf("%q: exit %d: %v", args, cli.ExitStatus(err), err)
			}
		})
	})
	return stdout, stderr
}

func cliJSON[T any](t *testing.T, args ...string) T {
	t.Helper()
	stdout, stderr := cliSuccess(t, args...)
	if stderr != "" {
		t.Fatalf("%q: unexpected stderr: %s", args, stderr)
	}
	return decodeCLIJSON[T](t, stdout)
}

func decodeCLIJSON[T any](t *testing.T, stdout string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(stdout), &value); err != nil {
		t.Fatalf("stdout is not the expected JSON: %q: %v", stdout, err)
	}
	return value
}

func writeCLIFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCLIInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	doctorManifest := writeDoctorManifest(t, dir, "fake", nil)
	for _, tt := range []struct {
		name string
		args []string
		hint string
	}{
		{"serve", []string{"serve", "extra"}, "usage: goworker [--state-dir DIR] serve"},
		{"init", []string{"init", "--unknown"}, "usage: goworker init"},
		{"config_validate", []string{"config", "validate", doctorManifest, "extra"}, "usage: goworker config validate FILE"},
		{"config_apply_empty_expect", []string{"config", "apply", doctorManifest, "--expect", ""}, "[--expect REV|none|current]"},
		{"config_show", []string{"config", "show", "extra"}, "usage: goworker config"},
		{"submit", []string{"submit", "demo", "--input", "-"}, "--project ID"},
		{"resubmit_missing", []string{"resubmit"}, "usage: goworker resubmit"},
		{"resubmit_extra", []string{"resubmit", "t_0001", "extra"}, "usage: goworker resubmit"},
		{"resubmit_flag", []string{"resubmit", "t_0001", "--bad"}, "usage: goworker resubmit"},
		{"list", []string{"list", "extra"}, "usage: goworker list [--all]"},
		{"status", []string{"status", "one", "two"}, "usage: goworker status [TASK]"},
		{"watch", []string{"watch"}, "usage: goworker watch TASK"},
		{"wait", []string{"wait"}, "usage: goworker wait TASK..."},
		{"wait_condition", []string{"wait", "t_0001", "--until", "never"}, "usage: goworker wait TASK..."},
		{"cancel", []string{"cancel"}, "usage: goworker cancel TASK [--tree]"},
		{"resume", []string{"resume", "extra"}, "usage: goworker resume [--force]"},
		{"doctor", []string{"doctor", doctorManifest, "extra"}, "usage: goworker doctor [FILE]"},
		{"approvals_list", []string{"approvals", "list", "extra"}, "usage: goworker approvals list | show TASK|APPROVAL"},
		{"approvals_show", []string{"approvals", "show"}, "usage: goworker approvals list | show TASK|APPROVAL"},
		{"approve", []string{"approve", "a_0001"}, "approve needs --hash"},
		{"reject", []string{"reject", "a_0001"}, "--reason REASON"},
		{"global_flag", []string{"--bogus", "list"}, "flag provided but not defined"},
		{"unknown_command", []string{"unknown"}, "unknown command: unknown\nrun goworker --help to list the commands"},
		{"misspelled_command", []string{"lst"}, "unknown command: lst\ndid you mean list?"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requireCLIFailure(t, 2, tt.hint, append([]string{"--state-dir", dir}, tt.args...)...)
		})
	}
}

func TestCLIUsageOutput(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		name string
		args []string // wrong arguments of the command
	}{
		{"init", []string{"init", "--unknown"}},
		{"serve", []string{"serve", "extra"}},
		{"service", []string{"service"}},
		{"doctor", []string{"doctor", "a", "b"}},
		{"config", []string{"config", "show", "extra"}},
		{"submit", []string{"submit"}},
		{"resubmit", []string{"resubmit"}},
		{"list", []string{"list", "extra"}},
		{"status", []string{"status", "one", "two"}},
		{"diff", []string{"diff"}},
		{"inbox", []string{"inbox", "extra"}},
		{"next", []string{"next", "extra"}},
		{"watch", []string{"watch"}},
		{"wait", []string{"wait"}},
		{"cancel", []string{"cancel"}},
		{"pause", []string{"pause", "extra"}},
		{"resume", []string{"resume", "extra"}},
		{"handle", []string{"handle"}},
		{"deliver", []string{"deliver", "t_0001", "--squash", "--merge"}},
		{"approvals", []string{"approvals", "show"}},
		{"approve", []string{"approve"}},
		{"reject", []string{"reject"}},
		{"request-changes", []string{"request-changes"}},
		{"recover", []string{"recover"}},
		{"usage", []string{"usage", "extra"}},
		{"team", []string{"team", "extra"}},
		{"triggers", []string{"triggers", "pause"}},
		{"report", []string{"report"}},
		{"storage", []string{"storage"}},
		{"mcp", []string{"mcp", "extra"}},
		{"agent", []string{"agent"}},
		{"help", []string{"help", "--agents"}},
		{"guide", []string{"guide", "extra"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := cli.Usage(tt.name)
			for _, help := range []string{"-h", "--help"} {
				stdout, stderr := cliSuccess(t, "--state-dir", dir, tt.name, help)
				if stdout != want+"\n" || stderr != "" {
					t.Errorf("%s %s: stdout = %q, stderr = %q, want usage %q", tt.name, help, stdout, stderr, want)
				}
			}
			requireCLIFailure(t, 2, want, append([]string{"--state-dir", dir}, tt.args...)...)
		})
	}
}

func TestCLIContractSmoke(t *testing.T) {
	d := startDaemonTest(t) // The fixture starts and gracefully stops "goworker serve".
	state := []string{"--state-dir", d.state}
	offline := []string{"--state-dir", filepath.Join(d.state, "absent")}

	generated := cliJSON[struct {
		Manifest  string   `json:"manifest"`
		Project   string   `json:"project"`
		Workflows []string `json:"workflows"`
	}](t, append(offline, "init", "--dir", d.repo)...)
	root, err := filepath.EvalSymlinks(d.repo)
	if err != nil {
		t.Fatal(err)
	}
	if generated.Manifest != filepath.Join(root, "goworker.yaml") || generated.Project == "" ||
		!slices.Equal(generated.Workflows, []string{"fix-issue", "write-tests", "review-only"}) {
		t.Fatalf("init output = %+v", generated)
	}
	requireCLIFailure(t, 2, "--force", append(offline, "init", "--dir", d.repo)...)
	stdout, stderr := cliProcess(t, 0, append(offline, "config", "validate", generated.Manifest)...)
	if stderr != "" || !decodeCLIJSON[map[string]bool](t, stdout)["valid"] {
		t.Fatalf("config validate: stdout = %q, stderr = %q", stdout, stderr)
	}

	manifestPath := filepath.Join(d.repo, "fixture.yaml")
	d.check = []string{"/bin/sh", "-c", "echo 'Smoke test passed.' > smoke-result.txt"}
	writeCLIFixture(t, manifestPath, d.manifest(t, "demo", "Implement the request."))
	revision := cliJSON[map[string]string](t, append(state, "config", "apply", manifestPath, "--expect", "current")...)["revision"]
	shown := cliJSON[struct {
		Revision string `json:"revision"`
		Config   struct {
			Projects map[string]struct {
				Root string `json:"root"`
			} `json:"projects"`
		} `json:"config"`
	}](t, append(state, "config", "show")...)
	if revision == "" || shown.Revision != revision || shown.Config.Projects["sandbox"].Root != d.repo {
		t.Fatalf("config apply revision = %q, config show = %+v", revision, shown)
	}
	requireCLIFailure(t, 4, "another configuration is published now: look at goworker config show", append(state, "config", "apply", manifestPath, "--expect", "none")...)

	for _, tt := range []struct {
		args   []string
		status string
	}{
		{append(state, "doctor"), "ok"},
		{append(state, "doctor", "--json"), "ok"},
		{append(offline, "doctor", manifestPath), "ok; checked as the doctor user; daemon access may differ"},
	} {
		stdout, _ := cliProcess(t, 0, tt.args...)
		rows := strings.Split(strings.TrimSpace(stdout), "\n")
		if len(rows) != 2 {
			t.Fatalf("doctor %q rows = %q, want profile and project", tt.args, stdout)
		}
		profile := decodeCLIJSON[map[string]string](t, rows[0])
		flags, hasFlags := profile["flags"]
		if profile["profile"] != "fake" || profile["adapter"] != "fake" || profile["version"] != "built-in" ||
			profile["access"] != "read_only" || profile["network"] != "false" || !hasFlags || flags != "" {
			t.Fatalf("doctor %q output = %v", tt.args, profile)
		}
		project := decodeCLIJSON[client.ProjectDoctor](t, rows[1])
		if project.Project != "sandbox" || project.Folder != d.repo || project.Status != tt.status || !project.OK {
			t.Fatalf("doctor %q project = %+v", tt.args, project)
		}
	}

	input := filepath.Join(d.repo, "request.json")
	writeCLIFixture(t, input, []byte(`{"issue":"Smoke test"}`))
	submit := slices.Concat(state, []string{"submit", "demo", "--project", "sandbox", "--input", input})
	task := cliJSON[client.Task](t, append(submit, "--key", "smoke")...)
	if task.ID == "" || task.Workflow != "demo" || task.Project != "sandbox" || task.Revision != revision ||
		decodeCLIJSON[map[string]string](t, string(task.Inputs))["issue"] != "Smoke test" {
		t.Fatalf("submit output = %+v", task)
	}
	t.Run("submit_stdin_retry", func(t *testing.T) {
		stdin, err := os.Open(input)
		if err != nil {
			t.Fatal(err)
		}
		defer stdin.Close()
		original := os.Stdin
		defer func() { os.Stdin = original }()
		os.Stdin = stdin
		retry := cliJSON[client.Task](t, append(state, "submit", "demo", "--project", "sandbox", "--input", "-", "--key", "smoke")...)
		if retry.ID != task.ID || !retry.Deduplicated {
			t.Fatalf("retry output = %+v, original ID = %s", retry, task.ID)
		}
	})
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	listed := cliJSON[client.TaskPage](t, append(state, "list")...).Tasks
	if len(listed) != 1 || listed[0].ID != task.ID || listed[0].Status != client.TaskAwaitingApproval {
		t.Fatalf("list output = %+v", listed)
	}

	approvals := cliJSON[client.ApprovalList](t, append(state, "approvals")...).Approvals
	if listed := cliJSON[client.ApprovalList](t, append(state, "approvals", "list")...).Approvals; !reflect.DeepEqual(listed, approvals) {
		t.Fatalf("approvals = %+v, approvals list = %+v", approvals, listed)
	}
	if len(approvals) != 1 || approvals[0].TaskID != task.ID || approvals[0].State != client.ApprovalPending ||
		approvals[0].ID == "" || approvals[0].Hash == "" {
		t.Fatalf("approvals list output = %+v", approvals)
	}
	approval := approvals[0]
	stdout, stderr = cliSuccess(t, append(state, "approvals", "show", approval.ID)...)
	detail := decodeCLIJSON[client.Approval](t, stdout)
	if detail.ID != approval.ID || detail.Hash != approval.Hash || detail.TaskID != task.ID ||
		detail.State != client.ApprovalPending || len(detail.Subject) == 0 {
		t.Fatalf("approvals show output = %+v", detail)
	}
	if byTask, _ := cliSuccess(t, append(state, "approvals", "show", task.ID)...); byTask != stdout {
		t.Fatalf("approvals show by task = %s, want %s", byTask, stdout)
	}
	requireCLIHints(t, stderr,
		"approve: goworker --state-dir "+cli.ShellQuote(d.state)+" approve "+approval.ID+" --hash "+approval.Hash,
		"reject:  goworker --state-dir "+cli.ShellQuote(d.state)+" reject "+approval.ID+" --reason \"...\"")
	unauthenticated, err := d.Post("http://daemon/approvals/"+approval.ID, "application/json",
		strings.NewReader(`{"decision":"approve","hash":"`+approval.Hash+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	refusal, _ := io.ReadAll(unauthenticated.Body)
	unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized || !strings.Contains(string(refusal), `"code":"OPERATOR_TOKEN_REQUIRED"`) {
		t.Fatalf("approval without operator token = %d %s", unauthenticated.StatusCode, refusal)
	}
	inboxOut, _ := cliSuccess(t, append(state, "next", "--json")...)
	if next := decodeCLIJSON[client.InboxItem](t, inboxOut); next.Kind != client.InboxApproval || next.TaskID != task.ID || next.ApprovalID != approval.ID || next.Hash != approval.Hash {
		t.Fatalf("next output = %s", inboxOut)
	}
	if !cliJSON[client.Acceptance](t, append(state, "approve", task.ID, "--hash", approval.Hash[:12])...).Accepted {
		t.Fatal("approve did not report acceptance")
	}

	stdout, stderr = cliSuccess(t, append(state, "watch", task.ID)...)
	requireCLIWatch(t, stdout, task.ID, client.TaskSucceeded)
	hubOut, _ := cliSuccess(t, append(state, "status")...)
	hubStatus := decodeCLIJSON[client.HubStatus](t, hubOut)
	if hubStatus.ActiveTasks == nil || len(hubStatus.ActiveTasks) != 0 || hubStatus.MaxSlots < 1 {
		t.Fatalf("hub status output = %s", hubOut)
	}
	statusOut, statusErr := cliSuccess(t, append(state, "status", task.ID)...)
	finished := decodeCLIJSON[client.Task](t, statusOut)
	if finished.ID != task.ID || finished.Status != client.TaskSucceeded || finished.Delivery == nil ||
		finished.Delivery.Branch != "goworker/"+task.ID || len(finished.Delivery.Commit) < 7 {
		t.Fatalf("status output = %+v", finished)
	}
	branch := "branch: " + finished.Delivery.Branch + " (commit " + finished.Delivery.Commit[:7] + ")"
	checkout := "checkout: git -C " + cli.ShellQuote(d.repo) + " switch " + finished.Delivery.Branch
	requireCLIHints(t, stderr, branch, checkout)
	requireCLIHints(t, statusErr, branch, checkout)
	data, err := exec.Command("git", "-C", d.repo, "show", finished.Delivery.Branch+":smoke-result.txt").CombinedOutput()
	if err != nil || string(data) != "Smoke test passed.\n" {
		t.Fatalf("delivered result = %q, %v", data, err)
	}
}

// TestGeneratedManifestReachesApproval runs the workflows that goworker init
// writes, unchanged except for the check command, up to their approvals.
func TestGeneratedManifestReachesApproval(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	generated := cliJSON[struct {
		Manifest string `json:"manifest"`
		Project  string `json:"project"`
	}](t, append([]string{"--state-dir", filepath.Join(d.state, "absent")}, "init", "--dir", d.repo)...)
	data, err := os.ReadFile(generated.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	checkLine := regexp.MustCompile(`(?m)^ {4}check: .*$`)
	if !checkLine.Match(data) {
		t.Fatalf("generated manifest has no check line:\n%s", data)
	}
	data = checkLine.ReplaceAll(data, []byte(`    check: {argv: ["/bin/sh", "-c", "echo ok > smoke-result.txt"], timeout: 1m}`))
	writeCLIFixture(t, generated.Manifest, data)
	cliJSON[map[string]string](t, append(state, "config", "apply", generated.Manifest, "--expect", "none")...)
	for workflow, input := range map[string]string{
		"fix-issue":   `{"issue":"Smoke test"}`,
		"write-tests": `{"target":"pkg"}`,
		"review-only": `{"focus":"pkg"}`,
	} {
		request := filepath.Join(d.repo, workflow+".json")
		writeCLIFixture(t, request, []byte(input))
		task := cliJSON[client.Task](t, append(state, "submit", workflow, "--project", generated.Project, "--input", request)...)
		d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
		// A project holds one unfinished task, so settle this one before the next.
		approval := d.pendingApproval(t, task.ID)
		d.call(t, http.MethodPost, "/approvals/"+approval.ID,
			client.DecisionRequest{Decision: client.DecisionReject, Hash: approval.Hash, Reason: "starter smoke"}, http.StatusOK, nil)
		d.awaitTask(t, task.ID, client.TaskRejected)
	}
}

func requireCLIHints(t *testing.T, stderr string, hints ...string) {
	t.Helper()
	lines := strings.Split(stderr, "\n")
	for _, hint := range hints {
		if !slices.Contains(lines, hint) {
			t.Errorf("stderr = %q; missing line %q", stderr, hint)
		}
	}
}

func requireCLIWatch(t *testing.T, stdout, task string, want client.TaskStatus) {
	t.Helper()
	lines := bufio.NewScanner(strings.NewReader(stdout))
	var seq int64
	var kind string
	var message, usage bool
	for lines.Scan() {
		event := decodeCLIJSON[client.Event](t, lines.Text())
		if event.TaskID == nil || *event.TaskID != task || event.Seq <= seq {
			t.Fatalf("unexpected event following sequence %d: %+v", seq, event)
		}
		seq, kind = event.Seq, event.Kind
		message = message || kind == "agent_message" && bytes.Contains(event.Data, []byte("fake: ok"))
		usage = usage || kind == "agent_usage"
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if kind != string(want) || (want == client.TaskSucceeded && (!message || !usage)) {
		t.Fatalf("watch did not report %s with the expected events:\n%s", want, stdout)
	}
}

func TestCLIErrorExitCodes(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	t.Run("internal", func(t *testing.T) {
		requireCLIFailure(t, 1, "a daemon already runs for the state directory "+d.state+": goworker status shows it and goworker stop ends it", append(state, "serve")...)
	})
	t.Run("missing", func(t *testing.T) {
		requireCLIFailure(t, 3, "task t_9999 does not exist: run goworker list", append(state, "status", "t_9999")...)
		requireCLIFailure(t, 3, "task t_9999 does not exist: run goworker list", append(state, "wait", "t_9999")...)
		requireCLIFailure(t, 3, "approval ap_9999 does not exist: run goworker approvals list", append(state, "approvals", "show", "ap_9999")...)
	})
	t.Run("unavailable", func(t *testing.T) {
		d.stop()
		requireCLIFailure(t, 5, "the daemon is not running for the state directory "+d.state+"; start it with: goworker --state-dir "+cli.ShellQuote(d.state)+" serve", append(state, "submit", "demo", "--project", "sandbox")...)
	})
}

func TestCLIReservedPolicyExitCode(t *testing.T) {
	// The daemon does not currently send HTTP 403.
	if got := cli.ExitStatus(&client.APIError{StatusCode: http.StatusForbidden}); got != 6 {
		t.Fatalf("exit status for HTTP 403 = %d, want 6", got)
	}
}

func TestCLIWatchErrorExits(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")

	rejected := d.submit(t, "reject", "Review this request")
	d.awaitTask(t, rejected.ID, client.TaskAwaitingApproval)
	approval := d.pendingApproval(t, rejected.ID)
	cancelled := d.submit(t, "cancel", "Keep this queued until cancelled")
	if !cliJSON[client.Acceptance](t, append(state, "cancel", cancelled.ID)...).Accepted {
		t.Fatal("cancel did not report acceptance")
	}
	if !cliJSON[client.Acceptance](t, append(state, "reject", approval.ID, "--reason", "Needs changes")...).Accepted {
		t.Fatal("reject did not report acceptance")
	}

	for _, tt := range []struct {
		status client.TaskStatus
		id     string
		code   int
		hint   string
	}{
		{client.TaskRejected, rejected.ID, 13, "Needs changes"},
		{client.TaskCancelled, cancelled.ID, 11, ""},
	} {
		t.Run(string(tt.status), func(t *testing.T) {
			task := d.awaitTask(t, tt.id, tt.status)
			stdout, stderr := cliProcess(t, tt.code, append(state, "watch", task.ID)...)
			requireCLIWatch(t, stdout, task.ID, tt.status)
			if (tt.hint != "" && !strings.Contains(stderr, tt.hint)) || stderr != task.Reason+"\n" {
				t.Fatalf("watch stderr = %q, reason = %q, hint = %q", stderr, task.Reason, tt.hint)
			}
		})
	}

	t.Run("interrupted", func(t *testing.T) {
		task := d.submit(t, "interrupt", "Try to deliver while the branch is locked")
		d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
		approval := d.pendingApproval(t, task.ID)
		lock := filepath.Join(d.repo, ".git", "refs", "heads", "goworker", task.ID+".lock")
		if err := errors.Join(os.MkdirAll(filepath.Dir(lock), 0o700), os.WriteFile(lock, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		d.call(t, http.MethodPost, "/approvals/"+approval.ID, client.DecisionRequest{
			Decision: client.DecisionApprove, Hash: approval.Hash,
		}, http.StatusOK, nil)
		task = d.awaitTask(t, task.ID, client.TaskInterrupted)
		stdout, stderr := cliProcess(t, 12, append(state, "watch", task.ID)...)
		requireCLIWatch(t, stdout, task.ID, client.TaskInterrupted)
		if !strings.Contains(stderr, strings.TrimSpace(task.Reason)) || !strings.Contains(stderr, "deliver: git update-ref") {
			t.Fatalf("watch did not explain interruption: %q", stderr)
		}

		// Resuming releases no held project; recovering the task does.
		resumed := cliJSON[client.ResumeResult](t, append(state, "resume")...)
		if !resumed.Resumed || len(resumed.Held) != 1 || resumed.Held[0].Project != task.Project {
			t.Fatalf("resume = %+v, want the project still held", resumed)
		}
		if !cliJSON[client.RecoveryResult](t, append(state, "recover", "discard", task.ID)...).Accepted {
			t.Fatal("recover discard did not report acceptance")
		}
		next := d.submit(t, "after-recover", "Show that the project is released")
		d.awaitTask(t, next.ID, client.TaskAwaitingApproval)
	})
}

func TestDoctorResolvesCodexExecutable(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "codex")
	scriptBody := "[ \"$#\" -eq 1 ] && [ \"$1\" = --version ] || exit 1\nprintf '%s\\n' 'codex-cli 9.9.9'\n"
	clitest.Write(t, executable, scriptBody)

	for _, tt := range []struct {
		name    string
		path    string
		binding map[string]string
	}{
		{name: "PATH", path: filepath.Dir(executable)},
		{name: "absolute path", path: t.TempDir(), binding: map[string]string{agents.Codex: executable}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PATH", tt.path)
			root := t.TempDir()
			path := writeDoctorManifest(t, root, agents.Codex, tt.binding)
			if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Doctor asks only the entry that has a Version. A fake profile must pass
// with no codex anywhere on PATH.
func TestDoctorSkipsAdaptersWithoutVersion(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	path := writeDoctorManifest(t, root, agents.Fake, nil)
	if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
		t.Fatal(err)
	}
}

func writeDoctorManifest(t *testing.T, root, adapter string, binding map[string]string) string {
	t.Helper()
	return writeDoctorPolicyManifest(t, root, adapter, binding, "", false)
}

func writeDoctorPolicyManifest(t *testing.T, root, adapter string, binding map[string]string, access string, network bool) string {
	t.Helper()
	executables := ""
	if binding != nil {
		data, err := json.Marshal(binding)
		if err != nil {
			t.Fatal(err)
		}
		executables = fmt.Sprintf(`"executables":%s,`, data)
	}
	data := fmt.Appendf(nil, `{
		"apiVersion":"goworker/v1",
		%s
		"projects":{"repo":{"root":%q}},
		"profiles":{"agent":{"adapter":%q,"access":%q,"network":%t}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"agent","type":"agent","profile":"agent"}]}}
	}`, executables, root, adapter, access, network)
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDoctorReportsCodexAuth(t *testing.T) {
	for _, tt := range []struct {
		name, login, want string
	}{
		{"authenticated", "exit 0", `"auth":"authenticated"`},
		{"not authenticated", "exit 1", `"auth":"not authenticated"`},
		{"unknown", "exit 2", `"auth":"unknown (`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "codex")
			scriptBody := "[ \"$1\" = --version ] && { echo 'codex-cli 9.9.9'; exit 0; }\n" +
				"[ \"$1 $2\" = \"login status\" ] || exit 9\n" + tt.login + "\n"
			clitest.Write(t, executable, scriptBody)
			if got := codexAuth(context.Background(), executable); !strings.HasPrefix(`"auth":"`+got+`"`, tt.want) {
				t.Fatalf("auth = %q, want %s", got, tt.want)
			}
		})
	}
	if got := codexAuth(context.Background(), filepath.Join(t.TempDir(), "nope")); !strings.HasPrefix(got, "unknown (") {
		t.Fatalf("missing executable: %q", got)
	}
}

func TestClaudeAuthRow(t *testing.T) {
	write := func(body string) string {
		path := filepath.Join(t.TempDir(), "claude")
		clitest.Write(t, path, body)
		return path
	}
	tests := []struct{ name, exe, auth string }{
		{"logged in", write(`echo '{"loggedIn":true,"authMethod":"claude.ai","email":"x@y.z"}'`), "logged in (claude.ai)"},
		{"logged out", write(`echo '{"loggedIn":false}'; exit 1`), "not logged in"},
		{"unreadable", write(`echo nope`), "unknown"},
		{"missing", "/nonexistent/claude", "unknown ("},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := claudeAuth(context.Background(), tt.exe)
			if !strings.HasPrefix(got, tt.auth) {
				t.Fatalf("auth = %q, want %q", got, tt.auth)
			}
			if strings.Contains(got, "x@y.z") {
				t.Fatal("auth leaks the account")
			}
		})
	}
}

// Doctor with a claude profile prints the version and auth rows without
// failing on a logged-out CLI.
func TestDoctorClaudeProfile(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "claude")
	body := "if [ \"$1\" = --version ]; then echo '2.1.0 (Claude Code)'; else echo '{\"loggedIn\":false}'; exit 1; fi\n"
	clitest.Write(t, exe, body)
	root := t.TempDir()
	path := writeDoctorManifest(t, root, claude.Name, map[string]string{claude.Name: exe})
	out := captureStdout(t, func() {
		if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{`"version":"2.1.0 (Claude Code)"`, `"auth":"not logged in"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %s:\n%s", want, out)
		}
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	return captureCLIStream(t, &os.Stdout, fn)
}

func captureCLIStream(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := *stream
	*stream = w
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() { b, err := io.ReadAll(r); done <- result{b, err} }()
	func() {
		defer func() { *stream = old; w.Close() }()
		fn()
	}()
	output := <-done
	if output.err != nil {
		t.Fatal(output.err)
	}
	return string(output.data)
}

// Doctor prints the effective policy and the flags that enforce it.
func TestDoctorPrintsPolicyAndFlags(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "tool")
	body := "if [ \"$1\" = --version ]; then echo '1.0.0'; else exit 1; fi\n"
	clitest.Write(t, exe, body)
	for _, tt := range []struct {
		adapter, access string
		network         bool
		want            []string
	}{
		{agents.Codex, "edit_and_run", false, []string{`"access":"edit_and_run"`, `"network":"false"`, `"flags":"--sandbox workspace-write"`}},
		{agents.Codex, "edit_and_run", true, []string{`"network":"true"`, `"flags":"--sandbox workspace-write -c sandbox_workspace_write.network_access=true"`}},
		{claude.Name, "edit", false, []string{`"access":"edit"`, `--tools Read,Grep,Glob,Edit,Write`, `--disallowedTools Bash,NotebookEdit,WebFetch,WebSearch`}},
		{agents.Fake, "edit", true, []string{`"access":"edit"`, `"network":"true"`, `"flags":""`}},
	} {
		t.Run(tt.adapter+"/"+tt.access, func(t *testing.T) {
			root := t.TempDir()
			path := writeDoctorPolicyManifest(t, root, tt.adapter, map[string]string{tt.adapter: exe}, tt.access, tt.network)
			if tt.adapter == agents.Fake {
				path = writeDoctorPolicyManifest(t, root, tt.adapter, nil, tt.access, tt.network)
			}
			out := captureStdout(t, func() {
				if err := run(context.Background(), []string{"--state-dir", root, "doctor", path}); err != nil {
					t.Fatal(err)
				}
			})
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("doctor output missing %s:\n%s", want, out)
				}
			}
		})
	}
}

func TestDoctorProbesSharedAdapterOnce(t *testing.T) {
	root := t.TempDir()
	counter := filepath.Join(root, "invocations")
	exe := filepath.Join(root, "claude")
	scriptBody := fmt.Sprintf("echo x >> %q\nif [ \"$1\" = --version ]; then echo '2.1.0'; else echo '{\"loggedIn\":true,\"authMethod\":\"claude.ai\"}'; fi\n", counter)
	clitest.Write(t, exe, scriptBody)
	manifestData := fmt.Appendf(nil, `{
		"apiVersion":"goworker/v1",
		"executables":{"claude":%q},
		"projects":{"repo":{"root":%q}},
		"profiles":{
			"implementer":{"adapter":"claude","access":"edit"},
			"reviewer":{"adapter":"claude","access":"read_only"},
			"tester":{"adapter":"claude","access":"edit_and_run"}
		},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"s","type":"agent","profile":"reviewer"}]}}
	}`, exe, root)
	manifestPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := run(context.Background(), []string{"--state-dir", root, "doctor", manifestPath}); err != nil {
			t.Fatal(err)
		}
	})
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if len(rows) != 4 {
		t.Fatalf("doctor rows = %d, want 4:\n%s", len(rows), out)
	}
	if project := decodeCLIJSON[client.ProjectDoctor](t, rows[3]); project.Project != "repo" || project.Folder != root {
		t.Fatalf("doctor project = %+v", project)
	}
	calls, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}

	// One --version probe + one auth status probe across all 3 claude profiles.
	if got := strings.Count(string(calls), "x"); got != 2 {
		t.Fatalf("claude subprocess invocations = %d, want 2", got)
	}
}

func TestServeExtraArgsAndOfflineCommandsWithoutStateDir(t *testing.T) {
	if err := run(context.Background(), []string{"serve", "unexpected"}); cli.ExitStatus(err) != 2 || strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("serve extra args = %v (exit %d)", err, cli.ExitStatus(err))
	}

	t.Setenv("GOWORKER_STATE_DIR", "")
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	root := t.TempDir()
	path := writeDoctorManifest(t, root, agents.Fake, nil)
	_ = captureStdout(t, func() {
		if err := run(context.Background(), []string{"config", "validate", path}); err != nil {
			t.Fatalf("offline config validate without state dir failed: %v", err)
		}
		if err := run(context.Background(), []string{"doctor", path}); err != nil {
			t.Fatalf("offline doctor without state dir failed: %v", err)
		}
	})
}

func TestApplyExpectCurrent(t *testing.T) {
	repo := gitRepo(t, "go.mod")
	if err := cli.InitCommand(context.Background(), []string{"--dir", repo}); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(repo, cli.DefaultManifestName)
	ctx, c := startDaemon(t)

	if id, err := cli.CurrentRevision(ctx, c); err != nil || id != "none" {
		t.Fatalf("CurrentRevision with no config = %q, %v", id, err)
	}
	if err := cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifestPath, "--expect", "current"}); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	first, err := c.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := cli.CurrentRevision(ctx, c); err != nil || id != first.ID {
		t.Fatalf("CurrentRevision = %q, %v; want %q", id, err, first.ID)
	}

	// A stale explicit revision still conflicts: compare-and-set is unchanged.
	err = cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifestPath, "--expect", "rev_stale"})
	var apiError *client.APIError
	if !errors.As(err, &apiError) || apiError.Code != "REVISION_CONFLICT" {
		t.Fatalf("stale expect err = %v, want REVISION_CONFLICT", err)
	}
}

func TestApplyWithoutExpectDefaultsToCurrent(t *testing.T) {
	repo := gitRepo(t, "go.mod")
	if err := cli.InitCommand(context.Background(), []string{"--dir", repo}); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(repo, cli.DefaultManifestName)
	ctx, c := startDaemon(t)
	apply := func(args ...string) error {
		return cli.ConfigCommand(ctx, manifestAdapters(), c, append([]string{"apply", manifestPath}, args...))
	}

	// Nothing is published yet: no flag is needed.
	if err := apply(); err != nil {
		t.Fatalf("first apply without --expect: %v", err)
	}
	first, err := c.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// An empty value given on purpose is still a usage error.
	var exit cli.ExitError
	if err := apply("--expect", ""); !errors.As(err, &exit) || exit.Code != 2 {
		t.Fatalf("empty --expect err = %v, want usage error", err)
	}

	// A published configuration is replaced against its current revision.
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	writeCLIFixture(t, manifestPath, bytes.Replace(data, []byte("timeout: 10m"), []byte("timeout: 11m"), 1))
	if err := apply("--yes"); err != nil {
		t.Fatalf("second apply without --expect: %v", err)
	}
	second, err := c.GetConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID {
		t.Fatalf("revision stayed %s after the second apply", first.ID)
	}
}

func TestCurrentRevisionOnlyTreatsNotFoundAsNone(t *testing.T) {
	ctx, c := startDaemon(t)

	// A transport failure is not "no active revision".
	broken := client.New(filepath.Join(t.TempDir(), "missing.sock"))
	if id, err := cli.CurrentRevision(ctx, broken); err == nil {
		t.Fatalf("CurrentRevision on a dead socket = %q, nil; want an error", id)
	}
	if id, err := cli.CurrentRevision(ctx, c); err != nil || id != "none" {
		t.Fatalf("CurrentRevision = %q, %v; want none", id, err)
	}
}

func TestApplyExpectCurrentKeepsCompareAndSet(t *testing.T) {
	repo := gitRepo(t, "go.mod")
	if err := cli.InitCommand(context.Background(), []string{"--dir", repo}); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(repo, cli.DefaultManifestName)
	ctx, c := startDaemon(t)
	if err := cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifestPath, "--expect", "none"}); err != nil {
		t.Fatal(err)
	}

	// Another operator publishes a different revision after the CLI read the
	// current one and before it writes.
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(repo, "other.yaml")
	changed := strings.Replace(string(data), "timeout: 24h", "timeout: 12h", 1)
	if changed == string(data) {
		t.Fatal("test manifest edit did not apply")
	}
	if err := os.WriteFile(other, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.AfterCurrentRevision = func() {} })
	cli.AfterCurrentRevision = func() {
		cli.AfterCurrentRevision = func() {}
		if err := cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", other, "--expect", "current", "--yes"}); err != nil {
			t.Errorf("concurrent publish: %v", err)
		}
	}

	err = cli.ConfigCommand(ctx, manifestAdapters(), c, []string{"apply", manifestPath, "--expect", "current"})
	var apiError *client.APIError
	if !errors.As(err, &apiError) || apiError.Code != "REVISION_CONFLICT" {
		t.Fatalf("err = %v, want REVISION_CONFLICT", err)
	}
	if got := cli.ExitStatus(err); got != 4 {
		t.Fatalf("exit status = %d, want 4", got)
	}
}

func TestConfigDirectMCPWarnings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	data := `{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake","tools":["docs.read"]}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}},"tools":[{"name":"docs","kind":"mcp","command":"/bin/docs","protocol_version":"v1","mode":"direct","expose":["read"],"effect":false}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	warning := "direct MCP server docs bypasses the broker: calls are not checked or audited by GoWorkerAI"
	ctx, c := startDaemon(t)
	for _, args := range [][]string{{"validate", path}, {"apply", path, "--expect", "none"}} {
		var stdout, stderr string
		stderr = captureCLIStream(t, &os.Stderr, func() {
			stdout = captureStdout(t, func() {
				if err := cli.ConfigCommand(ctx, manifestAdapters(), c, args); err != nil {
					t.Fatal(err)
				}
			})
		})
		var result map[string]any
		if err := json.Unmarshal([]byte(stdout), &result); err != nil {
			t.Fatal(err)
		}
		warnings, ok := result["warnings"].([]any)
		if !ok || len(warnings) != 1 || warnings[0] != warning || stderr != "warning: "+warning+"\n" {
			t.Fatalf("%s: stdout %q stderr %q", args[0], stdout, stderr)
		}
		if args[0] == "validate" && result["valid"] != true {
			t.Fatalf("result: %v", result)
		}
		if args[0] == "apply" && result["revision"] == "" {
			t.Fatalf("result: %v", result)
		}
	}
}

// evalCases writes two throwaway cases. The cases in evals/cases are nested
// modules, which cannot be embedded, so archtest covers them.
func evalCases(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"first", "second"} {
		repo := filepath.Join(dir, name, "repo")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		for path, content := range map[string]string{
			filepath.Join(dir, name, "case.yaml"): "name: " + name + "\ninput: issue\ncheck: go test ./...\ntimeout: 2m\n",
			filepath.Join(dir, name, "task.md"):   "Fix it",
			filepath.Join(repo, "go.mod"):         "module example.com/eval\n\ngo 1.27.0\n",
		} {
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func TestEvalRejectsApproval(t *testing.T) {
	d := startDaemonTest(t)
	d.publish(t, "none", "demo", "Fix it")
	c := client.New(client.SocketPath(d.state))
	defer c.CloseIdleConnections()
	err := eval.Run(t.Context(), evalDeps(c, d.state), []string{"run", "demo", "--profile", "fake", "--cases", evalCases(t)}, &bytes.Buffer{})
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
	err := eval.Run(t.Context(), evalDeps(c, d.state), []string{"run", "demo", "--profile", "fake", "--cases", evalCases(t)}, &bytes.Buffer{})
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
	err := eval.Run(t.Context(), evalDeps(c, d.state), []string{"run", "demo", "--profile", "fake", "--cases", evalCases(t), "--out", report}, &out)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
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

// initAndLoad runs init in root and loads the manifest it wrote.
func initAndLoad(t *testing.T, root string) workflows.Catalog {
	t.Helper()
	if err := cli.InitCommand(context.Background(), []string{"--dir", root}); err != nil {
		t.Fatalf("init: %v", err)
	}
	cfg, err := manifest.Load(filepath.Join(root, cli.DefaultManifestName), manifestAdapters())
	if err != nil {
		t.Fatalf("generated manifest does not validate: %v", err)
	}
	return cfg
}

func TestInitDetectsEcosystems(t *testing.T) {
	for _, tt := range []struct {
		name  string
		files []string
		want  []string
	}{
		{"node", []string{"package.json"}, []string{"npm", "test"}},
		{"python pyproject", []string{"pyproject.toml"}, []string{"pytest"}},
		{"python pytest.ini", []string{"pytest.ini"}, []string{"pytest"}},
		{"rust", []string{"Cargo.toml"}, []string{"cargo", "test"}},
		{"go", []string{"go.mod"}, []string{"go", "test", "./..."}},
		{"placeholder", nil, cli.CheckPlaceholder},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := gitRepo(t, tt.files...)
			cfg := initAndLoad(t, root)
			got := cfg.Projects[repository.ProjectID(root)].Check.Argv
			if strings.Join(got, "\x00") != strings.Join(tt.want, "\x00") {
				t.Fatalf("check argv = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInitHostileDirectoryNames(t *testing.T) {
	for _, name := range []string{
		"my project", `it's "quoted"`, "a:b", "naïve-プロジェクト", "yes", "No", "null", "123", "~", "true", "#x", "- a", "{a}", "key: value",
	} {
		t.Run(name, func(t *testing.T) {
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(parent, name)
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Skipf("filesystem rejects %q: %v", name, err)
			}
			if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			cfg := initAndLoad(t, root)
			id := repository.ProjectID(root)
			project, ok := cfg.Projects[id]
			if !ok || len(cfg.Projects) != 1 {
				t.Fatalf("projects = %v, want only %q", cfg.Projects, id)
			}
			if project.Root != root {
				t.Fatalf("root = %q, want %q", project.Root, root)
			}
			for wf, w := range cfg.Workflows {
				if len(w.Projects) != 1 || w.Projects[0] != id {
					t.Errorf("workflow %s projects = %v, want [%s]", wf, w.Projects, id)
				}
			}
		})
	}
}

func TestInitManifestMode(t *testing.T) {
	root := gitRepo(t)
	initAndLoad(t, root)
	info, err := os.Stat(filepath.Join(root, cli.DefaultManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o644&^currentUmask(t) {
		t.Fatalf("mode = %v, want 0644 under the process umask", got)
	}
}

// currentUmask reads the process umask without leaving it changed.
func currentUmask(t *testing.T) os.FileMode {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY, 0o777)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	info, err := os.Stat(probe)
	if err != nil {
		t.Fatal(err)
	}
	return 0o777 &^ info.Mode().Perm()
}

func TestInitForceReplacesAtomically(t *testing.T) {
	root := gitRepo(t)
	path := filepath.Join(root, cli.DefaultManifestName)
	if err := os.WriteFile(path, []byte("mine"), 0o640); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	if err := cli.InitCommand(context.Background(), []string{"--dir", root, "--force"}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("--force rewrote the file in place; want a rename of a new file")
	}
	if after.Mode().Perm() != before.Mode().Perm() {
		t.Errorf("mode = %v, want preserved %v", after.Mode().Perm(), before.Mode().Perm())
	}
	if _, err := manifest.Load(path, manifestAdapters()); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "."+cli.DefaultManifestName) {
			t.Errorf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestInitForceRefusesSymlinkAndNonRegular(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, path string) (guard string)
	}{
		{"symlink to file", func(t *testing.T, path string) string {
			target := filepath.Join(t.TempDir(), "elsewhere.yaml")
			if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return target
		}},
		{"dangling symlink", func(t *testing.T, path string) string {
			target := filepath.Join(t.TempDir(), "missing.yaml")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return target
		}},
		{"directory", func(t *testing.T, path string) string {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			return ""
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := gitRepo(t)
			path := filepath.Join(root, cli.DefaultManifestName)
			guard := tt.setup(t, path)
			err := cli.InitCommand(context.Background(), []string{"--dir", root, "--force"})
			var ee cli.ExitError
			if !errors.As(err, &ee) || ee.Code != 2 {
				t.Fatalf("err = %v, want usage error", err)
			}
			if got, err := os.ReadFile(guard); guard != "" && err == nil && strings.Contains(string(got), "apiVersion") {
				t.Fatalf("symlink target was written: %q", got)
			}
			if info, err := os.Lstat(path); err != nil || info.Mode().IsRegular() {
				t.Fatalf("path was replaced: %v, %v", info, err)
			}
		})
	}
}

func TestInitWithoutForceKeepsExclusiveCreate(t *testing.T) {
	root := gitRepo(t)
	target := filepath.Join(t.TempDir(), "elsewhere.yaml")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, cli.DefaultManifestName)); err != nil {
		t.Fatal(err)
	}
	err := cli.InitCommand(context.Background(), []string{"--dir", root})
	var ee cli.ExitError
	if !errors.As(err, &ee) || ee.Code != 2 || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want already exists", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "keep" {
		t.Fatalf("target changed: %q", got)
	}
}

func TestInitGitDetectionErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	notRepo := t.TempDir()
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		dir  string
		want string
		deny string
	}{
		{"missing directory", missing, "directory " + missing, "not inside a Git repository"},
		{"not a directory", file, "is not a directory", "not inside a Git repository"},
		{"not a repository", notRepo, "not inside a Git repository", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(tt.dir))
			err := cli.InitCommand(context.Background(), []string{"--dir", tt.dir})
			var ee cli.ExitError
			if !errors.As(err, &ee) || ee.Code != 2 {
				t.Fatalf("err = %v, want exit 2", err)
			}
			if !strings.Contains(err.Error(), tt.want) || (tt.deny != "" && strings.Contains(err.Error(), tt.deny)) {
				t.Fatalf("err = %q, want %q without %q", err, tt.want, tt.deny)
			}
		})
	}
}

func gitRepo(t *testing.T, files ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestInitWritesValidManifest(t *testing.T) {
	for _, tt := range []struct {
		name  string
		files []string
	}{{"go", []string{"go.mod"}}, {"placeholder", nil}} {
		t.Run(tt.name, func(t *testing.T) {
			root := gitRepo(t, tt.files...)
			sub := filepath.Join(root, "pkg")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := cli.InitCommand(context.Background(), []string{"--dir", sub}); err != nil {
				t.Fatal(err)
			}
			cfg, err := manifest.Load(filepath.Join(root, cli.DefaultManifestName), manifestAdapters())
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Workflows) != 3 || cfg.Projects[repository.ProjectID(root)].Root != root {
				t.Fatalf("unexpected config: %+v", cfg)
			}
			for _, name := range []string{"fix-issue", "write-tests", "review-only"} {
				if _, ok := cfg.Workflows[name]; !ok {
					t.Errorf("missing workflow %s", name)
				}
			}
		})
	}
}

func TestInitDoesNotOverwriteWithoutForce(t *testing.T) {
	root := gitRepo(t)
	path := filepath.Join(root, cli.DefaultManifestName)
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := cli.InitCommand(context.Background(), []string{"--dir", root})
	var ee cli.ExitError
	if !errors.As(err, &ee) || ee.Code != 2 {
		t.Fatalf("err = %v, want usage error", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "mine" {
		t.Fatalf("manifest was overwritten: %q", got)
	}
	if err := cli.InitCommand(context.Background(), []string{"--dir", root, "--force"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Contains(got, []byte("apiVersion")) {
		t.Fatalf("--force did not rewrite: %q", got)
	}
}

func TestInitRejectsNonRepoAndExtraArgs(t *testing.T) {
	for _, args := range [][]string{{"--dir", t.TempDir()}, {"extra"}, {"--bogus"}} {
		var ee cli.ExitError
		if err := cli.InitCommand(context.Background(), args); !errors.As(err, &ee) || ee.Code != 2 {
			t.Errorf("args %v: err = %v, want exit 2", args, err)
		}
	}
}

func TestExamplesValidate(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, examples.Manifests); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil || len(files) != 9 {
		t.Fatalf("examples = %v, %v", files, err)
	}
	for _, f := range files {
		if _, err := manifest.Load(f, manifestAdapters()); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestPrintDecisionHints(t *testing.T) {
	for _, tt := range []struct {
		name    string
		globals string
		want    []string
	}{
		{"default daemon", "", []string{"goworker approve a_1 --hash abc123", `goworker reject a_1 --reason "..."`}},
		{"explicit state dir", "--state-dir /s/dir ", []string{
			"goworker --state-dir /s/dir approve a_1 --hash abc123",
			`goworker --state-dir /s/dir reject a_1 --reason "..."`,
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			cli.PrintDecisionHints(&buf, client.Approval{ID: "a_1", Hash: "abc123"}, tt.globals)
			for _, want := range tt.want {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("hints missing %q: %s", want, buf.String())
				}
			}
		})
	}
}

func TestGlobalArgs(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"not passed", nil, ""},
		{"plain", []string{"--state-dir", "/var/gw"}, "--state-dir /var/gw "},
		{"spaces and quote", []string{"--state-dir", "/a b/it's"}, `--state-dir '/a b/it'\''s' `},
	} {
		t.Run(tt.name, func(t *testing.T) {
			flags := flag.NewFlagSet("goworker", flag.ContinueOnError)
			flags.String("state-dir", "", "")
			if err := flags.Parse(tt.args); err != nil {
				t.Fatal(err)
			}
			state := "/default"
			if len(tt.args) == 2 {
				state = tt.args[1]
			}
			if got := globalArgs(flags, state); got != tt.want {
				t.Fatalf("globalArgs = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRecoveryCLI(t *testing.T) {
	state, err := os.MkdirTemp("", "gwr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	listener, err := net.Listen("unix", filepath.Join(state, "hub.sock"))
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 10)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(client.Recovery{ProcessGroup: "unknown"})
		case r.URL.Path == "/resume":
			_ = json.NewEncoder(w).Encode(client.ResumeResult{Resumed: true})
		default:
			_ = json.NewEncoder(w).Encode(client.RecoveryResult{Accepted: true, TaskID: "t_0002"})
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	for _, action := range []string{"show", "discard", "keep", "retry"} {
		t.Run(action, func(t *testing.T) {
			stdout, _ := cliProcess(t, 0, "--state-dir", state, "recover", action, "t_0001")
			if !json.Valid([]byte(stdout)) {
				t.Fatalf("invalid JSON: %q", stdout)
			}
			method, suffix := "POST", "/"+action
			if action == "show" {
				method, suffix = "GET", ""
			}
			if got := <-seen; got != method+" /tasks/t_0001/recovery"+suffix {
				t.Fatalf("request = %q", got)
			}
		})
	}
	_, _ = cliProcess(t, 0, "--state-dir", state, "resume", "--force")
	if got := <-seen; got != "POST /resume?force=true" {
		t.Fatalf("force request = %q", got)
	}
	for _, args := range [][]string{{"recover"}, {"recover", "show"}, {"recover", "other", "t_1"}, {"recover", "keep", "t_1", "extra"}, {"resume", "--force", "extra"}} {
		_, stderr := cliProcess(t, 2, append([]string{"--state-dir", state}, args...)...)
		if !strings.Contains(stderr, "usage") && !strings.Contains(stderr, "invalid arguments") {
			t.Fatalf("stderr = %q", stderr)
		}
	}
}

func TestPauseAndTreeCancelCLI(t *testing.T) {
	state, err := os.MkdirTemp("", "gwp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	listener, err := net.Listen("unix", filepath.Join(state, "hub.sock"))
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 10)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/pause" {
			_ = json.NewEncoder(w).Encode(client.PauseResult{Paused: true})
			return
		}
		_ = json.NewEncoder(w).Encode(client.Acceptance{Accepted: true, Cancelled: []string{"t_0001", "t_0002"}})
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"pause", []string{"pause"}, "POST /pause"},
		{"pause with reason", []string{"pause", "--reason", "lunch & more"}, "POST /pause?reason=lunch+%26+more"},
		{"cancel", []string{"cancel", "t_0001"}, "POST /tasks/t_0001/cancel"},
		{"cancel tree", []string{"cancel", "t_0001", "--tree"}, "POST /tasks/t_0001/cancel?tree=true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _ := cliProcess(t, 0, append([]string{"--state-dir", state}, tt.args...)...)
			if !json.Valid([]byte(stdout)) {
				t.Fatalf("invalid JSON: %q", stdout)
			}
			if got := <-seen; got != tt.want {
				t.Fatalf("request = %q, want %q", got, tt.want)
			}
		})
	}
	stdout, _ := cliProcess(t, 0, "--state-dir", state, "cancel", "t_0001", "--tree")
	<-seen
	var result client.Acceptance
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || !slices.Equal(result.Cancelled, []string{"t_0001", "t_0002"}) {
		t.Fatalf("tree cancel output = %q, %v", stdout, err)
	}
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"pause missing reason", []string{"pause", "--reason"}, "usage: goworker pause"},
		{"pause positional", []string{"pause", "now"}, "usage: goworker pause"},
		{"cancel unknown flag", []string{"cancel", "t_0001", "--all"}, "usage: goworker cancel"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, stderr := cliProcess(t, 2, append([]string{"--state-dir", state}, tt.args...)...)
			if !strings.Contains(stderr, tt.want) {
				t.Fatalf("stderr = %q, want %q", stderr, tt.want)
			}
		})
	}
}

func TestRequestChangesUsageErrors(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.txt")
	large := filepath.Join(dir, "large.txt")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, []byte(strings.Repeat("x", tasks.MaxFeedbackBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	const hint = "usage: goworker request-changes TASK|APPROVAL"
	for _, tt := range []struct {
		name string
		args []string
		hint string
	}{
		{"no id", []string{"request-changes"}, hint},
		{"no feedback", []string{"request-changes", "ap_0001", "--hash", "h"}, hint},
		{"both feedback sources", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback", "x", "--feedback-file", empty}, hint},
		{"extra argument", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback", "x", "more"}, hint},
		{"blank feedback", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback", "  "}, "must not be empty"},
		{"blank file", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback-file", empty}, "must not be empty"},
		{"large file", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback-file", large}, "at most 8192 bytes"},
		{"missing file", []string{"request-changes", "ap_0001", "--hash", "h", "--feedback-file", filepath.Join(dir, "absent")}, "absent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requireCLIFailure(t, 2, tt.hint, append([]string{"--state-dir", dir}, tt.args...)...)
		})
	}
}

func TestPrintDecisionHintsShowsRevisions(t *testing.T) {
	var out strings.Builder
	cli.PrintDecisionHints(&out, client.Approval{ID: "a_1", Hash: "abc", Revisions: 1, MaxRevisions: 2}, "--state-dir /s ")
	for _, want := range []string{
		"revisions: 1 of 2 requested",
		`changes: goworker --state-dir /s request-changes a_1 --hash abc --feedback "..."`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("hints = %q, missing %q", out.String(), want)
		}
	}
	out.Reset()
	cli.PrintDecisionHints(&out, client.Approval{ID: "a_1", Hash: "abc", Revisions: 2, MaxRevisions: 2}, "")
	if !strings.Contains(out.String(), "revisions: 2 of 2 requested") || strings.Contains(out.String(), "request-changes") {
		t.Errorf("hints at the limit = %q", out.String())
	}
}

// nextPending waits for a pending approval other than prior.
func (d *daemonTestClient) nextPending(t *testing.T, prior string) client.Approval {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var list client.ApprovalList
		d.call(t, http.MethodGet, "/approvals", nil, http.StatusOK, &list)
		if approvals := list.Approvals; len(approvals) == 1 && approvals[0].ID != prior {
			return approvals[0]
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("no approval after %s", prior)
	return client.Approval{}
}

func TestCLIRequestChangesFlow(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")
	task := d.submit(t, "changes", "Review this request")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	first := d.pendingApproval(t, task.ID)
	if first.Revisions != 0 || first.MaxRevisions != 2 {
		t.Fatalf("first approval = %+v", first)
	}

	_, stderr := cliSuccess(t, append(state, "approvals", "show", first.ID)...)
	requireCLIHints(t, stderr,
		"revisions: 0 of 2 requested",
		"changes: goworker --state-dir "+cli.ShellQuote(d.state)+" request-changes "+first.ID+" --hash "+first.Hash+" --feedback \"...\"")
	requireCLIFailure(t, 4, "hash does not match", append(state, "request-changes", first.ID, "--hash", "stale", "--feedback", "x")...)
	if !cliJSON[client.Acceptance](t, append(state, "request-changes", first.ID, "--hash", first.Hash, "--feedback", "Rename the helper")...).Accepted {
		t.Fatal("request-changes did not report acceptance")
	}

	second := d.nextPending(t, first.ID)
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	if second.Revisions != 1 || second.MaxRevisions != 2 {
		t.Fatalf("second approval = %+v", second)
	}
	var stored client.Approval
	d.call(t, http.MethodGet, "/approvals/"+first.ID, nil, http.StatusOK, &stored)
	if stored.State != client.ApprovalChangesRequested || stored.Feedback != "Rename the helper" {
		t.Fatalf("first approval after the request = %+v", stored)
	}

	feedback := filepath.Join(d.repo, "feedback.txt")
	writeCLIFixture(t, feedback, []byte("Add a test.\n"))
	if !cliJSON[client.Acceptance](t, append(state, "request-changes", second.ID, "--hash", second.Hash, "--feedback-file", feedback)...).Accepted {
		t.Fatal("request-changes with a file did not report acceptance")
	}
	third := d.nextPending(t, second.ID)
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)

	// Two revisions used: a third request is a conflict and the approval stays pending.
	requireCLIFailure(t, 4, "REVISION_LIMIT", append(state, "request-changes", third.ID, "--hash", third.Hash, "--feedback", "Once more")...)
	if still := d.pendingApproval(t, task.ID); still.ID != third.ID || still.Revisions != 2 {
		t.Fatalf("approval after the refusal = %+v", still)
	}
	if !cliJSON[client.Acceptance](t, append(state, "approve", third.ID, "--hash", third.Hash)...).Accepted {
		t.Fatal("approve did not report acceptance")
	}
	d.awaitTask(t, task.ID, client.TaskSucceeded)
}

func TestReadFeedbackFromStdin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "in.txt")
	writeCLIFixture(t, path, []byte("from stdin\n"))
	stdin, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	original := os.Stdin
	defer func() { os.Stdin = original }()
	os.Stdin = stdin
	got, err := cli.ReadFeedback("-")
	if err != nil || got != "from stdin\n" {
		t.Fatalf("cli.ReadFeedback(-) = %q, %v", got, err)
	}
}

func TestStorageInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"storage"},
		{"storage", "bogus"},
		{"storage", "stats", "extra"},
		{"storage", "prune", "extra"},
		{"storage", "prune", "--older-than", "not-a-duration"},
		{"storage", "prune", "--older-than", "-1h"},
		{"storage", "prune", "--max-bytes", "-5"},
		{"storage", "prune", "--max-bytes", "abc"},
		{"storage", "prune", "--bogus"},
	} {
		requireCLIFailure(t, 2, "usage: goworker storage", append([]string{"--state-dir", dir}, args...)...)
	}
}

func TestStorageStatsAndPruneCLI(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")

	task := d.submit(t, "prune-cli", "Create artifact files")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	cliJSON[client.Acceptance](t, append(state, "cancel", task.ID)...)
	d.awaitTask(t, task.ID, client.TaskCancelled)

	// Age the task's artifact files so --older-than matches them.
	taskDir := filepath.Join(d.state, "artifacts", task.ID)
	oldTime := time.Now().Add(-48 * time.Hour)
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			p := filepath.Join(taskDir, e.Name())
			if err := os.Chtimes(p, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
		}
	}

	stats := cliJSON[client.StorageStats](t, append(state, "storage", "stats")...)
	if stats.FileCount == 0 || stats.EligibleBytes == 0 || stats.TotalBytes != stats.EligibleBytes || stats.ProtectedBytes != 0 {
		t.Fatalf("stats = %+v", stats)
	}

	dry := cliJSON[client.PruneResult](t, append(state, "storage", "prune", "--older-than", "24h", "--dry-run")...)
	if !dry.DryRun || dry.PrunedCount != stats.FileCount || dry.PrunedBytes != stats.EligibleBytes {
		t.Fatalf("dry prune = %+v", dry)
	}

	pruned := cliJSON[client.PruneResult](t, append(state, "storage", "prune", "--older-than", "24h")...)
	if pruned.DryRun || pruned.PrunedCount != stats.FileCount || pruned.RemainingBytes != 0 {
		t.Fatalf("prune = %+v", pruned)
	}

	after := cliJSON[client.StorageStats](t, append(state, "storage", "stats")...)
	if after.FileCount != 0 || after.TotalBytes != 0 {
		t.Fatalf("stats after prune = %+v", after)
	}
}

func i64(v int64) *int64 { return &v }

func TestTeamTableGolden(t *testing.T) {
	resp := client.TeamResponse{
		Members: []client.TeamMember{
			{
				Name:        "ada",
				Role:        "Engineer",
				Description: "Implements requested changes.",
				Profile:     "dev",
				Adapter:     "claude",
				Model:       "sonnet",
				Access:      "edit_and_run",
				Network:     false,
				Tools:       []string{"task.status"},
				MCP:         []string{"docs"},
				Skills:      []string{"review"},
				Usage7d:     client.TeamUsage{TokensIn: i64(1200), TokensOut: i64(340), CostMicroUSD: i64(5000)},
				MaxParallel: 2,
				Running:     []string{"t_0001"},
				Queued:      []string{"t_0002", "t_0003"},
			},
			{
				Name:        "zoe",
				Role:        "Observer",
				Description: "Watches checks and summarizes.",
				Profile:     "ops",
				Adapter:     "fake",
				Model:       "",
				Access:      "read_only",
				Network:     true,
				Tools:       []string{},
				MCP:         []string{},
				Skills:      []string{},
			},
		},
	}
	got := cli.FormatTeamTable(resp)
	if got != teamTableGolden {
		t.Fatalf("got:\n%s\nwant:\n%s", got, teamTableGolden)
	}
	resp.Members[0].Models = []string{"sonnet", "opus"}
	resp.Members[0].ModelStrategy = "fallback"
	if table := cli.FormatTeamTable(resp); !strings.Contains(table, "sonnet > opus (fallback)") {
		t.Fatalf("missing model list and strategy in %s", table)
	}
	resp.Members[0].ModelStrategy = "rotate"
	if table := cli.FormatTeamTable(resp); !strings.Contains(table, "sonnet, opus (rotate)") {
		t.Fatalf("missing rotate model list in %s", table)
	}
}

func TestTeamCommandAndAgentTeamOutput(t *testing.T) {
	stateDir, err := os.MkdirTemp("/tmp", "gwt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	socketPath := client.SocketPath(stateDir)
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	listener, err := listenControlSocket(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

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
			return tools.New(c, map[string]tools.Runner{}, a)
		},
	})
	operatorToken, err := writeOperatorToken(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: api.NewHandler(h, db, operatorToken)}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	<-h.Ready()

	manifestJSON := []byte(`{
		"apiVersion": "goworker/v1",
		"projects": {"proj": {"root": "/tmp/proj"}},
		"tools": [{"name": "task.status", "kind": "hub"}, {"name": "task.submit", "kind": "hub", "workflows": ["wf"]}],
		"profiles": {"member": {"adapter": "fake", "tools": ["task.status", "task.submit"]}, "worker": {"adapter": "fake"}},
		"team": {"ada": {"profile": "member", "role": "Engineer", "description": "Implements changes."}},
		"workflows": {"wf": {"projects": ["proj"], "steps": [{"id": "s1", "type": "agent", "profile": "worker"}, {"id": "gate", "type": "approval", "of": ["s1"]}]}}
	}`)
	rev, err := h.Publish(ctx, manifestJSON, "none", false)
	if err != nil {
		t.Fatal(err)
	}

	c := client.New(socketPath)
	t.Cleanup(c.CloseIdleConnections)
	var tableBuf bytes.Buffer
	if err := cli.TeamCommand(ctx, c, nil, &tableBuf); err != nil {
		t.Fatalf("teamCommand: %v", err)
	}
	if !strings.Contains(tableBuf.String(), "NAME") || !strings.Contains(tableBuf.String(), "ada") || !strings.Contains(tableBuf.String(), "task.status") {
		t.Fatalf("unexpected team table:\n%s", tableBuf.String())
	}

	// Start agent step to run `goworker agent team`.
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "wf", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	var step agents.Step
	select {
	case step = <-agent.started:
	case <-time.After(5 * time.Second):
		t.Fatal("agent step did not start")
	}
	defer close(agent.release)

	var tokenFile string
	for _, entry := range step.Env {
		if v, ok := strings.CutPrefix(entry, "GOWORKER_AGENT_TOKEN_FILE="); ok {
			tokenFile = v
		}
	}
	t.Setenv("GOWORKER_SOCKET", socketPath)
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", tokenFile)

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := agentmcp.Run(ctx, []string{"team"})
	_ = w.Close()
	os.Stdout = old
	var agentBuf bytes.Buffer
	_, _ = agentBuf.ReadFrom(r)
	_ = r.Close()
	if runErr != nil {
		t.Fatalf("agent team: %v", runErr)
	}

	var parsed struct {
		Members []map[string]any `json:"members"`
	}
	if err := json.Unmarshal(agentBuf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid agent team json: %v\n%s", err, agentBuf.String())
	}
	if len(parsed.Members) != 1 {
		t.Fatalf("members = %d, want 1", len(parsed.Members))
	}
	keys := make([]string, 0, len(parsed.Members[0]))
	for k := range parsed.Members[0] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"description", "name", "role"}
	if !slices.Equal(keys, want) {
		t.Fatalf("agent team keys = %v, want %v", keys, want)
	}
}

// The daemon trusts manifest.Parse for every timeout and keeps no defaults of
// its own: a manifest that omits them must come back with the config defaults.
func TestParsedManifestCarriesConfigDefaultTimeouts(t *testing.T) {
	cfg, err := manifest.Parse([]byte(`{
  "apiVersion": "goworker/v1",
  "projects": {"p": {"root": "/srv/p", "check": {"argv": ["/usr/bin/true"]}}},
  "profiles": {"a": {"adapter": "fake", "instructions": "x"}},
  "workflows": {"w": {"projects": ["p"], "steps": [{"id": "s", "type": "agent", "profile": "a"}]}}
}`), manifestAdapters())
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct{ got, want time.Duration }{
		"profile":  {cfg.Profiles["a"].Timeout, manifest.DefaultProfileTimeout},
		"check":    {cfg.Projects["p"].Check.Timeout, manifest.DefaultCheckTimeout},
		"approval": {workflows.EffectiveRails(cfg, "p", "w").Approval.Timeout, manifest.DefaultApprovalTimeout},
	} {
		if tt.got != tt.want {
			t.Errorf("%s timeout = %s, want %s", name, tt.got, tt.want)
		}
	}
}

func TestUsageInvalidArguments(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"usage", "extra"}, {"usage", "--days", "-1"}, {"usage", "--days", "x"}, {"usage", "--bogus"}} {
		requireCLIFailure(t, 2, "usage: goworker usage [--days N]", append([]string{"--state-dir", dir}, args...)...)
	}
}

func TestUsageReportsAttemptsAndKeepsUnknownDistinct(t *testing.T) {
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.check = []string{"/bin/sh", "-c", "echo changed > result.txt"}
	d.publish(t, "none", "demo", "Implement the request.")

	// The fake agent reports tokens but no cost.
	task := d.submit(t, "known", "Report usage")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	cliJSON[client.Acceptance](t, append(state, "cancel", task.ID)...)
	d.awaitTask(t, task.ID, client.TaskCancelled)

	// An adapter that cannot report usage is simulated in the store while the daemon is down.
	d.stop()
	store, err := sqlite.Open(filepath.Join(d.state, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	revision, err := store.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Submit(t.Context(), revision.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: testSignature}); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordStepUsage(t.Context(), claimed.ID, claimed.AttemptID, storage.StepUsage{
		Step: 0, StepID: "implement", Member: "fake", Profile: "fake", Provider: "fake", StartedAt: time.Now(), Duration: time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(t.Context(), claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	d.start(t)

	report := cliJSON[client.UsageReport](t, append(state, "usage", "--days", "3")...)
	if report.Days != 3 || len(report.Attempts) != 2 || len(report.Totals) != 1 {
		t.Fatalf("report = %+v", report)
	}
	known, unknown := report.Attempts[0], report.Attempts[1]
	if known.TaskID != task.ID || known.Attempt != 1 || known.TokensIn == nil || *known.TokensIn <= 0 || known.CostMicroUSD != nil {
		t.Errorf("known attempt = %+v", known)
	}
	if unknown.TaskID != claimed.ID || unknown.TokensIn != nil || unknown.TokensOut != nil || unknown.CostMicroUSD != nil {
		t.Errorf("unknown attempt = %+v", unknown)
	}
	total := report.Totals[0]
	if total.Attempts != 2 || total.UnknownAttempts != 1 || total.UnknownCostAttempts != 2 || total.TokensIn != *known.TokensIn ||
		total.Profile != "fake" || total.Provider != "fake" || total.Day != known.StartedAt.UTC().Format(time.DateOnly) {
		t.Errorf("totals = %+v", total)
	}
	if def := cliJSON[client.UsageReport](t, append(state, "usage")...); def.Days != 7 || len(def.Attempts) != 2 {
		t.Errorf("default report = %+v", def)
	}
}

func TestWatchTerminalExitCodes(t *testing.T) {
	for status, want := range map[client.TaskStatus]int{
		client.TaskSucceeded:   0,
		client.TaskFailed:      10,
		client.TaskCancelled:   11,
		client.TaskInterrupted: 12,
	} {
		err := cli.WatchResult(client.Task{Status: status, Reason: "test reason"})
		got := 0
		if err != nil {
			got = cli.ExitStatus(err)
		}
		if got != want {
			t.Errorf("%s exit code = %d, want %d", status, got, want)
		}
		if err != nil && err.Error() != "test reason" {
			t.Errorf("%s error = %v", status, err)
		}
	}
}

// TestWatchPrintsContinuationEvents serves a feed from a stand-in daemon: the
// fake adapter always reports done, so it cannot produce a continuation.
func TestWatchPrintsContinuationEvents(t *testing.T) {
	state, err := os.MkdirTemp("/tmp", "gw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	listener, err := net.Listen("unix", client.SocketPath(state))
	if err != nil {
		t.Skipf("cannot listen on a Unix socket: %v", err)
	}
	id := "t_0001"
	data := `{"step":"implement","profile":"dev","provider":"fake","ordinal":1,"fix_attempt":0,"previous_log":"artifacts/t_0001/implement.log"}`
	mux := http.NewServeMux()
	mux.HandleFunc("/events", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(client.EventsPage{Next: 2, Events: []client.Event{
			{Seq: 1, TaskID: &id, Kind: "step_continued", Step: 0, Data: json.RawMessage(data)},
			{Seq: 2, TaskID: &id, Kind: "failed", Step: 0, Data: json.RawMessage(`{}`)},
		}})
	})
	mux.HandleFunc("/tasks/"+id, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(client.Task{ID: id, Status: client.TaskFailed, Reason: "continuation_limit_reached: step implement"})
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var runErr error
	output := captureStdout(t, func() { runErr = run(ctx, []string{"--state-dir", state, "watch", id}) })
	if cli.ExitStatus(runErr) != 10 {
		t.Fatalf("watch error = %v", runErr)
	}
	first, _, _ := strings.Cut(output, "\n")
	var event client.Event
	if err := json.Unmarshal([]byte(first), &event); err != nil || event.Kind != "step_continued" || string(event.Data) != data {
		t.Fatalf("first watch line = %q (%v)", first, err)
	}
}

func TestScopedTokenThroughTheCLIAndTheOperatorMCP(t *testing.T) {
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	d := startDaemonTest(t)
	state := []string{"--state-dir", d.state}
	d.publish(t, "none", "demo", "Implement the request.")
	if got := cliJSON[client.Identity](t, append(state, "whoami")...); got.Actor.Kind != "operator" || got.Scope != client.ScopeAll {
		t.Fatalf("whoami with the operator token = %+v", got)
	}
	stdout, stderr := cliSuccess(t, append(state, "token", "create", "bot", "--expires", "1h")...)
	path := strings.TrimSpace(stdout)
	if path != filepath.Join(d.state, "tokens", "bot.token") || stderr != "" {
		t.Fatalf("token create printed %q, %q; want only the path", stdout, stderr)
	}
	secret, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	inputs := filepath.Join(d.repo, "inputs.json")
	writeCLIFixture(t, inputs, []byte(`{"issue":"From the CLI"}`))
	requireCLIFailure(t, 4, "already", append(state, "token", "create", "bot")...)
	requireCLIFailure(t, 2, "token name", append(state, "token", "create", "../bot")...)

	t.Setenv(client.OperatorTokenFileEnv, path)
	if got := cliJSON[client.Identity](t, append(state, "whoami")...); got.Actor != (client.Actor{Kind: "token", Name: "bot"}) || got.Scope != client.ScopeOperate {
		t.Fatalf("whoami with the token = %+v", got)
	}
	task := cliJSON[client.Task](t, append(state, "submit", "demo", "--project", "sandbox", "--input", inputs)...)
	if task.Source != "token/bot" {
		t.Fatalf("submitted task = %+v", task)
	}
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	approval := d.pendingApproval(t, task.ID)
	for _, args := range [][]string{
		{"approve", approval.ID, "--hash", approval.Hash},
		{"reject", approval.ID, "--hash", approval.Hash, "--reason", "no"},
		{"resume"}, {"pause"}, {"token", "create", "other"}, {"token", "revoke", "bot"},
	} {
		requireCLIFailure(t, 6, "a person must do this", append(state, args...)...)
	}

	feedStdin(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_submit","arguments":{"workflow":"demo","project":"sandbox","inputs":{"issue":"From the MCP"}}}}`+"\n")
	reply, _ := cliSuccess(t, append(state, "mcp")...)
	if !strings.Contains(reply, `token/bot`) {
		t.Fatalf("task_submit = %s", reply)
	}

	t.Setenv(client.OperatorTokenFileEnv, "")
	if !cliJSON[client.Acceptance](t, append(state, "approve", approval.ID, "--hash", approval.Hash)...).Accepted {
		t.Fatal("the operator could not approve")
	}
	d.awaitTask(t, task.ID, client.TaskSucceeded)
	report := cliJSON[client.TaskReport](t, append(state, "report", task.ID, "--json")...)
	if len(report.Approvals) != 1 || report.Approvals[0].DecidedBy == nil || report.Approvals[0].DecidedBy.Kind != "operator" {
		t.Fatalf("report approvals = %+v", report.Approvals)
	}

	cliSuccess(t, append(state, "token", "revoke", "bot")...)
	listed, _ := cliSuccess(t, append(state, "token", "list")...)
	if tokens := decodeCLIJSON[client.TokenList](t, listed).Tokens; len(tokens) != 1 || tokens[0].State != "revoked" {
		t.Fatalf("token list = %s", listed)
	}
	if strings.Contains(listed, strings.TrimSpace(string(secret))) {
		t.Fatal("token list prints the secret")
	}
	kept := filepath.Join(d.repo, "kept.token")
	writeCLIFixture(t, kept, secret)
	t.Setenv(client.OperatorTokenFileEnv, kept)
	requireCLIFailure(t, 6, "bot is revoked", append(state, "whoami")...)
	// The revoked token's file is gone, and nothing falls back to operator.token.
	t.Setenv(client.OperatorTokenFileEnv, path)
	requireCLIFailure(t, 6, "OPERATOR_TOKEN_REQUIRED", append(state, "resume")...)
}
