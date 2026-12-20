//go:build unix

package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/adapters/agents/agenttest"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

func TestHelperProcess(t *testing.T) { agenttest.Main() }

func agent(t *testing.T, mode string) *Agent {
	t.Helper()
	a, err := New(agenttest.FakeCodex(t, mode))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustContain(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Fatalf("output missing %q:\n%s", s, out)
		}
	}
}

func TestArgvAndPrompt(t *testing.T) {
	step := runtime.AgentStep{Workspace: t.TempDir(), Prompt: "p"}
	res, err := agent(t, "codex-args").Run(context.Background(), step, nil)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "-a never exec --json --sandbox read-only -", "[codex] turn.completed")

	step.Sandbox = "workspace" // the manifest's name for workspace-write
	res, err = agent(t, "codex-args").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "--sandbox workspace-write -")

	step.Sandbox, step.Model = "workspace-write", "gpt-x"
	res, err = agent(t, "codex-args").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "-a never exec --json --sandbox workspace-write --model gpt-x -")

	step = runtime.AgentStep{Workspace: t.TempDir(), Prompt: "fix the test"}
	res, err = agent(t, "codex-ok").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "done: fix the test")
	if res.Message != "done: fix the test" || res.SessionID != "t1" || res.Usage.Known {
		t.Fatalf("%+v", res)
	}
}

func TestEvents(t *testing.T) {
	var evs []runtime.AgentEvent
	step := runtime.AgentStep{Workspace: t.TempDir(), Prompt: "x"}
	if _, err := agent(t, "codex-ok").Run(context.Background(), step, func(e runtime.AgentEvent) { evs = append(evs, e) }); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 || evs[0].Kind != runtime.EventSession || evs[0].SessionID != "t1" ||
		evs[1].Kind != runtime.EventMessage || evs[1].Text != "done: x" ||
		evs[2].Kind != runtime.EventMessage || !strings.Contains(evs[2].Text, "command_execution") {
		t.Fatalf("events %+v", evs)
	}

	evs = nil
	if _, err := agent(t, "codex-failed").Run(context.Background(), step, func(e runtime.AgentEvent) { evs = append(evs, e) }); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Kind != runtime.EventError || evs[0].Text != "quota exceeded" {
		t.Fatalf("events %+v", evs)
	}
}

func TestFromPath(t *testing.T) {
	exe := agenttest.FakeCodex(t, "codex-ok")
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	a, _ := New("")
	res, err := a.Run(context.Background(), runtime.AgentStep{Workspace: t.TempDir(), Prompt: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "done: x")
}

func TestIncompleteAndFailed(t *testing.T) {
	step := runtime.AgentStep{Workspace: t.TempDir(), Prompt: "x"}
	res, err := agent(t, "codex-incomplete").Run(context.Background(), step, nil)
	if !errors.Is(err, ErrIncomplete) || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "missing turn.completed (1 events, 1 unparsed lines)")

	res, err = agent(t, "codex-failed").Run(context.Background(), step, nil)
	if err != nil || res.ExitCode != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "failed: quota exceeded", "boom", "exit status 1")

	res, err = agent(t, "codex-error").Run(context.Background(), step, nil)
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "failed: stream lost")
}

func TestCancelAndTimeout(t *testing.T) {
	step := runtime.AgentStep{Workspace: t.TempDir(), Prompt: "x", Timeout: 300 * time.Millisecond}
	_, err := agent(t, "sleep").Run(context.Background(), step, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := agent(t, "sleep").Run(ctx, step, nil); !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestValidation(t *testing.T) {
	ws := t.TempDir()
	good := runtime.AgentStep{Workspace: ws, Prompt: "x"}
	cases := map[string]runtime.AgentStep{
		"sandbox":            {Workspace: ws, Prompt: "x", Sandbox: "danger-full-access"},
		"model flag":         {Workspace: ws, Prompt: "x", Model: "--yolo"},
		"model space":        {Workspace: ws, Prompt: "x", Model: "a b"},
		"no prompt":          {Workspace: ws},
		"negative timeout":   {Workspace: ws, Prompt: "x", Timeout: -1},
		"missing workspace":  {Workspace: filepath.Join(ws, "nope"), Prompt: "x"},
		"relative workspace": {Workspace: "rel", Prompt: "x"},
	}
	for name, step := range cases {
		if res, err := agent(t, "codex-ok").Run(context.Background(), step, nil); err == nil || res.ExitCode != -1 {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
	if _, err := New("codex"); err == nil {
		t.Error("relative executable accepted")
	}
	missing, _ := New(filepath.Join(ws, "nope"))
	if _, err := missing.Run(context.Background(), good, nil); err == nil {
		t.Error("missing executable ran")
	}
	log := filepath.Join(t.TempDir(), "x.log")
	good.LogPath = log
	if _, err := agent(t, "codex-ok").Run(context.Background(), good, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := agent(t, "codex-ok").Run(context.Background(), good, nil); err == nil {
		t.Error("existing log reused")
	}
}

func TestVersion(t *testing.T) {
	exe := agenttest.FakeCodex(t, "version")
	if v, err := Version(context.Background(), exe); err != nil || v != "codex-cli 9.9.9" {
		t.Fatalf("%q, %v", v, err)
	}
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if v, err := Version(context.Background(), ""); err != nil || v != "codex-cli 9.9.9" {
		t.Fatalf("PATH lookup: %q, %v", v, err)
	}
	if _, err := Version(context.Background(), "relative/codex"); err == nil {
		t.Fatal("relative executable accepted")
	}
	if _, err := Version(context.Background(), filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("missing executable accepted")
	}
	if _, err := Version(context.Background(), agenttest.FakeCodex(t, "exit3")); err == nil {
		t.Fatal("failing --version accepted")
	}
	if _, err := Version(context.Background(), agenttest.FakeCodex(t, "pwd0")); err == nil {
		t.Fatal("--version with exit 99 accepted")
	}
}

func TestCodexHomeReachesChildOnly(t *testing.T) {
	t.Setenv("CODEX_HOME", "/opt/codex-home")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	exe := filepath.Join(t.TempDir(), "codex")
	script := "#!/bin/sh\n[ \"$CODEX_HOME\" = /opt/codex-home ] || exit 1\n[ -z \"$OPENAI_API_KEY\" ] || exit 1\n" +
		"printf '%s\\n' '{\"type\":\"turn.completed\"}'\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	a, err := New(exe)
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Run(context.Background(), runtime.AgentStep{Workspace: t.TempDir(), Prompt: "p"}, nil)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
}
