//go:build unix

// Package runner launches one task attempt and reports how it ended.
//
// Adapters:
//   - fake: starts no process and returns output derived only from the prompt.
//   - command: runs Spec.Argv in Spec.Workspace with the prompt on stdin.
//   - codex: runs "codex -a never exec --json --sandbox MODE [--model M] -"
//     in Spec.Workspace with the prompt on stdin. No shell is involved.
//
// Children get only an allowlisted environment: PATH, HOME, USER, LOGNAME,
// LANG, LC_*, TMPDIR, CODEX_HOME, GOCACHE, GOMODCACHE and GOPATH. Keys and
// tokens in the parent environment are not passed, so Codex must be
// authenticated through its own config under CODEX_HOME or HOME. This is meant
// for trusted local use. The child runs with the caller's UID and can read
// the user's files. The Codex sandbox is enforced by Codex, not by this package.
//
// Each child leads a new process group. On timeout or cancellation the group
// gets SIGTERM, then SIGKILL after a grace period. Group members that outlive
// the leader, including ones that keep its output pipes open, are stopped the
// same way. All waits are bounded. If the leader cannot be reaped or the group
// still exists afterwards, Run returns ErrUncertain and may leave a goroutine
// waiting on the leader. Processes that leave the group (setsid, setpgid,
// daemonizing) are not tracked.
package runner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// ErrUncertain means termination of the process group could not be verified.
var ErrUncertain = errors.New("runner: termination could not be verified")

// ErrIncomplete means Codex exited 0 without a successful turn.completed event.
var ErrIncomplete = errors.New("runner: codex ended without turn.completed")

type Spec struct {
	Adapter    string        // fake, command or codex
	Executable string        // codex: absolute path; empty means codex from PATH
	Model      string        // codex: optional --model
	Workspace  string        // absolute working directory (command, codex)
	Prompt     string        // stdin for command and codex
	Shell      string        // codex sandbox: read-only (default) or workspace-write
	LogPath    string        // optional raw log, created exclusively, mode 0600, capped
	Argv       []string      // command: Argv[0] is an absolute path or a PATH name
	Timeout    time.Duration // zero means 30 minutes
}

type Result struct {
	ExitCode int    // -1 if not started, killed by a signal or not reaped
	Output   string // bounded summary: useful output and final status
}

var (
	defaultTimeout = 30 * time.Minute
	versionTimeout = 10 * time.Second
)

// Run executes one attempt. A non-zero exit is reported through ExitCode, not
// err. err reports invalid specs, start failures, cancellation or timeout
// (wrapping the context cause), ErrUncertain and ErrIncomplete.
func Run(ctx context.Context, s Spec) (res Result, err error) {
	res.ExitCode = -1
	var argv []string
	switch {
	case s.Timeout < 0:
		err = errors.New("runner: negative timeout")
	case s.Adapter == "fake":
		return runFake(ctx, s)
	case s.Adapter == "command":
		argv, err = commandArgv(s)
	case s.Adapter == "codex":
		argv, err = codexArgv(s)
	default:
		err = fmt.Errorf("runner: unknown adapter %q", s.Adapter)
	}
	if err == nil {
		err = checkWorkspace(s.Workspace)
	}
	if err != nil {
		return
	}
	c := newCapture(s.Adapter == "codex")
	if c.log, err = openLog(s.LogPath); err != nil {
		return
	}
	timeout := cmp.Or(s.Timeout, defaultTimeout)
	c.log.write(fmt.Appendf(nil, "adapter: %s\nargv: %q\nworkspace: %s\nprompt: %d bytes\ntimeout: %s\n---\n",
		s.Adapter, argv, s.Workspace, len(s.Prompt), timeout))

	ctx, cancel := context.WithTimeoutCause(ctx, timeout,
		fmt.Errorf("timeout after %s: %w", timeout, context.DeadlineExceeded))
	defer cancel()
	o, err := execute(ctx, argv, s.Workspace, s.Prompt, c)
	if err != nil {
		c.finish(err.Error())
		return
	}
	var ok bool
	res.ExitCode = o.exitCode()
	res.Output, ok = c.finish(o.status())
	if err = o.err(); err == nil && c.codex != nil && res.ExitCode == 0 && !ok {
		err = ErrIncomplete
	}
	return
}

