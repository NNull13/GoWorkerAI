//go:build unix

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const (
	probeTimeout = time.Second
	startTimeout = 5 * time.Second
	pollInterval = 100 * time.Millisecond
	shellTimeout = 3 * time.Second
)

// Launcher finds and starts the daemon for one state directory.
type Launcher struct {
	stateDir string
	// exeDir is the directory of the app executable, searched first.
	exeDir string
	// wait bounds how long to wait for a freshly started daemon.
	wait time.Duration
}

// NewLauncher returns a Launcher for stateDir that searches next to the app
// executable first, then PATH.
func NewLauncher(stateDir string) (Launcher, error) {
	exe, err := os.Executable()
	if err != nil {
		return Launcher{}, fmt.Errorf("locate app executable: %w", err)
	}
	return Launcher{stateDir: stateDir, exeDir: filepath.Dir(exe), wait: startTimeout}, nil
}

// manualCommand is what the user can run to start the daemon themselves.
func (l Launcher) manualCommand() string {
	return "goworker --state-dir " + shellQuote(l.stateDir) + " serve"
}

// errRemote reports that nothing answers in a directory of a daemon that runs
// on another machine.
var errRemote = errors.New("the daemon runs on another machine and does not answer")

// Remote reports whether the state directory belongs to a daemon on another
// machine, reached through a forwarded socket: it holds a socket or a copy of
// the operator token and no database. A daemon creates its database before
// either of them and never removes it.
func (l Launcher) Remote() bool {
	exists := func(path string) bool {
		_, err := os.Lstat(path)
		return err == nil
	}
	return (exists(client.SocketPath(l.stateDir)) || exists(client.OperatorTokenPath(l.stateDir))) &&
		!exists(filepath.Join(l.stateDir, "state.sqlite"))
}

// Ensure returns nil once the daemon answers on its socket, starting it when
// needed. It never starts one in the directory of a remote daemon.
func (l Launcher) Ensure(ctx context.Context) error {
	daemonClient := client.New(client.SocketPath(l.stateDir))
	defer daemonClient.CloseIdleConnections()
	if reachable(ctx, daemonClient) {
		return nil
	}
	if l.Remote() {
		return errRemote
	}
	bin, err := l.find()
	if err != nil {
		return err
	}
	if err := l.start(bin); err != nil {
		return err
	}
	deadline := time.NewTimer(l.wait)
	defer deadline.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("the daemon did not answer within %s; see %s", l.wait, l.logPath())
		case <-tick.C:
			if reachable(ctx, daemonClient) {
				return nil
			}
		}
	}
}

// reachable reports whether a daemon answers. Any API response counts: the
// daemon is up even when it rejects the request.
func reachable(ctx context.Context, api *client.Client) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, err := api.ListTasks(ctx, client.ListTasksOptions{Limit: 1})
	var transport *client.TransportError
	return !errors.As(err, &transport)
}

// find looks for goworker next to the app, then on PATH.
func (l Launcher) find() (string, error) {
	beside := filepath.Join(l.exeDir, "goworker")
	if info, err := os.Stat(beside); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
		return beside, nil
	}
	path, err := exec.LookPath("goworker")
	if err != nil {
		return "", errors.New("the goworker binary was not found next to the app or on PATH")
	}
	return path, nil
}

func (l Launcher) logPath() string { return filepath.Join(l.stateDir, "logs", "daemon.log") }

// start runs the daemon in its own process group so it outlives the app.
func (l Launcher) start(bin string) error {
	if err := os.MkdirAll(filepath.Join(l.stateDir, "logs"), 0o700); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	log, err := os.OpenFile(l.logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log: %w", err)
	}
	defer log.Close()
	cmd := exec.Command(bin, "--state-dir", l.stateDir, "serve")
	if path := loginPath(os.Getenv("SHELL"), shellTimeout); path != "" {
		// An empty PATH entry would mean the current directory.
		if own := os.Getenv("PATH"); own != "" {
			path += string(os.PathListSeparator) + own
		}
		cmd.Env = append(os.Environ(), "PATH="+path)
	}
	cmd.Stdin = nil // /dev/null
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", bin, err)
	}
	go func() { _ = cmd.Wait() }() // reap the child if it exits while the app runs
	return nil
}

// loginPath returns the PATH the user has in a terminal, or "" when shell does
// not report one within timeout. An app opened from Finder or the Dock gets a
// short PATH without the directories where agent CLIs are usually installed.
func loginPath(shell string, timeout time.Duration) string {
	if !filepath.IsAbs(shell) {
		return ""
	}
	const marker = "goworker-path:"
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Installers extend PATH in login and in interactive startup files, which
	// may print text of their own.
	cmd := exec.CommandContext(ctx, shell, "-l", "-i", "-c", `printf '\n`+marker+`%s\n' "$PATH"`)
	// Its own session keeps an interactive shell away from the app's terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(out)) {
		if path, ok := strings.CutPrefix(line, marker); ok {
			return strings.TrimSpace(path)
		}
	}
	return ""
}

// StartupHint explains how to recover when the daemon could not be started, or
// how to reach a remote one again.
func (l Launcher) StartupHint(err error) string {
	if l.Remote() {
		return "It runs on another machine. Open the SSH tunnel to it again; the window reconnects by itself."
	}
	return fmt.Sprintf("The app could not start it (%v). Run this in a terminal: %s", err, l.manualCommand())
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
