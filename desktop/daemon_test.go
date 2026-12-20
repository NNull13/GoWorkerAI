//go:build unix

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

var (
	fakeOnce sync.Once
	fakeBin  string
	fakeErr  error
)

// fakeGoworker builds the stand-in daemon once per test run.
func fakeGoworker(t *testing.T) string {
	t.Helper()
	fakeOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gwfake")
		if err != nil {
			fakeErr = err
			return
		}
		fakeBin = filepath.Join(dir, "goworker")
		out, err := exec.Command("go", "build", "-o", fakeBin, "./testdata/fakegoworker").CombinedOutput()
		if err != nil {
			fakeErr = &buildError{err, string(out)}
		}
	})
	if fakeErr != nil {
		t.Fatal(fakeErr)
	}
	return fakeBin
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return "build fake daemon: " + e.err.Error() + "\n" + e.out }

// killFake stops the fake daemon a test started.
func killFake(t *testing.T, stateDir string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile(filepath.Join(stateDir, "fake.pid"))
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(string(raw)); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureStartsTheDaemonNextToTheApp(t *testing.T) {
	state := shortDir(t)
	exeDir := t.TempDir()
	copyFile(t, fakeGoworker(t), filepath.Join(exeDir, "goworker"))
	t.Setenv("PATH", "") // only the app directory may supply the binary
	killFake(t, state)

	l := launcher{stateDir: state, exeDir: exeDir, wait: 5 * time.Second}
	if err := l.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(filepath.Join(state, "fake.args"))
	if err != nil || string(args) != "--state-dir "+state+" serve" {
		t.Fatalf("daemon args = %q, %v", args, err)
	}
	info, err := os.Stat(filepath.Join(state, "logs", "daemon.log"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("daemon.log = %v, %v", info, err)
	}
	dirInfo, err := os.Stat(filepath.Join(state, "logs"))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("logs dir = %v, %v", dirInfo, err)
	}
	if err := l.ensure(t.Context()); err != nil {
		t.Fatalf("second ensure with a running daemon: %v", err)
	}
}

func TestEnsureFindsTheDaemonOnPath(t *testing.T) {
	state := shortDir(t)
	binDir := t.TempDir()
	copyFile(t, fakeGoworker(t), filepath.Join(binDir, "goworker"))
	t.Setenv("PATH", binDir)
	killFake(t, state)

	l := launcher{stateDir: state, exeDir: t.TempDir(), wait: 5 * time.Second}
	if err := l.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureSkipsStartingWhenReachable(t *testing.T) {
	state := stubDaemon(t, stubMux(&recorder{}))
	t.Setenv("PATH", "")
	l := launcher{stateDir: state, exeDir: t.TempDir(), wait: time.Second}
	if err := l.ensure(t.Context()); err != nil {
		t.Fatalf("a reachable daemon needs no binary: %v", err)
	}
}

func TestEnsureReportsAMissingBinary(t *testing.T) {
	t.Setenv("PATH", "")
	l := launcher{stateDir: shortDir(t), exeDir: t.TempDir(), wait: time.Second}
	err := l.ensure(t.Context())
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("ensure error = %v", err)
	}
	hint := l.startupHint(err)
	if !strings.Contains(hint, "goworker --state-dir "+l.stateDir+" serve") {
		t.Fatalf("hint %q lacks the manual command", hint)
	}
}

func TestEnsureTimesOutWhenTheDaemonNeverAnswers(t *testing.T) {
	state := shortDir(t)
	exeDir := t.TempDir()
	script := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(filepath.Join(exeDir, "goworker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	l := launcher{stateDir: state, exeDir: exeDir, wait: 400 * time.Millisecond}
	err := l.ensure(t.Context())
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("ensure error = %v", err)
	}
}

func TestEnsureHonorsCancellation(t *testing.T) {
	exeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(exeDir, "goworker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	l := launcher{stateDir: shortDir(t), exeDir: exeDir, wait: 5 * time.Second}
	if err := l.ensure(ctx); err == nil {
		t.Fatal("cancelled ensure succeeded")
	}
}

func TestReachableTreatsAPIErrorsAsUp(t *testing.T) {
	dir := stubDaemon(t, nil)
	api := client.New(client.SocketPath(dir))
	// A nil handler serves 404, which the client reports as an HTTP error, not a transport failure.
	if !reachable(t.Context(), api) {
		t.Fatal("a daemon that answers with an error should count as reachable")
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/plain/dir": "/plain/dir",
		"/a b/c":     "'/a b/c'",
		"/a\rb/c":    "'/a\rb/c'",
		"it's":       `'it'\''s'`,
		"":           "''",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}
