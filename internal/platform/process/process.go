//go:build unix

// Package process supervises child processes for agent adapters.
//
// Children get only an allowlisted environment: PATH, HOME, USER, LOGNAME,
// LANG, LC_*, TMPDIR, GOCACHE, GOMODCACHE and GOPATH, plus the extra keys a
// caller names in Spec.EnvKeys, and explicit values in Spec.Env. Other keys
// and tokens in the parent environment are not passed. GOWORKER_STATE_DIR
// and GOWORKER_OPERATOR_TOKEN_FILE are never passed, even when a caller names
// them, so a child is not told where an operator token is. This is meant for
// trusted local use. The child runs with the caller's UID and can read the user's
// files. Sandboxing is the responsibility of the agent CLI, not this package.
//
// Each child leads a new process group. On timeout or cancellation the group
// gets SIGTERM, then SIGKILL after a grace period. Group members that outlive
// the leader, including ones that keep its output pipes open, are stopped the
// same way. All waits are bounded. If the leader cannot be reaped or the group
// still exists afterwards, Outcome.Err reports ErrUncertain and Run may leave a
// goroutine waiting on the leader. Processes that leave the group (setsid,
// setpgid, daemonizing) are not tracked.
//
// A parent that is killed cannot stop its children. Under WithRecords, Run
// leaves a record of each one, and the next parent ends them with EndLeftovers.
//
// The package also bounds what a child can make the daemon keep: Tail, Clip,
// Log and Capture limit memory, summaries and log files.
package process

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Default escalation timings. Spec fields override them.
const (
	DefaultTermGrace = 5 * time.Second // SIGTERM to SIGKILL
	DefaultKillWait  = 5 * time.Second // SIGKILL to giving up
	DefaultPipeDelay = 2 * time.Second // how long output pipes may outlive the leader
)

const (
	pollInterval = 10 * time.Millisecond
	defaultPath  = "/usr/bin:/bin:/usr/sbin:/sbin"
)

// ErrUncertain means termination of a process group could not be verified.
// Adapters translate it to agents.ErrUncertain.
var ErrUncertain = errors.New("termination could not be verified")

// groupGone reports whether no process remains in the group. Tests replace it.
var groupGone = func(pgid int) bool { return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) }

var envKeys = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true, "TMPDIR": true,
	"GOCACHE": true, "GOMODCACHE": true, "GOPATH": true,
}

// StateDirKey names the daemon state directory, which holds the operator
// token. Children never receive it, neither under that name nor as the value
// of another variable resolved by ResolveEnv.
const StateDirKey = "GOWORKER_STATE_DIR"

// OperatorTokenFileKey names the file of the token an operator client uses.
// Children never receive it either, under the same rules as StateDirKey.
const OperatorTokenFileKey = "GOWORKER_OPERATOR_TOKEN_FILE"

func reservedKey(name string) bool { return name == StateDirKey || name == OperatorTokenFileKey }

// Secrets returns the value of a secret that the hub keeps, by its name.
type Secrets func(name string) (string, error)

// ResolveRef returns the value of "secret:NAME" or "env:SOURCE", and nothing for
// an empty reference.
func ResolveRef(ref string, secrets Secrets) (string, error) {
	if ref == "" {
		return "", nil
	}
	if name, ok := strings.CutPrefix(ref, "secret:"); ok {
		if secrets == nil {
			return "", fmt.Errorf("secret %s is not available", name)
		}
		return secrets(name)
	}
	source := strings.TrimPrefix(ref, "env:")
	value, ok := os.LookupEnv(source)
	if !ok || reservedKey(source) {
		return "", fmt.Errorf("environment variable %s is not set", source)
	}
	return value, nil
}

