//go:build unix

package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

// TestHelperProcess is a child process only when invoked with "-- mode".
// The environment allowlist strips custom variables, so the mode travels in argv.
func TestHelperProcess(_ *testing.T) {
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) < 2 {
		return
	}
	// os.Exit would make a race-enabled helper sleep one second first.
	syscall.Exit(helper(args[1]))
}

func helper(mode string) int {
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
	case "env":
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			fmt.Println(k)
		}
	case "env-value":
		fmt.Print(os.Getenv("TOOL_SECRET"))
	case "touch":
		if err := os.WriteFile("launched", nil, 0o600); err != nil {
			return 1
		}
	case "spam":
		fmt.Print(strings.Repeat("x", 100_000))
		fmt.Println("END")
	case "sleep":
		fmt.Println("ready")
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
	default:
		return 99
	}
	return 0
}

func TestStreamingInputAndExplicitEnv(t *testing.T) {
	s := spec(t, "stdin")
	s.StdinReader = strings.NewReader("streamed")
	r, err := run(context.Background(), t, s)
	if err != nil || r.out != "streamed" {
		t.Fatalf("stream: %q, %v", r.out, err)
	}
	s.Stdin = "conflict"
	if _, err := Run(context.Background(), s); err == nil {
		t.Fatal("expected conflicting stdin error")
	}

	const secret = "sentinel-tool-secret"
	s = spec(t, "env-value")
	s.Env = []string{"TOOL_SECRET=" + secret}
	r, err = run(context.Background(), t, s)
	if err != nil || r.out != secret || strings.Contains(r.o.Status(), secret) || r.o.Err() != nil {
		t.Fatalf("explicit environment failed: %v, %s", err, r.o.Status())
	}
	for _, entry := range []string{"PATH=" + secret, "LC_ALL=" + secret, "GOWORKER_STATE_DIR=" + secret, "GOWORKER_OPERATOR_TOKEN_FILE=" + secret, "HOME=" + secret, "bad-name=" + secret, "NO_EQUALS"} {
		s.Env = []string{entry}
		o, err := Run(context.Background(), s)
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(o.Status(), secret) {
			t.Fatalf("invalid environment accepted or disclosed: %v", err)
		}
	}
}

func helperArgv(t *testing.T, mode string) []string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{bin, "-test.run=^TestHelperProcess$", "--", mode}
}

type result struct {
	o         Outcome
	out, errs string
}

// run executes s and captures its output. A Stdout already set on s also
// receives the child's stdout.
func run(ctx context.Context, t *testing.T, s Spec) (result, error) {
	t.Helper()
	if s.TermGrace == 0 {
		s.TermGrace = 200 * time.Millisecond
	}
	if s.KillWait == 0 {
		s.KillWait = 3 * time.Second
	}
	if s.PipeDelay == 0 {
		s.PipeDelay = 200 * time.Millisecond
	}
	c := NewCapture(nil, nil)
	s.Stderr = c.Stderr()
	if s.Stdout != nil {
		s.Stdout = io.MultiWriter(c.Stdout(), s.Stdout)
	} else {
		s.Stdout = c.Stdout()
	}
	o, err := Run(ctx, s)
	out, errs := c.Finish(o.Status(), nil)
	return result{o, out, errs}, err
}

// readyWriter calls stop once the child has written "ready", so a test ends
// the context only after the child is running and without relying on timers.
type readyWriter struct {
	once sync.Once
	seen []byte
	stop func()
}

func (w *readyWriter) Write(p []byte) (int, error) {
	w.seen = append(w.seen, p...)
	if bytes.Contains(w.seen, []byte("ready")) {
		w.once.Do(w.stop)
	}
	return len(p), nil
}

func spec(t *testing.T, mode string) Spec {
	t.Helper()
	return Spec{Argv: helperArgv(t, mode), Dir: t.TempDir()}
}

func mustContain(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Fatalf("output missing %q:\n%s", s, out)
		}
	}
}

func TestOutputAndExit(t *testing.T) {
	r, err := run(context.Background(), t, spec(t, "echo"))
	if err != nil || r.o.ExitCode() != 0 || r.o.Err() != nil {
		t.Fatalf("%+v, %v", r, err)
	}
	mustContain(t, r.out, "hello")
	mustContain(t, r.errs, "warn")

	r, err = run(context.Background(), t, spec(t, "exit3"))
	if err != nil || r.o.ExitCode() != 3 || r.o.Err() != nil {
		t.Fatalf("%+v, %v", r, err)
	}
	mustContain(t, r.o.Status(), "exit status 3")
}

