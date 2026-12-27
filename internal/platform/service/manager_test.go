package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type commandReply struct {
	call, output string
	err          error
}

func testManager(t *testing.T, goos string) (Manager, func(...commandReply)) {
	t.Helper()
	var replies []commandReply
	setReplies := func(next ...commandReply) {
		t.Helper()
		if len(replies) != 0 {
			t.Fatalf("missing calls: %+v", replies)
		}
		replies = next
	}
	t.Cleanup(func() {
		if len(replies) != 0 {
			t.Errorf("missing calls: %+v", replies)
		}
	})
	return Manager{Home: t.TempDir(), UID: 501, GOOS: goos,
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			t.Helper()
			call := strings.Join(slices.Concat([]string{name}, args), " ")
			if len(replies) == 0 || replies[0].call != call {
				t.Fatalf("unexpected call %q, pending replies: %+v", call, replies)
			}
			reply := replies[0]
			replies = replies[1:]
			return []byte(reply.output), reply.err
		},
	}, setReplies
}

func TestManagerLaunchd(t *testing.T) {
	unloadPoll = time.Millisecond
	t.Cleanup(func() { unloadPoll = 100 * time.Millisecond })
	ctx := t.Context()
	m, expect := testManager(t, "darwin")
	path := filepath.Join(m.Home, "Library", "LaunchAgents", Label+".plist")
	target := "gui/501/" + Label
	printJob := "launchctl print " + target
	bootout := "launchctl bootout " + target
	bootstrap := "launchctl bootstrap gui/501 " + path
	exit := errors.New("exit status 3")
	missing := commandReply{printJob, "Could not find service", exit}

	expect(missing)
	checkStatus(t, m, path, false, false)

	u := exampleUnit()
	expect(missing, commandReply{call: bootstrap})
	if err := m.Install(ctx, u); err != nil {
		t.Fatal(err)
	}
	checkUnitFile(t, path)

	expect(commandReply{printJob, "\tstate = running\n", nil})
	checkStatus(t, m, path, true, true)

	u.StateDir += "-updated"
	expect(commandReply{printJob, "\tstate = waiting\n", nil},
		commandReply{call: bootout}, commandReply{printJob, "\tstate = running\n", nil}, missing, // still stopping
		commandReply{call: bootstrap})
	if err := m.Install(ctx, u); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), u.StateDir) {
		t.Fatalf("updated plist was not installed: %s, %v", data, err)
	}

	expect(commandReply{printJob, "\tstate = not running\n", nil})
	checkStatus(t, m, path, true, false)

	expect(commandReply{bootout, "Boot-out failed: 5: Input/output error", exit}, missing)
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	expect(missing)
	checkStatus(t, m, path, false, false)
}

// A daemon that does not stop must not be loaded again, nor its plist removed.
func TestManagerLaunchdWaitsForTheDaemonToStop(t *testing.T) {
	unloadTimeout, unloadPoll = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() { unloadTimeout, unloadPoll = 40*time.Second, 100*time.Millisecond })
	m := Manager{Home: t.TempDir(), UID: 501, GOOS: "darwin", Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if args[0] == "bootstrap" {
			t.Error("loaded the job while the old daemon was stopping")
		}
		return []byte("\tstate = running\n"), nil
	}}
	const want = "the daemon did not stop within 20ms"
	if err := m.Install(t.Context(), exampleUnit()); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Install = %v, want %q", err, want)
	}
	if err := m.Uninstall(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Uninstall = %v, want %q", err, want)
	}
	checkStatus(t, m, filepath.Join(m.Home, "Library", "LaunchAgents", Label+".plist"), true, true)
}

