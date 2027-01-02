//go:build unix

package daemon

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

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/client/guide"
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

var errNoBinary = errors.New("the goworker binary was not found next to the app or on PATH")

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
	if passing(bin, os.Getenv("APPDIR")) {
		if bin, err = l.keep(bin); err != nil {
			return err
		}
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
		return "", errNoBinary
	}
	return path, nil
}

// Install says where the goworker command and the state directory are, for an
// agent that uses them from a terminal. It names no program when there is none,
// or when the only one goes away with the window.
func (l Launcher) Install() guide.Install {
	program, err := l.find()
	if err == nil && passing(program, os.Getenv("APPDIR")) {
		program, err = exec.LookPath(filepath.Join(l.stateDir, "bin", "goworker"))
	}
	if err != nil {
		program = ""
	}
	return guide.Install{Program: program, StateDir: l.stateDir}
}

// passing reports whether the file at path goes away when the app closes or the
// computer restarts: it is inside a mounted AppImage, whose root is appDir, on a
// macOS disk image, or where macOS runs an app that nobody moved from Downloads.
func passing(path, appDir string) bool {
	return inside(path, appDir) || strings.HasPrefix(path, "/Volumes/") || strings.Contains(path, "/AppTranslocation/")
}

// inside reports whether path is dir or under it. Nothing is inside "".
func inside(path, dir string) bool {
	return dir != "" && (path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/"))
}

// keep copies the daemon at bin into the state directory, where it stays after
// the app closes, and returns the copy.
func (l Launcher) keep(bin string) (string, error) {
	dir := filepath.Join(l.stateDir, "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create the directory of the daemon: %w", err)
	}
	from, err := os.Open(bin)
	if err != nil {
		return "", fmt.Errorf("read the daemon of the app: %w", err)
	}
	defer from.Close()
	// A rename replaces the copy of an earlier version even while it runs.
	to, err := os.CreateTemp(dir, ".goworker-*")
	if err != nil {
		return "", fmt.Errorf("copy the daemon: %w", err)
	}
	defer os.Remove(to.Name())
	_, err = io.Copy(to, from)
	if err = errors.Join(err, to.Chmod(0o700), to.Close()); err != nil {
		return "", fmt.Errorf("copy the daemon: %w", err)
	}
	kept := filepath.Join(dir, "goworker")
	if err := os.Rename(to.Name(), kept); err != nil {
		return "", fmt.Errorf("copy the daemon: %w", err)
	}
	return kept, nil
}

// withoutImage returns env without what an AppImage mounted at appDir put there
// for its window: paths inside the image, and the variables of its runtime.
func withoutImage(env []string, appDir string) []string {
	if appDir == "" {
		return env
	}
	var kept []string
	for _, variable := range env {
		name, value, _ := strings.Cut(variable, "=")
		if slices.Contains([]string{"APPDIR", "APPIMAGE", "ARGV0", "OWD"}, name) {
			continue
		}
		paths := filepath.SplitList(value)
		outside := slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return inside(path, appDir) })
		if len(outside) == len(paths) {
			kept = append(kept, variable)
		} else if len(outside) > 0 {
			kept = append(kept, name+"="+strings.Join(outside, string(os.PathListSeparator)))
		}
	}
	return kept
}

// daemonPath returns the PATH for the daemon: the one of a terminal, then the
// one of the app, and last the directory where the installers of the agent CLIs
// put them, which a login adds to PATH only once it exists.
func daemonPath() string {
	paths := filepath.SplitList(loginPath(os.Getenv("SHELL"), shellTimeout))
	paths = append(paths, filepath.SplitList(os.Getenv("PATH"))...)
	if home, err := os.UserHomeDir(); err == nil {
		if local := filepath.Join(home, ".local", "bin"); !slices.Contains(paths, local) {
			paths = append(paths, local)
		}
	}
	// An empty entry would mean the current directory.
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == "" })
	return strings.Join(paths, string(os.PathListSeparator))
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
	appDir := os.Getenv("APPDIR")
	cmd.Env = append(withoutImage(os.Environ(), appDir), "PATH="+daemonPath())
	if appDir != "" {
		cmd.Dir = l.stateDir // an AppImage runs inside its image, which goes away with it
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

// Outage says why the daemon cannot be reached and how to recover. The window
// shows Code in the person's language; Message is the same in English, for logs.
type Outage struct {
	Code    string
	Message string
	// Command starts the daemon by hand. It is empty for a remote one.
	Command string
	// Log is the daemon's log when the app started it and it did not answer.
	Log string
}

// Outage describes the outage that err, the result of Ensure, left behind, or
// the one to report if a daemon that answers now stops later.
func (l Launcher) Outage(err error) Outage {
	switch {
	case l.Remote():
		return Outage{Code: "DAEMON_REMOTE", Message: "the daemon runs on another machine and does not answer; open the SSH tunnel to it again"}
	case errors.Is(err, errNoBinary):
		return Outage{Code: "DAEMON_NOT_FOUND", Message: err.Error(), Command: l.manualCommand()}
	case err != nil:
		return Outage{Code: "DAEMON_START_FAILED", Message: fmt.Sprintf("the app could not start the daemon: %v", err), Command: l.manualCommand(), Log: l.logPath()}
	default:
		return Outage{Code: "DAEMON_UNAVAILABLE", Message: "cannot reach the daemon", Command: l.manualCommand()}
	}
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
