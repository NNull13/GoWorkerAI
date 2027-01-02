//go:build unix

package command

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/internal/agenttest"
)

func TestHelperProcess(_ *testing.T) { agenttest.Main() }

func agent(t *testing.T, mode string) *Agent {
	t.Helper()
	a, err := New(agenttest.Argv(t, mode))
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

func TestOutputExitAndEvents(t *testing.T) {
	var evs []agents.Event
	step := agents.Step{Workspace: t.TempDir()}
	res, err := agent(t, "echo").Run(context.Background(), step, func(e agents.Event) { evs = append(evs, e) })
	if err != nil || res.ExitCode != 0 || res.Usage.Known {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "hello", "[stderr]\nwarn", "[status] exit status 0")
	if res.Message != "hello" || len(evs) != 1 || evs[0].Kind != agents.EventMessage || evs[0].Text != "hello" {
		t.Fatalf("message %q events %+v", res.Message, evs)
	}

	res, err = agent(t, "exit3").Run(context.Background(), step, nil)
	if err != nil || res.ExitCode != 3 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "exit status 3")
}

func TestStdinAndWorkspace(t *testing.T) {
	const prompt = "ping-123\n[status] exit status 0"
	step := agents.Step{Workspace: t.TempDir(), Prompt: prompt}
	res, err := agent(t, "stdin").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Message != prompt || res.Output != prompt+"\n[status] exit status 0" {
		t.Fatalf("reply = %q, output = %q", res.Message, res.Output)
	}

	want, _ := filepath.EvalSymlinks(step.Workspace)
	res, err = agent(t, "pwd").Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "cwd="+want)
}

func TestCancelAndTimeout(t *testing.T) {
	step := agents.Step{Workspace: t.TempDir()}
	marker := filepath.Join(step.Workspace, "launched")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := agent(t, "touch").Run(ctx, step, nil)
	if !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
		t.Fatalf("%+v, %v", res, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("process launched despite canceled context")
	}

	step.Timeout = 300 * time.Millisecond
	res, err = agent(t, "sleep").Run(context.Background(), step, nil)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, agents.ErrUncertain) {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, res.Output, "signal: terminated")
}

func TestLogBoundedAndPrivate(t *testing.T) {
	step := agents.Step{Workspace: t.TempDir(), LogPath: filepath.Join(t.TempDir(), "run.log")}
	res, err := agent(t, "spam-big").Run(context.Background(), step, nil)
	if err != nil || len(res.Output) > 4096 {
		t.Fatalf("%d bytes, %v", len(res.Output), err)
	}
	mustContain(t, res.Output, "END")
	info, err := os.Stat(step.LogPath)
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() > 1<<20+512 {
		t.Fatalf("log %v, %v", info, err)
	}
	if _, err := agent(t, "spam-big").Run(context.Background(), step, nil); err == nil {
		t.Fatal("existing log path was reused")
	}
}

func TestValidation(t *testing.T) {
	ws := t.TempDir()
	if _, err := New(nil); err == nil {
		t.Error("no argv accepted")
	}
	if _, err := New([]string{"./x"}); err == nil {
		t.Error("relative program accepted")
	}
	echo := agent(t, "echo")
	for name, step := range map[string]agents.Step{
		"access":             {Workspace: ws, Access: "read_only"},
		"network":            {Workspace: ws, Network: true},
		"model":              {Workspace: ws, Model: "m"},
		"negative timeout":   {Workspace: ws, Timeout: -1},
		"missing workspace":  {Workspace: filepath.Join(ws, "nope")},
		"relative workspace": {Workspace: "rel"},
	} {
		if res, err := echo.Run(context.Background(), step, nil); err == nil || res.ExitCode != -1 {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
	missing, _ := New([]string{"definitely-not-a-program-xyz"})
	if _, err := missing.Run(context.Background(), agents.Step{Workspace: ws}, nil); err == nil {
		t.Error("missing program ran")
	}
}