// Without a Path the service gets the one of the installing process, where the
// agent CLIs are.
func TestManagerInstallKeepsThePath(t *testing.T) {
	t.Setenv("PATH", "/home/user/tools:/usr/bin")
	m, expect := testManager(t, "linux")
	expect(commandReply{call: "systemctl --user daemon-reload"},
		commandReply{call: "systemctl --user enable --now " + systemdUnit})
	u := exampleUnit()
	u.Path = ""
	if err := m.Install(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(m.Home, ".config", "systemd", "user", systemdUnit))
	if err != nil {
		t.Fatal(err)
	}
	if want := `Environment="PATH=/home/user/tools:/usr/bin"` + "\n"; !strings.Contains(string(unit), want) {
		t.Errorf("expected %s in definition:\n%s", want, unit)
	}
}

func TestManagerSystemd(t *testing.T) {
	ctx := t.Context()
	m, expect := testManager(t, "linux")
	path := filepath.Join(m.Home, ".config", "systemd", "user", systemdUnit)
	isActive := "systemctl --user is-active " + systemdUnit
	disable := "systemctl --user disable --now " + systemdUnit
	reload := commandReply{call: "systemctl --user daemon-reload"}
	exit := errors.New("exit status 3")

	expect(commandReply{isActive, "inactive\n", exit})
	checkStatus(t, m, path, false, false)

	for _, start := range [][]string{{"enable --now "}, {"enable ", "restart "}} {
		calls := []commandReply{reload}
		for _, action := range start {
			calls = append(calls, commandReply{call: "systemctl --user " + action + systemdUnit})
		}
		expect(calls...)
		if err := m.Install(ctx, exampleUnit()); err != nil {
			t.Fatal(err)
		}
		checkUnitFile(t, path)
	}

	expect(commandReply{isActive, "active\n", nil})
	checkStatus(t, m, path, true, true)
	expect(commandReply{isActive, "inactive\n", exit})
	checkStatus(t, m, path, true, false)

	expect(commandReply{call: disable}, reload)
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}

	expect(commandReply{disable, "Failed to disable unit: Unit " + systemdUnit + " does not exist", exit}, reload)
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	expect(commandReply{isActive, "inactive\n", exit})
	checkStatus(t, m, path, false, false)
}

func TestManagerFailures(t *testing.T) {
	ctx := t.Context()
	m, expect := testManager(t, "linux")
	exit := errors.New("exit status 1")
	expect(commandReply{"systemctl --user daemon-reload", "bus unavailable", exit})
	if err := m.Install(ctx, exampleUnit()); !errors.Is(err, exit) || !strings.Contains(err.Error(), "bus unavailable") {
		t.Fatalf("Install error = %v", err)
	}

	expect(commandReply{"systemctl --user disable --now " + systemdUnit, "bus unavailable", exit})
	if err := m.Uninstall(ctx); !errors.Is(err, exit) {
		t.Fatalf("Uninstall error = %v", err)
	}
	expect(commandReply{"systemctl --user is-active " + systemdUnit, "bus unavailable", exit})
	if status, err := m.Status(ctx); !errors.Is(err, exit) || !status.Installed || status.Running {
		t.Fatalf("Status = %+v, %v", status, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := m.Uninstall(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Uninstall with canceled context = %v", err)
	}
}

func TestManagerUnsupported(t *testing.T) {
	m := Manager{GOOS: "plan9"}
	if err := m.Install(t.Context(), exampleUnit()); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Install error = %v", err)
	}
	if err := m.Uninstall(t.Context()); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Uninstall error = %v", err)
	}
	if _, err := m.Status(t.Context()); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Status error = %v", err)
	}
}

func checkStatus(t *testing.T, m Manager, path string, installed, running bool) {
	t.Helper()
	got, err := m.Status(t.Context())
	if want := (Status{Installed: installed, Running: running, Path: path}); err != nil || got != want {
		t.Fatalf("Status = %+v, %v, want %+v", got, err, want)
	}
}

func checkUnitFile(t *testing.T, path string) {
	t.Helper()
	for name, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("%s mode = %o, want %o", name, got, mode)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Errorf("definition directory entries = %v, %v", entries, err)
	}
}