// ResolveEnv resolves a tool environment mapping, NAME to "env:SOURCE" or "secret:NAME", from
// the parent environment and returns NAME=value entries sorted by name.
// Entries whose name or source is StateDirKey or OperatorTokenFileKey are
// withheld and their names returned in withheld: manifests published before the
// restriction may still name them, and the restriction holds at run time whatever a stored revision
// says. A source that is not set is an error.
func ResolveEnv(refs map[string]string, secrets Secrets) (env, withheld []string, err error) {
	names := make([]string, 0, len(refs))
	for name := range refs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		source := strings.TrimPrefix(refs[name], "env:")
		if reservedKey(name) || reservedKey(source) {
			withheld = append(withheld, name)
			continue
		}
		value, err := ResolveRef(refs[name], secrets)
		if err != nil {
			return nil, nil, err
		}
		env = append(env, name+"="+value)
	}
	return env, withheld, nil
}

// Environ returns the allowlisted environment passed to children, plus the
// parent's values for the extra keys. PATH falls back to a system default when
// the parent has none.
func Environ(extra ...string) (env []string) {
	hasPath := false
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || reservedKey(k) || !envKeys[k] && !strings.HasPrefix(k, "LC_") && !slices.Contains(extra, k) {
			continue
		}
		hasPath = hasPath || k == "PATH"
		env = append(env, kv)
	}
	if !hasPath {
		env = append(env, "PATH="+defaultPath)
	}
	return
}

// Spec describes one supervised process.
type Spec struct {
	Argv        []string  // Argv[0] is the executable path; no shell is involved
	Dir         string    // working directory; empty means the parent's
	Stdin       string    // optional standard input
	StdinReader io.Reader // optional streaming input, mutually exclusive with Stdin
	EnvKeys     []string  // extra parent environment keys the child may see, such as an adapter's home variable
	// Env contains secrets resolved by the caller. Process never logs or reports their values.
	Env            []string
	PathPrepend    []string      // directories placed first in the child PATH
	TempDir        string        // overrides the inherited TMPDIR when non-empty
	GoCache        string        // overrides the inherited GOCACHE when non-empty
	Stdout, Stderr io.Writer     // optional sinks; must tolerate use until Run returns or longer
	Timeout        time.Duration // zero means none; the context cause names the timeout
	TermGrace      time.Duration // zero means DefaultTermGrace
	KillWait       time.Duration // zero means DefaultKillWait
	PipeDelay      time.Duration // zero means DefaultPipeDelay
}

// WithTimeout derives a context that ends after d with a cause that says so.
// A non-positive d returns ctx unchanged.
func WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeoutCause(ctx, d, fmt.Errorf("timeout after %s: %w", d, context.DeadlineExceeded))
}

// Outcome describes how a process ended.
type Outcome struct {
	state     *os.ProcessState // nil if the leader was not reaped
	stopped   error            // context cause when stopped by cancellation or timeout
	stray     bool             // group members outlived the leader
	uncertain bool
}

// ExitCode returns the exit status, or -1 if the leader was killed by a
// signal or not reaped.
func (o Outcome) ExitCode() int {
	if o.state == nil {
		return -1
	}
	return o.state.ExitCode()
}

// Status returns a one-line description of how the process ended.
func (o Outcome) Status() string {
	s := "process not reaped"
	if o.state != nil {
		s = o.state.String()
	}
	if o.stopped != nil {
		s += "; stopped: " + o.stopped.Error()
	}
	if o.stray {
		s += "; group processes outlived the leader and were signaled"
	}
	if o.uncertain {
		s += "; termination could not be verified"
	}
	return s
}

// Err reports cancellation or timeout (wrapping the context cause) and
// ErrUncertain. A non-zero exit status is not an error here.
func (o Outcome) Err() error {
	var errs []error
	if o.uncertain {
		errs = append(errs, ErrUncertain)
	}
	if o.stopped != nil {
		errs = append(errs, fmt.Errorf("process: stopped: %w", o.stopped))
	}
	return errors.Join(errs...)
}

type waiter struct {
	done   <-chan error
	err    error
	reaped bool
}

