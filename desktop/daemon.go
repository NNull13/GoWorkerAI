//go:build unix

package main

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

	"github.com/NNull13/GoWorkerAI/client"
)

const (
	probeTimeout = time.Second
	startTimeout = 5 * time.Second
	pollInterval = 100 * time.Millisecond
)

// launcher finds and starts the daemon for one state directory.
type launcher struct {
	stateDir string
	// exeDir is the directory of the app executable, searched first.
	exeDir string
	// wait bounds how long to wait for a freshly started daemon.
	wait time.Duration
}

func newLauncher(stateDir string) (launcher, error) {
	exe, err := os.Executable()
	if err != nil {
		return launcher{}, fmt.Errorf("locate app executable: %w", err)
	}
	return launcher{stateDir: stateDir, exeDir: filepath.Dir(exe), wait: startTimeout}, nil
}

// manualCommand is what the user can run to start the daemon themselves.
func (l launcher) manualCommand() string {
	return "goworker --state-dir " + shellQuote(l.stateDir) + " serve"
}

// ensure returns nil once the daemon answers on its socket, starting it when needed.
func (l launcher) ensure(ctx context.Context) error {
	api := client.New(client.SocketPath(l.stateDir))
	defer api.CloseIdleConnections()
	if reachable(ctx, api) {
		return nil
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
			if reachable(ctx, api) {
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
	_, err := api.ListTasks(ctx)
	var transport *client.TransportError
	return !errors.As(err, &transport)
}

// find looks for goworker next to the app, then on PATH.
func (l launcher) find() (string, error) {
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

func (l launcher) logPath() string { return filepath.Join(l.stateDir, "logs", "daemon.log") }

// start runs the daemon in its own process group so it outlives the app.
func (l launcher) start(bin string) error {
	if err := os.MkdirAll(filepath.Join(l.stateDir, "logs"), 0o700); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	log, err := os.OpenFile(l.logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log: %w", err)
	}
	defer log.Close()
	cmd := exec.Command(bin, "--state-dir", l.stateDir, "serve")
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

// startupHint explains how to recover when the daemon could not be started.
func (l launcher) startupHint(err error) string {
	return fmt.Sprintf("The app could not start it (%v). Run this in a terminal: %s", err, l.manualCommand())
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