// Version runs "executable --version" and returns the first line it prints.
// An empty executable means codex from PATH.
func Version(ctx context.Context, executable string) (v string, err error) {
	path, err := codexPath(executable)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	c := newCapture(false)
	o, err := execute(ctx, []string{path, "--version"}, "", "", c)
	if err != nil {
		return
	}
	if err = o.err(); err != nil {
		return
	}
	out, errs := c.streams()
	if o.exitCode() != 0 {
		err = fmt.Errorf("runner: %s --version: %s: %s", path, o.status(), strings.TrimSpace(errs))
		return
	}
	v, _, _ = strings.Cut(strings.TrimSpace(out), "\n")
	if v = strings.TrimSpace(v); v == "" {
		err = fmt.Errorf("runner: %s --version printed nothing", path)
	}
	return
}

func runFake(ctx context.Context, s Spec) (res Result, err error) {
	res.ExitCode = -1
	if ctx.Err() != nil {
		err = fmt.Errorf("runner: not started: %w", context.Cause(ctx))
		return
	}
	l, err := openLog(s.LogPath)
	if err != nil {
		return
	}
	sum := sha256.Sum256([]byte(s.Prompt))
	res = Result{Output: fmt.Sprintf("fake: ok (prompt %d bytes, sha256 %x)", len(s.Prompt), sum[:6])}
	l.write([]byte("adapter: fake\n---\n" + res.Output + "\n"))
	l.close("exit status 0")
	return
}

func commandArgv(s Spec) ([]string, error) {
	switch {
	case len(s.Argv) == 0:
		return nil, errors.New("runner: command needs Argv")
	case s.Executable != "" || s.Model != "" || s.Shell != "":
		return nil, errors.New("runner: command uses only Argv; Executable, Model and Shell must be empty")
	case !filepath.IsAbs(s.Argv[0]) && strings.ContainsRune(s.Argv[0], '/'):
		return nil, fmt.Errorf("runner: program %q must be absolute or a PATH name", s.Argv[0])
	}
	path, err := exec.LookPath(s.Argv[0])
	if err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	return append([]string{path}, s.Argv[1:]...), nil
}

func codexArgv(s Spec) ([]string, error) {
	sandbox := cmp.Or(s.Shell, "read-only")
	switch {
	case len(s.Argv) > 0:
		return nil, errors.New("runner: codex argv is fixed; Argv must be empty")
	case s.Prompt == "":
		return nil, errors.New("runner: codex needs a prompt")
	case sandbox != "read-only" && sandbox != "workspace-write":
		return nil, fmt.Errorf("runner: unsupported codex sandbox %q", s.Shell)
	case s.Model != "" && !validModel(s.Model):
		return nil, fmt.Errorf("runner: invalid model %q", s.Model)
	}
	path, err := codexPath(s.Executable)
	if err != nil {
		return nil, err
	}
	argv := []string{path, "-a", "never", "exec", "--json", "--sandbox", sandbox}
	if s.Model != "" {
		argv = append(argv, "--model", s.Model)
	}
	return append(argv, "-"), nil
}

func codexPath(exe string) (string, error) {
	if exe == "" {
		exe = "codex"
	} else if !filepath.IsAbs(exe) {
		return "", fmt.Errorf("runner: executable %q must be an absolute path", exe)
	}
	path, err := exec.LookPath(exe)
	if err != nil {
		return "", fmt.Errorf("runner: %w", err)
	}
	return path, nil
}

func validModel(m string) bool {
	if strings.HasPrefix(m, "-") {
		return false
	}
	for _, r := range m {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func checkWorkspace(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("runner: workspace %q must be an absolute path", dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("runner: workspace: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("runner: workspace %s is not a directory", dir)
	}
	return nil
}