// settle polls until the leader is reaped and the group is gone, or d elapses.
func (w *waiter) settle(pgid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if !w.reaped {
			select {
			case w.err = <-w.done:
				w.reaped = true
			default:
			}
		}
		if w.reaped && groupGone(pgid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(pollInterval)
	}
}

// Run executes s as the leader of a new process group and returns once the
// leader is reaped and the group is gone, or once the bounded waits run out.
// The returned error covers start failures and a context that ended before
// the start. After the start, inspect Outcome.Err.
func Run(ctx context.Context, s Spec) (o Outcome, err error) {
	if len(s.Argv) == 0 {
		return o, errors.New("process: empty argv")
	}
	if s.Stdin != "" && s.StdinReader != nil {
		return o, errors.New("process: stdin and stdin reader are mutually exclusive")
	}
	seen := make(map[string]bool, len(s.Env))
	for _, entry := range s.Env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || !validEnvName(name) || reservedKey(name) || envKeys[name] || strings.HasPrefix(name, "LC_") || slices.Contains(s.EnvKeys, name) || seen[name] {
			return o, errors.New("process: invalid or reserved extra environment name")
		}
		seen[name] = true
	}
	ctx, cancel := WithTimeout(ctx, s.Timeout)
	defer cancel()
	if ctx.Err() != nil {
		return o, fmt.Errorf("process: not started: %w", context.Cause(ctx))
	}
	termGrace, killWait, pipeDelay := orDefault(s.TermGrace, DefaultTermGrace),
		orDefault(s.KillWait, DefaultKillWait), orDefault(s.PipeDelay, DefaultPipeDelay)

	cmd := exec.Command(s.Argv[0], s.Argv[1:]...)
	cmd.Dir, cmd.Env = s.Dir, append(Environ(s.EnvKeys...), s.Env...)
	if len(s.PathPrepend) > 0 {
		for i, entry := range cmd.Env {
			if after, ok := strings.CutPrefix(entry, "PATH="); ok {
				cmd.Env[i] = "PATH=" + strings.Join(s.PathPrepend, string(os.PathListSeparator)) + string(os.PathListSeparator) + after
				break
			}
		}
	}
	for _, override := range []struct{ key, value string }{{"TMPDIR=", s.TempDir}, {"GOCACHE=", s.GoCache}} {
		if override.value != "" {
			cmd.Env = slices.DeleteFunc(cmd.Env, func(v string) bool { return strings.HasPrefix(v, override.key) })
			cmd.Env = append(cmd.Env, override.key+override.value)
		}
	}
	cmd.Stdout, cmd.Stderr = s.Stdout, s.Stderr
	if s.Stdin != "" {
		cmd.Stdin = strings.NewReader(s.Stdin)
	} else if s.StdinReader != nil {
		cmd.Stdin = s.StdinReader
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = pipeDelay
	if err = cmd.Start(); err != nil {
		return o, fmt.Errorf("process: start: %w", err)
	}
	pgid := cmd.Process.Pid
	forget := record(ctx, pgid)
	defer func() {
		if !o.uncertain {
			forget()
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	w := &waiter{done: done}

	select {
	case w.err = <-done:
		w.reaped = true
	case <-ctx.Done():
		o.stopped = context.Cause(ctx)
	}
	if !w.reaped || !groupGone(pgid) {
		o.stray = w.reaped
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		if !w.settle(pgid, termGrace) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			o.uncertain = !w.settle(pgid, killWait)
		}
	}
	if w.reaped {
		o.state = cmd.ProcessState
		o.stray = o.stray || errors.Is(w.err, exec.ErrWaitDelay)
	}
	return o, nil
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, c := range name {
		if c != '_' && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// CheckDir verifies that dir is an absolute path to an existing directory.
func CheckDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("process: workspace %q must be an absolute path", dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("process: workspace: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("process: workspace %s is not a directory", dir)
	}
	return nil
}
