//go:build unix

package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

var (
	termGrace    = 5 * time.Second
	killWait     = 5 * time.Second
	pipeDelay    = 2 * time.Second // how long output pipes may outlive the leader
	pollInterval = 10 * time.Millisecond
	groupGone    = func(pgid int) bool { return errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) }
)

const defaultPath = "/usr/bin:/bin:/usr/sbin:/sbin"

var envKeys = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true, "TMPDIR": true,
	"CODEX_HOME": true, "GOCACHE": true, "GOMODCACHE": true, "GOPATH": true,
}

func environ() (env []string) {
	hasPath := false
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || !envKeys[k] && !strings.HasPrefix(k, "LC_") {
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

type outcome struct {
	state     *os.ProcessState // nil if the leader was not reaped
	stopped   error            // context cause when stopped by cancellation or timeout
	stray     bool             // group members outlived the leader
	uncertain bool
}

func (o outcome) exitCode() int {
	if o.state == nil {
		return -1
	}
	return o.state.ExitCode()
}

func (o outcome) status() string {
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

func (o outcome) err() error {
	var errs []error
	if o.uncertain {
		errs = append(errs, ErrUncertain)
	}
	if o.stopped != nil {
		errs = append(errs, fmt.Errorf("runner: stopped: %w", o.stopped))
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

// execute runs argv as the leader of a new process group and returns once the
// leader is reaped and the group is gone, or once the bounded waits run out.
func execute(ctx context.Context, argv []string, dir, stdin string, c *capture) (o outcome, err error) {
	if ctx.Err() != nil {
		err = fmt.Errorf("runner: not started: %w", context.Cause(ctx))
		return
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, environ()
	cmd.Stdout, cmd.Stderr = stream{c, false}, stream{c, true}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = pipeDelay
	if err = cmd.Start(); err != nil {
		err = fmt.Errorf("runner: start: %w", err)
		return
	}
	pgid := cmd.Process.Pid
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
	return
}
