//go:build unix

// Package agenttest supports adapter tests with a helper child process: the
// test binary re-executes itself in a scripted mode, so tests need neither
// credentials nor external CLIs. A test package that uses it must define
//
//	func TestHelperProcess(t *testing.T) { agenttest.Main() }
//
// Test support only: production code must not import this package.
package agenttest

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

// Main runs the helper mode named after "--" in os.Args and exits. It returns
// immediately in a normal test run.
func Main() {
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) < 2 {
		return
	}
	// os.Exit would make a race-enabled helper sleep one second first.
	syscall.Exit(run(args[1], args[2:]))
}

// Argv returns a command line that runs the helper in the given mode.
func Argv(t testing.TB, mode string) []string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{bin, "-test.run=^TestHelperProcess$", "--", mode}
}

// FakeCodex writes an executable named codex that forwards its arguments to
// the helper in the given mode and returns its path.
func FakeCodex(t testing.TB, mode string) string {
	t.Helper()
	argv := Argv(t, mode)
	path := filepath.Join(t.TempDir(), "codex")
	scriptBody := fmt.Sprintf("exec '%s' '%s' -- %s \"$@\"\n", argv[0], argv[1], mode)
	clitest.Write(t, path, scriptBody)
	return path
}

func run(mode string, args []string) int {
	switch mode {
	case "echo":
		fmt.Println("hello")
		fmt.Fprintln(os.Stderr, "warn")
	case "exit3":
		return 3
	case "stdin":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "pwd":
		wd, _ := os.Getwd()
		fmt.Println("cwd=" + wd)
	case "touch":
		if err := os.WriteFile("launched", nil, 0o600); err != nil {
			return 1
		}
	case "spam":
		fmt.Print(strings.Repeat("x", 100_000))
		fmt.Println("END")
	case "spam-big": // about 2 MiB in lines, more than any log limit
		line := strings.Repeat("x", 1023) + "\n"
		for range 2048 {
			fmt.Print(line)
		}
		fmt.Println("END")
	case "sleep":
		time.Sleep(time.Minute)
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("ready")
		time.Sleep(time.Minute)
	case "orphan":
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "--", "sleep")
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
		fmt.Println(`{"type":"thread.started","thread_id":"t1"}`)
		fmt.Println(`{"type":"turn.started"}`)
		fmt.Printf("{\"type\":\"item.completed\",\"item\":{\"id\":\"i1\",\"type\":\"agent_message\",\"text\":%q}}\n", text)
		fmt.Println(`{"type":"item.started","item":{"id":"i2","type":"command_execution","command":"ls","exit_code":null}}`)
		fmt.Println(`{"type":"item.completed","item":{"id":"i2","type":"command_execution","command":"ls","aggregated_output":"a\n","exit_code":0}}`)
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)
	case "codex-incomplete":
		_, _ = io.ReadAll(os.Stdin)
		fmt.Println(`{"type":"turn.started"}`)
		fmt.Println("not json")
	case "codex-failed":
		fmt.Println(`{"type":"turn.failed","error":{"message":"quota exceeded"}}`)
		fmt.Fprintln(os.Stderr, "boom")
		return 1
	case "codex-error":
		fmt.Println(`{"type":"error","message":"stream lost"}`)
	case "version":
		fmt.Println("codex-cli 9.9.9")
	default:
		return 99
	}
	return 0
}

// RecordingCLI installs a shim that records each argv element, stdin and cwd
// in the workspace before emitting the supplied provider output.
func RecordingCLI(t testing.TB, name, output string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	scriptBody := `set -eu
printf '%s\000' "$@" > recorded-argv
pwd -P > recorded-cwd
cat > recorded-stdin
printf '%s' "${CLAUDE_CODE_DISABLE_AUTO_MEMORY-}" > recorded-auto-memory
cat <<'PROVIDER_OUTPUT'
` + output + "\nPROVIDER_OUTPUT\n"
	clitest.Write(t, path, scriptBody)
	return path
}

// CheckInvocation checks the inputs received by a RecordingCLI shim.
func CheckInvocation(t testing.TB, workspace, prompt string, argv []string) {
	t.Helper()
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(workspace, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	canonical, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if got := read("recorded-cwd"); got != canonical+"\n" {
		t.Errorf("cwd = %q, want %q", got, canonical)
	}
	if got := read("recorded-stdin"); got != prompt {
		t.Errorf("stdin = %q, want %q", got, prompt)
	}
	if got := strings.Split(strings.TrimSuffix(read("recorded-argv"), "\x00"), "\x00"); !slices.Equal(got, argv) {
		t.Errorf("argv = %q, want %q", got, argv)
	}
}