func TestStdinAndDir(t *testing.T) {
	s := spec(t, "stdin")
	s.Stdin = "ping-123"
	r, err := run(context.Background(), t, s)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, r.out, "ping-123")

	s = spec(t, "pwd")
	want, err := filepath.EvalSymlinks(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err = run(context.Background(), t, s)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, r.out, "cwd="+want)
}

func TestEnvAllowlist(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("GH_TOKEN", "secret")
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("LC_ALL", "C")
	t.Setenv("ADAPTER_HOME", t.TempDir())
	t.Setenv("GOWORKER_STATE_DIR", t.TempDir())
	t.Setenv("GOWORKER_OPERATOR_TOKEN_FILE", "/private/token")
	sp := spec(t, "env")
	sp.EnvKeys = []string{"ADAPTER_HOME", "GOWORKER_STATE_DIR", "GOWORKER_OPERATOR_TOKEN_FILE"}
	r, err := run(context.Background(), t, sp)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, k := range strings.Split(r.out, "\n") {
		keys[k] = true
	}
	for _, k := range []string{"PATH", "ADAPTER_HOME", "LC_ALL"} {
		if !keys[k] {
			t.Errorf("missing %s in child env:\n%s", k, r.out)
		}
	}
	for _, k := range []string{"OPENAI_API_KEY", "GH_TOKEN", "CODEX_HOME", "GOWORKER_STATE_DIR", "GOWORKER_OPERATOR_TOKEN_FILE"} {
		if keys[k] {
			t.Errorf("leaked %s to child", k)
		}
	}

	if env := strings.Join(Environ("GOWORKER_STATE_DIR"), "\n"); strings.Contains(env, "GOWORKER_STATE_DIR=") {
		t.Errorf("Environ passed the state directory: %s", env)
	}

	t.Setenv("PATH", "unused")
	if err := os.Unsetenv("PATH"); err != nil {
		t.Fatal(err)
	}
	if env := strings.Join(Environ(), "\n"); !strings.Contains(env, "PATH="+defaultPath) {
		t.Errorf("no default PATH: %s", env)
	}
}

func TestResolveEnvWithholdsReservedNames(t *testing.T) {
	t.Setenv(StateDirKey, "/private/state")
	t.Setenv(OperatorTokenFileKey, "/private/token")
	t.Setenv("GOWORKER_TEST_SOURCE", "value")
	env, withheld, err := ResolveEnv(map[string]string{
		"B":         "env:GOWORKER_TEST_SOURCE",
		"A":         "env:GOWORKER_TEST_SOURCE",
		"TOKEN":     "env:" + StateDirKey,
		StateDirKey: "env:GOWORKER_TEST_SOURCE",
		"FILE":      "env:" + OperatorTokenFileKey,

		OperatorTokenFileKey: "env:GOWORKER_TEST_SOURCE",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(env, ",") != "A=value,B=value" || strings.Join(withheld, ",") != "FILE,"+OperatorTokenFileKey+","+StateDirKey+",TOKEN" {
		t.Fatalf("env = %q, withheld = %q", env, withheld)
	}
	if env, withheld, err := ResolveEnv(nil, nil); err != nil || env != nil || withheld != nil {
		t.Fatalf("empty mapping: %q %q %v", env, withheld, err)
	}

	const missing = "GOWORKER_TEST_MISSING_SOURCE"
	t.Setenv(missing, "secret")
	if err := os.Unsetenv(missing); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveEnv(map[string]string{"X": "env:" + missing}, nil); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing source: %v", err)
	}
}

func TestNotStartedWhenCanceled(t *testing.T) {
	s := spec(t, "touch")
	marker := filepath.Join(s.Dir, "launched")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, err := run(ctx, t, s)
	if !errors.Is(err, context.Canceled) || r.o.ExitCode() != -1 {
		t.Fatalf("%+v, %v", r, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("process launched despite canceled context")
	}
	if _, err := run(context.Background(), t, s); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("helper did not run:", err)
	}
}

func TestStartFailures(t *testing.T) {
	if _, err := Run(context.Background(), Spec{}); err == nil {
		t.Fatal("empty argv accepted")
	}
	if _, err := Run(context.Background(), Spec{Argv: []string{"/nonexistent/prog"}}); err == nil {
		t.Fatal("missing program started")
	}
}

func TestTimeoutEscalatesToKill(t *testing.T) {
	const timeout = time.Second
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s := spec(t, "stubborn")
	s.Stdout = &readyWriter{stop: func() {
		cancel(fmt.Errorf("timeout after %s: %w", timeout, context.DeadlineExceeded))
	}}
	r, err := run(ctx, t, s)
	if err != nil {
		t.Fatal(err)
	}
	if e := r.o.Err(); !errors.Is(e, context.DeadlineExceeded) || errors.Is(e, ErrUncertain) {
		t.Fatalf("err = %v", e)
	}
	if r.o.ExitCode() != -1 {
		t.Fatalf("exit = %d", r.o.ExitCode())
	}
	mustContain(t, r.out, "ready")
	mustContain(t, r.o.Status(), "signal: killed", "timeout after "+timeout.String())
}

func TestCancelTerminatesGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := spec(t, "sleep")
	s.Stdout = &readyWriter{stop: cancel}
	r, err := run(ctx, t, s)
	if err != nil {
		t.Fatal(err)
	}
	if e := r.o.Err(); !errors.Is(e, context.Canceled) || errors.Is(e, ErrUncertain) {
		t.Fatalf("err = %v", e)
	}
	mustContain(t, r.o.Status(), "signal: terminated")
}

