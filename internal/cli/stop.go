package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/service"
)

// stopTimeout is how long goworker stop waits for the daemon to go away, and
// stopPoll is how often it asks. Tests shorten both.
var (
	stopTimeout = 30 * time.Second
	stopPoll    = 100 * time.Millisecond
)

// daemonStopper is the part of the client that goworker stop needs.
type daemonStopper interface {
	Hub(context.Context) (client.HubStatus, error)
	Shutdown(context.Context) (client.Acceptance, error)
}

// RunStop runs goworker stop [--force]. globals is what the person passed
// before the command, so the printed commands reach the same daemon, and
// stateDir is the directory that the daemon holds.
func RunStop(ctx context.Context, c daemonStopper, args []string, globals, stateDir string, w io.Writer, newManager func() (service.Manager, error)) error {
	force := len(args) == 1 && args[0] == "--force"
	if len(args) > 1 || len(args) == 1 && !force {
		return usage(Usage("stop"))
	}
	hubStatus, err := c.Hub(ctx)
	if daemonGone(err) {
		_, err = fmt.Fprintln(w, "the daemon is not running")
		return err
	}
	if err != nil {
		return err
	}
	if len(hubStatus.ActiveTasks) > 0 && !force {
		return ExitError{Code: 4, Message: fmt.Sprintf(
			"the daemon is running %s; nothing was stopped\nrunning: %s\ngoworker %sstop --force stops anyway: each task repeats the step it is in when the daemon starts again",
			countTasks(len(hubStatus.ActiveTasks)), strings.Join(hubStatus.ActiveTasks, ", "), globals)}
	}
	underService := runsUnderService(ctx, newManager)
	// A daemon that went away since the status call has done what was asked.
	if _, shutdownErr := c.Shutdown(ctx); shutdownErr != nil && !daemonGone(shutdownErr) {
		return shutdownErr
	}
	if waitErr := waitForDaemonToGo(ctx, c, stateDir); waitErr != nil {
		return waitErr
	}
	if _, err = fmt.Fprintln(w, "the daemon stopped"); err != nil {
		return err
	}
	if len(hubStatus.ActiveTasks) > 0 {
		_, err = fmt.Fprintf(w, "stopped halfway: %s\neach one goes on by itself when the daemon starts again\n", strings.Join(hubStatus.ActiveTasks, ", "))
		if err != nil {
			return err
		}
	}
	if underService {
		_, err = fmt.Fprintln(w, "the service starts it again at the next login; goworker service uninstall removes it")
	}
	return err
}

func countTasks(n int) string {
	if n == 1 {
		return "1 task"
	}
	return fmt.Sprintf("%d tasks", n)
}

// daemonGone reports whether err says that no daemon answers on the socket.
func daemonGone(err error) bool {
	var transport *client.TransportError
	return errors.As(err, &transport) && isSocketDown(err)
}

// runsUnderService reports whether the user service is installed and running,
// which is when it started this daemon. A service manager that cannot be asked
// counts as no service.
func runsUnderService(ctx context.Context, newManager func() (service.Manager, error)) bool {
	manager, err := newManager()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, err := manager.Status(ctx)
	return err == nil && status.Installed && status.Running
}

// waitForDaemonToGo returns when the socket stops answering and stateDir is
// free, so that a daemon started right after finds it so.
func waitForDaemonToGo(ctx context.Context, c daemonStopper, stateDir string) error {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	for {
		_, err := c.Hub(ctx)
		if daemonGone(err) && isFree(stateDir) {
			return nil
		}
		select {
		case <-ctx.Done():
			if cause := context.Cause(ctx); errors.Is(cause, context.Canceled) {
				return cause
			}
			return fmt.Errorf("the daemon did not stop within %s; it may still be stopping tasks, check goworker status", stopTimeout)
		case <-time.After(stopPoll):
		}
	}
}

// isFree reports whether no daemon holds the lock of stateDir. A directory
// without a lock is one that reaches a daemon on another machine.
func isFree(stateDir string) bool {
	lock, err := os.OpenFile(filepath.Join(stateDir, "daemon.lock"), os.O_RDWR, 0)
	if err != nil {
		return true
	}
	defer lock.Close()
	return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}
