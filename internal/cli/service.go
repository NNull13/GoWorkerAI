package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/service"
)

// startTimeout is how long goworker service install waits for the daemon to
// answer, and startPoll is how often it asks. Tests shorten both.
var (
	startTimeout = 30 * time.Second
	startPoll    = 100 * time.Millisecond
)

type serviceTaskLister interface {
	ListTasks(context.Context, client.ListTasksOptions) (client.TaskPage, error)
}

// RunService runs goworker service install|uninstall|status.
func RunService(ctx context.Context, c serviceTaskLister, args []string, stateDir string, w io.Writer, newManager func() (service.Manager, error)) error {
	if len(args) != 1 || (args[0] != "install" && args[0] != "uninstall" && args[0] != "status") {
		return usage(Usage("service"))
	}
	manager, err := newManager()
	if err != nil {
		return err
	}
	switch args[0] {
	case "install":
		if err := installService(ctx, manager, stateDir); err != nil {
			return err
		}
		if err := waitForDaemonToAnswer(ctx, c, serviceLog(stateDir)); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w, "the service is installed and its daemon is running"); err != nil {
			return err
		}
		return printLogoutNote(ctx, w, manager)
	case "uninstall":
		return manager.Uninstall(ctx)
	default:
		return printServiceStatus(ctx, w, manager, c)
	}
}

// UserServiceManager returns the platform user service manager.
func UserServiceManager() (service.Manager, error) {
	home, err := os.UserHomeDir()
	return service.Manager{Home: home, UID: os.Getuid(), GOOS: runtime.GOOS, Run: runServiceManager}, err
}

func installService(ctx context.Context, manager service.Manager, stateDir string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find goworker executable: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("resolve goworker executable: %w", err)
	}
	logPath := serviceLog(stateDir)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return fmt.Errorf("create service log directory: %w", err)
	}
	return manager.Install(ctx, service.Unit{
		Label: service.Label, Executable: exe, StateDir: stateDir,
		LogPath: logPath,
	})
}

func serviceLog(stateDir string) string { return filepath.Join(stateDir, "logs", "daemon.log") }

// waitForDaemonToAnswer returns when the daemon of a service that was just
// installed answers. The service manager returns before the daemon is ready,
// and a daemon that cannot start would otherwise go unnoticed.
func waitForDaemonToAnswer(ctx context.Context, c serviceTaskLister, logPath string) error {
	waitCtx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	for {
		_, err := c.ListTasks(waitCtx, client.ListTasksOptions{Limit: 1})
		if err == nil {
			return nil
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("the service is installed, but its daemon does not answer after %s; it keeps trying, and the reason is in %s", startTimeout, logPath)
		case <-time.After(startPoll):
		}
	}
}

func printServiceStatus(ctx context.Context, w io.Writer, manager service.Manager, c serviceTaskLister) error {
	status, err := manager.Status(ctx)
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, probeErr := c.ListTasks(probeCtx, client.ListTasksOptions{Limit: 1})
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "installed: %s\nrunning: %s\nreachable: %s\n",
		yesNo(status.Installed), yesNo(status.Running), yesNo(probeErr == nil))
	if err != nil || !status.Installed {
		return err
	}
	return printLogoutNote(ctx, w, manager)
}

// printLogoutNote warns when the daemon will not outlive the user's sessions.
func printLogoutNote(ctx context.Context, w io.Writer, manager service.Manager) error {
	if !manager.EndsAtLogout(ctx) {
		return nil
	}
	_, err := fmt.Fprintln(w, "note: the daemon stops when your last session ends, SSH included, and does not start at boot; to keep it running: sudo loginctl enable-linger \"$USER\"")
	return err
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func runServiceManager(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// systemctl may need the user session's bus address and runtime directory.
	cmd.Env = process.Environ("DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME")
	// Stable diagnostics let the manager distinguish absence from other failures.
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	cmd.WaitDelay = process.DefaultPipeDelay
	return cmd.CombinedOutput()
}