func TestDescendantsHoldingPipes(t *testing.T) {
	for _, mode := range []string{"orphan", "orphan-stubborn"} {
		t.Run(mode, func(t *testing.T) {
			r, err := run(context.Background(), t, spec(t, mode))
			if err != nil || r.o.ExitCode() != 0 {
				t.Fatalf("%+v, %v", r, err)
			}
			mustContain(t, r.o.Status(), "outlived the leader")
			_, rest, _ := strings.Cut(r.out, "child=")
			line, _, _ := strings.Cut(rest, "\n")
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil {
				t.Fatalf("no child pid in output:\n%s", r.out)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("child %d still exists: %v", pid, err)
			}
		})
	}
}

func TestUncertainWhenGroupPersists(t *testing.T) {
	old := groupGone
	groupGone = func(int) bool { return false }
	defer func() { groupGone = old }()

	s := spec(t, "echo")
	s.KillWait = 300 * time.Millisecond
	r, err := run(context.Background(), t, s)
	if err != nil || !errors.Is(r.o.Err(), ErrUncertain) {
		t.Fatalf("err = %v, %v", err, r.o.Err())
	}
	mustContain(t, r.o.Status(), "termination could not be verified")
}

func TestWithTimeoutAndCheckDir(t *testing.T) {
	ctx, cancel := WithTimeout(context.Background(), 0)
	defer cancel()
	if ctx.Err() != nil {
		t.Fatal("zero timeout ended the context")
	}
	expired, expire := WithTimeout(context.Background(), time.Nanosecond)
	defer expire()
	<-expired.Done()
	if cause := context.Cause(expired); !errors.Is(cause, context.DeadlineExceeded) || !strings.Contains(cause.Error(), "timeout after 1ns") {
		t.Fatalf("cause = %v", cause)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"rel", filepath.Join(dir, "nope"), file} {
		if CheckDir(bad) == nil {
			t.Errorf("CheckDir(%q) accepted", bad)
		}
	}
	if err := CheckDir(dir); err != nil {
		t.Fatal(err)
	}
}

func TestPathPrepend(t *testing.T) {
	t.Setenv("PATH", "/original")
	var output strings.Builder
	result, err := Run(context.Background(), Spec{Argv: []string{"/bin/sh", "-c", "printf %s \"$PATH\""}, PathPrepend: []string{"/first", "/second"}, Stdout: &output})
	if err != nil || result.Err() != nil || result.ExitCode() != 0 {
		t.Fatalf("run: %v %v %d", err, result.Err(), result.ExitCode())
	}
	if got, want := output.String(), "/first"+string(os.PathListSeparator)+"/second"+string(os.PathListSeparator)+"/original"; got != want {
		t.Fatalf("PATH = %q, want %q", got, want)
	}
}

func TestDirectoryOverrides(t *testing.T) {
	t.Setenv("TMPDIR", "/parent-tmp")
	t.Setenv("GOCACHE", "/parent-cache")
	for _, tt := range []struct {
		name string
		spec Spec
		want string
	}{
		{"none", Spec{}, "/parent-tmp /parent-cache"},
		{"temporary directory", Spec{TempDir: "/child-tmp"}, "/child-tmp /parent-cache"},
		{"Go cache", Spec{GoCache: "/child cache"}, "/parent-tmp /child cache"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			tt.spec.Argv, tt.spec.Stdout = []string{"/bin/sh", "-c", `printf %s "$TMPDIR $GOCACHE"`}, &out
			o, err := Run(t.Context(), tt.spec)
			if err != nil || o.Err() != nil || out.String() != tt.want {
				t.Fatalf("%q, %v, %v; want %q", out.String(), err, o.Err(), tt.want)
			}
		})
	}
}
