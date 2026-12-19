//go:build unix

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	termGrace, killWait, pipeDelay = 200*time.Millisecond, 3*time.Second, 200*time.Millisecond
	os.Exit(m.Run())
}

// TestHelperProcess is a child process only when invoked with "-- mode".
// The environment allowlist strips custom variables, so the mode travels in argv.
func TestHelperProcess(t *testing.T) {
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) < 2 {
		return
	}
	os.Exit(helper(args[1], args[2:]))
}

func helper(mode string, args []string) int {
	switch mode {
	case "echo":
		fmt.Println("hello")
		fmt.Fprintln(os.Stderr, "warn")
	case "exit3":
		return 3
	case "stdin":
		io.Copy(os.Stdout, os.Stdin)
	case "pwd":
		wd, _ := os.Getwd()
		fmt.Println("cwd=" + wd)
	case "env":
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			fmt.Println(k)
		}
	case "touch":
		os.WriteFile("launched", nil, 0o600)
	case "spam":
		fmt.Print(strings.Repeat("x", 100_000))
		fmt.Println("END")
	case "sleep":
		time.Sleep(time.Minute)
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("ready")
		time.Sleep(time.Minute)
	case "stubborn-quiet":
		signal.Ignore(syscall.SIGTERM)
		time.Sleep(time.Minute)
	case "orphan", "orphan-stubborn":
		child := "sleep"
		if mode == "orphan-stubborn" {
			child = "stubborn-quiet"
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "--", child)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			return 9
		}
		fmt.Printf("child=%d\n", cmd.Process.Pid)
	case "codex-ok", "codex-args":
		in, _ := io.ReadAll(os.Stdin)
		text := "done: " + string(in)
		if mode == "codex-args" {
			text = strings.Join(args, " ")
		}
		item, _ := json.Marshal(map[string]any{
			"type": "item.completed",
			"item": map[string]string{"id": "i1", "type": "agent_message", "text": text},
		})
		fmt.Println(`{"type":"thread.started","thread_id":"t1"}`)
		fmt.Println(`{"type":"turn.started"}`)
		fmt.Println(string(item))
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)
	case "codex-incomplete":
		io.ReadAll(os.Stdin)
		fmt.Println(`{"type":"turn.started"}`)
		fmt.Println("not json")
	case "codex-failed":
		fmt.Println(`{"type":"turn.failed","error":{"message":"quota exceeded"}}`)
		fmt.Fprintln(os.Stderr, "boom")
		return 1
	case "version":
		fmt.Println("codex-cli 9.9.9")
	default:
		return 99
	}
	return 0
}

func testBin(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func helperArgv(t *testing.T, mode string) []string {
	return []string{testBin(t), "-test.run=^TestHelperProcess$", "--", mode}
}

func command(t *testing.T, mode string) Spec {
	return Spec{Adapter: "command", Workspace: t.TempDir(), Argv: helperArgv(t, mode)}
}

// fakeCodex writes an executable named codex that forwards its argv to a helper mode.
func fakeCodex(t *testing.T, mode string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex")
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' '-test.run=^TestHelperProcess$' -- %s \"$@\"\n", testBin(t), mode)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustContain(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Fatalf("output missing %q:\n%s", s, out)
		}
	}
}

func TestFakeDeterministic(t *testing.T) {
	s := Spec{Adapter: "fake", Prompt: "hello"}
	a, err := Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(context.Background(), s)
	if err != nil || a != b || a.ExitCode != 0 || !strings.HasPrefix(a.Output, "fake: ok") {
		t.Fatalf("got %+v and %+v, %v", a, b, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := Run(ctx, s); !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
		t.Fatalf("canceled fake: %+v, %v", res, err)
	}
}

func TestCommandOutputAndExit(t *testing.T) {
	res, err := Run(context.Background(), command(t, "echo"))
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "hello", "[stderr]\nwarn", "[status] exit status 0")

	res, err = Run(context.Background(), command(t, "exit3"))
	if err != nil || res.ExitCode != 3 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "exit status 3")
}

func TestCommandStdinAndWorkspace(t *testing.T) {
	s := command(t, "stdin")
	s.Prompt = "ping-123"
	res, err := Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "ping-123")

	s = command(t, "pwd")
	want, err := filepath.EvalSymlinks(s.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	res, err = Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "cwd="+want)
}

func TestEnvAllowlist(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("GH_TOKEN", "secret")
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("LC_ALL", "C")
	res, err := Run(context.Background(), command(t, "env"))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, k := range strings.Split(res.Output, "\n") {
		keys[k] = true
	}
	for _, k := range []string{"PATH", "CODEX_HOME", "LC_ALL"} {
		if !keys[k] {
			t.Errorf("missing %s in child env:\n%s", k, res.Output)
		}
	}
	for _, k := range []string{"OPENAI_API_KEY", "GH_TOKEN"} {
		if keys[k] {
			t.Errorf("leaked %s to child", k)
		}
	}

	t.Setenv("PATH", "unused")
	os.Unsetenv("PATH")
	env := strings.Join(environ(), "\n")
	if !strings.Contains(env, "PATH="+defaultPath) {
		t.Errorf("no default PATH: %s", env)
	}
}

func TestNotStartedWhenCanceled(t *testing.T) {
	s := command(t, "touch")
	marker := filepath.Join(s.Workspace, "launched")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := Run(ctx, s)
	if !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
		t.Fatalf("%+v, %v", res, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("process launched despite canceled context")
	}
	if _, err := Run(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("helper did not run:", err)
	}
}

