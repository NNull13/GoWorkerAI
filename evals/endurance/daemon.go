//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const (
	startTimeout = time.Minute
	stopTimeout  = 30 * time.Second
)

// daemon runs goworker serve on a state directory of its own. It signals only
// the process that it started.
type daemon struct {
	binary string
	state  string
	env    []string
	log    *os.File

	cmd  *exec.Cmd
	done chan struct{} // closes when cmd ended
}

// start serves the state directory and waits until the daemon answers.
func (d *daemon) start(ctx context.Context, c *client.Client) error {
	d.cmd = exec.Command(d.binary, "--state-dir", d.state, "serve")
	d.cmd.Env, d.cmd.Stdout, d.cmd.Stderr = d.env, d.log, d.log
	if err := d.cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	d.done = done
	go func(cmd *exec.Cmd) {
		// ProcessState holds how it ended.
		_ = cmd.Wait()
		close(done)
	}(d.cmd)
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	for {
		if _, err := c.Hub(ctx); err == nil {
			return nil
		}
		select {
		case <-done:
			return fmt.Errorf("the daemon ended while starting: %s", d.cmd.ProcessState)
		case <-ctx.Done():
			return errors.New("the daemon did not answer after starting")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// killAfter ends the daemon as a crash would once wait passed, whatever it is
// doing. Agents it had started go on by themselves, as after a real crash.
func (d *daemon) killAfter(wait time.Duration) {
	process := d.cmd.Process
	// The process is ours until Wait returns, and signals fail after that.
	time.AfterFunc(wait, func() { _ = process.Kill() })
}

// ended reports whether the daemon is gone.
func (d *daemon) ended() bool {
	select {
	case <-d.done:
		return true
	default:
		return false
	}
}

// stop asks the daemon to end and reports an unclean exit.
func (d *daemon) stop() error {
	if err := d.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case <-d.done:
	case <-time.After(stopTimeout):
		return errors.Join(errors.New("the daemon did not stop when asked"), d.cmd.Process.Kill())
	}
	if !d.cmd.ProcessState.Success() {
		return fmt.Errorf("the daemon stopped with %s", d.cmd.ProcessState)
	}
	return nil
}

// memory returns the resident memory of the daemon in KiB, or 0 if ps does not
// say.
func (d *daemon) memory(ctx context.Context) int {
	out, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(d.cmd.Process.Pid)).Output()
	if err != nil {
		return 0
	}
	var kib int
	if _, err := fmt.Sscan(string(out), &kib); err != nil {
		return 0
	}
	return kib
}

// git runs git in dir with the environment of the run.
func git(ctx context.Context, env []string, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// runEnv is the environment of the daemon and of git: bin comes first in PATH,
// and home replaces the user's, whose settings and sign-ins must not matter.
func runEnv(bin, home string) []string {
	return []string{
		"PATH=" + bin + string(filepath.ListSeparator) + os.Getenv("PATH"), "HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
	}
}
