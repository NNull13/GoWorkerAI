package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const systemdUnit = "goworker.service"

// unloadTimeout is how long to wait for launchd to unload the job: it kills a
// daemon that has not stopped after 20 seconds. unloadPoll is how often to
// ask. Tests shorten both.
var (
	unloadTimeout = 40 * time.Second
	unloadPoll    = 100 * time.Millisecond
)

// Manager controls the goworker service in a user's service manager.
type Manager struct {
	Home string
	UID  int
	Run  func(ctx context.Context, name string, args ...string) ([]byte, error)
	GOOS string
}

// Status reports whether the unit file exists and the service is running.
type Status struct {
	Installed bool
	Running   bool
	Path      string
}

func (m Manager) path() (string, error) {
	var relative string
	switch m.GOOS {
	case "darwin":
		relative = filepath.Join("Library", "LaunchAgents", Label+".plist")
	case "linux":
		relative = filepath.Join(".config", "systemd", "user", systemdUnit)
	default:
		return "", errors.ErrUnsupported
	}
	if !filepath.IsAbs(m.Home) || !validText(m.Home) {
		return "", fmt.Errorf("service home must be an absolute path without control characters: %q", m.Home)
	}
	if m.Run == nil {
		return "", errors.New("service command runner is required")
	}
	return filepath.Join(m.Home, relative), nil
}

func (m Manager) domain() string { return fmt.Sprintf("gui/%d", m.UID) }
func (m Manager) target() string { return m.domain() + "/" + Label }

// Install writes the service definition, enables it in the user session, and
// starts it, or restarts it with the new definition and executable. Without a
// Path in u the service gets the one of this process.
func (m Manager) Install(ctx context.Context, u Unit) error {
	path, err := m.path()
	if err != nil {
		return err
	}
	if u.Label != Label {
		return fmt.Errorf("service label must be %q", Label)
	}
	if u.Path == "" {
		u.Path = os.Getenv("PATH")
	}
	var data []byte
	if m.GOOS == "darwin" {
		data, err = Launchd(u)
	} else {
		data, err = Systemd(u)
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, statErr := os.Stat(path)
	if err := writeUnit(path, data); err != nil {
		return fmt.Errorf("write service definition: %w", err)
	}

	if m.GOOS == "darwin" {
		_, loaded, err := m.launchdState(ctx)
		if err != nil {
			return err
		}
		if loaded {
			if err := m.bootout(ctx); err != nil {
				return err
			}
		}
		_, err = m.command(ctx, "launchctl", "bootstrap", m.domain(), path)
		return err
	}
	if _, err := m.command(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) {
		_, err = m.command(ctx, "systemctl", "--user", "enable", "--now", systemdUnit)
		return err
	}
	// Enabling leaves a running daemon on its old binary and definition. A
	// restart also starts a stopped one.
	if _, err := m.command(ctx, "systemctl", "--user", "enable", systemdUnit); err != nil {
		return err
	}
	_, err = m.command(ctx, "systemctl", "--user", "restart", systemdUnit)
	return err
}

// Uninstall stops the service and removes its definition.
func (m Manager) Uninstall(ctx context.Context) error {
	path, err := m.path()
	if err != nil {
		return err
	}
	if m.GOOS == "darwin" {
		if err := m.bootout(ctx); err != nil {
			return err
		}
	} else {
		out, err := m.command(ctx, "systemctl", "--user", "disable", "--now", systemdUnit)
		if err != nil && (ctx.Err() != nil || !systemdUnitMissing(out)) {
			return err
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove service definition: %w", err)
	}
	if m.GOOS == "linux" {
		_, err := m.command(ctx, "systemctl", "--user", "daemon-reload")
		return err
	}
	return nil
}

// Status checks the service definition and queries the user service manager.
func (m Manager) Status(ctx context.Context) (Status, error) {
	path, err := m.path()
	if err != nil {
		return Status{}, err
	}
	status := Status{Path: path}
	_, err = os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return status, fmt.Errorf("check service definition: %w", err)
	}
	status.Installed = err == nil
	if m.GOOS == "darwin" {
		status.Running, _, err = m.launchdState(ctx)
		return status, err
	}
	out, err := m.command(ctx, "systemctl", "--user", "is-active", systemdUnit)
	if err != nil && ctx.Err() == nil {
		switch strings.TrimSpace(string(out)) {
		case "inactive", "failed", "unknown", "activating", "deactivating", "maintenance":
			err = nil
		}
	}
	status.Running = err == nil && strings.TrimSpace(string(out)) == "active"
	return status, err
}

// EndsAtLogout reports whether the system stops the service when the last
// session of the user ends. It is false when the system does not say.
func (m Manager) EndsAtLogout(ctx context.Context) bool {
	if m.GOOS != "linux" {
		return false
	}
	out, err := m.command(ctx, "loginctl", "show-user", strconv.Itoa(m.UID), "--property=Linger", "--value")
	return err == nil && strings.TrimSpace(string(out)) == "no"
}

func (m Manager) launchdState(ctx context.Context) (running, loaded bool, err error) {
	out, err := m.command(ctx, "launchctl", "print", m.target())
	if err != nil {
		if ctx.Err() == nil && launchdServiceMissing(out) {
			err = nil
		}
		return false, false, err
	}
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) == "state = running" {
			return true, true, nil
		}
	}
	return false, true, nil
}

// bootout unloads the job and returns when it has gone. launchctl returns while
// the daemon is still stopping, and until it ends the job cannot be loaded
// again and its state is not safe to copy.
func (m Manager) bootout(ctx context.Context) error {
	out, err := m.command(ctx, "launchctl", "bootout", m.target())
	if err != nil {
		if ctx.Err() == nil && launchdServiceMissing(out) {
			return nil
		}
		// Some launchctl versions report only an I/O error for an unloaded job.
		// Confirm absence before ignoring an ambiguous bootout failure.
		if ctx.Err() == nil && strings.Contains(string(out), "Input/output error") {
			if _, loaded, queryErr := m.launchdState(ctx); queryErr == nil && !loaded {
				return nil
			}
		}
		return err
	}
	timeout := time.After(unloadTimeout)
	for {
		if _, loaded, err := m.launchdState(ctx); err != nil || !loaded {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return fmt.Errorf("the daemon did not stop within %s; try again when it has", unloadTimeout)
		case <-time.After(unloadPoll):
		}
	}
}

func launchdServiceMissing(out []byte) bool {
	message := strings.ToLower(string(out))
	return strings.Contains(message, "could not find service") ||
		strings.Contains(message, "no such process") || strings.Contains(message, "not loaded")
}

func systemdUnitMissing(out []byte) bool {
	message := strings.ToLower(string(out))
	return strings.Contains(message, systemdUnit+" does not exist") ||
		strings.Contains(message, systemdUnit+" not loaded") ||
		strings.Contains(message, systemdUnit+" not found")
}

func (m Manager) command(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := m.Run(ctx, name, args...)
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if err != nil {
		return out, fmt.Errorf("%s %s: %w (%s)", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func writeUnit(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".goworker-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