func TestTimeoutEscalatesToKill(t *testing.T) {
	s := command(t, "stubborn")
	s.Timeout = time.Second
	start := time.Now()
	res, err := Run(context.Background(), s)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUncertain) {
		t.Fatalf("err = %v", err)
	}
	if res.ExitCode != -1 {
		t.Fatalf("exit = %d", res.ExitCode)
	}
	mustContain(t, res.Output, "ready", "signal: killed", "timeout after 1s")
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestCancelTerminatesGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	res, err := Run(ctx, command(t, "sleep"))
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUncertain) {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, res.Output, "signal: terminated")
}

func TestDescendantsHoldingPipes(t *testing.T) {
	for _, mode := range []string{"orphan", "orphan-stubborn"} {
		t.Run(mode, func(t *testing.T) {
			start := time.Now()
			res, err := Run(context.Background(), command(t, mode))
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("%+v, %v", res, err)
			}
			mustContain(t, res.Output, "outlived the leader")
			_, rest, _ := strings.Cut(res.Output, "child=")
			line, _, _ := strings.Cut(rest, "\n")
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil {
				t.Fatalf("no child pid in output:\n%s", res.Output)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("child %d still exists: %v", pid, err)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Fatalf("took %s", d)
			}
		})
	}
}

func TestUncertainWhenGroupPersists(t *testing.T) {
	oldGone, oldKill := groupGone, killWait
	groupGone, killWait = func(int) bool { return false }, 300*time.Millisecond
	defer func() { groupGone, killWait = oldGone, oldKill }()

	res, err := Run(context.Background(), command(t, "echo"))
	if !errors.Is(err, ErrUncertain) {
		t.Fatalf("err = %v", err)
	}
	mustContain(t, res.Output, "termination could not be verified")
}

func TestLogBoundedAndPrivate(t *testing.T) {
	old := logLimit
	logLimit = 2048
	defer func() { logLimit = old }()

	s := command(t, "spam")
	s.LogPath = filepath.Join(t.TempDir(), "run.log")
	res, err := Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Output) > outputLimit {
		t.Fatalf("output is %d bytes", len(res.Output))
	}
	mustContain(t, res.Output, "END")

	info, err := os.Stat(s.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("log mode %v", perm)
	}
	if info.Size() > logLimit+512 {
		t.Fatalf("log is %d bytes", info.Size())
	}
	data, _ := os.ReadFile(s.LogPath)
	mustContain(t, string(data), "[log truncated]", "status: exit status 0")

	if res, err := Run(context.Background(), s); err == nil || res.ExitCode != -1 {
		t.Fatal("existing log path was reused")
	}
}

func TestCodexArgvAndPrompt(t *testing.T) {
	ws := t.TempDir()
	s := Spec{Adapter: "codex", Executable: fakeCodex(t, "codex-args"), Workspace: ws, Prompt: "p"}
	res, err := Run(context.Background(), s)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "-a never exec --json --sandbox read-only -", "[codex] turn.completed")

	s.Shell, s.Model = "workspace-write", "gpt-x"
	res, err = Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "-a never exec --json --sandbox workspace-write --model gpt-x -")

	s = Spec{Adapter: "codex", Executable: fakeCodex(t, "codex-ok"), Workspace: ws, Prompt: "fix the test"}
	res, err = Run(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "done: fix the test")
}

func TestCodexFromPath(t *testing.T) {
	exe := fakeCodex(t, "codex-ok")
	t.Setenv("PATH", filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	res, err := Run(context.Background(), Spec{Adapter: "codex", Workspace: t.TempDir(), Prompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Output, "done: x")
}

func TestCodexIncomplete(t *testing.T) {
	s := Spec{Adapter: "codex", Executable: fakeCodex(t, "codex-incomplete"), Workspace: t.TempDir(), Prompt: "x"}
	res, err := Run(context.Background(), s)
	if !errors.Is(err, ErrIncomplete) || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "missing turn.completed (1 events, 1 unparsed lines)")
}

func TestCodexFailed(t *testing.T) {
	s := Spec{Adapter: "codex", Executable: fakeCodex(t, "codex-failed"), Workspace: t.TempDir(), Prompt: "x"}
	res, err := Run(context.Background(), s)
	if err != nil || res.ExitCode != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	mustContain(t, res.Output, "failed: quota exceeded", "boom", "exit status 1")
}

func TestValidation(t *testing.T) {
	ws := t.TempDir()
	exe := fakeCodex(t, "codex-ok")
	echo := helperArgv(t, "echo")
	cases := map[string]Spec{
		"unknown adapter":    {Adapter: "shell", Workspace: ws},
		"negative timeout":   {Adapter: "fake", Timeout: -1},
		"no argv":            {Adapter: "command", Workspace: ws},
		"relative program":   {Adapter: "command", Workspace: ws, Argv: []string{"./x"}},
		"command with shell": {Adapter: "command", Workspace: ws, Argv: echo, Shell: "read-only"},
		"missing workspace":  {Adapter: "command", Workspace: filepath.Join(ws, "nope"), Argv: echo},
		"relative workspace": {Adapter: "command", Workspace: "rel", Argv: echo},
		"codex argv":         {Adapter: "codex", Executable: exe, Workspace: ws, Prompt: "x", Argv: []string{"x"}},
		"codex sandbox":      {Adapter: "codex", Executable: exe, Workspace: ws, Prompt: "x", Shell: "danger-full-access"},
		"codex model flag":   {Adapter: "codex", Executable: exe, Workspace: ws, Prompt: "x", Model: "--yolo"},
		"codex relative exe": {Adapter: "codex", Executable: "codex", Workspace: ws, Prompt: "x"},
		"codex no prompt":    {Adapter: "codex", Executable: exe, Workspace: ws},
	}
	for name, s := range cases {
		if res, err := Run(context.Background(), s); err == nil || res.ExitCode != -1 {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}

func TestVersion(t *testing.T) {
	exe := fakeCodex(t, "version")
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
}
