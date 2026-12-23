package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/service"
)

func TestServiceUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"status", "extra"}} {
		err := RunService(t.Context(), nil, args, "", io.Discard, func() (service.Manager, error) {
			t.Fatal("usage error invoked manager constructor")
			return service.Manager{}, nil
		})
		if ExitStatus(err) != 2 {
			t.Errorf("service %q error = %v, want usage exit code", args, err)
		}
	}
}

type serviceProbe func(context.Context) (client.TaskPage, error)

func (probe serviceProbe) ListTasks(ctx context.Context, _ client.ListTasksOptions) (client.TaskPage, error) {
	return probe(ctx)
}

func TestServiceStatus(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "goworker.service"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name       string
		probeErr   error
		state      string
		err        error
		linger     string
		wantOutput string
	}{
		{"daemon answers", nil, "active", nil, "yes", "installed: yes\nrunning: yes\nreachable: yes\n"},
		{"socket unavailable", errors.New("socket unavailable"), "inactive", errors.New("exit status 3"), "", "installed: yes\nrunning: no\nreachable: no\n"},
		{"stops at logout", nil, "active", nil, "no", "installed: yes\nrunning: yes\nreachable: yes\n" +
			"note: the daemon stops when your last session ends, SSH included, and does not start at boot; to keep it running: sudo loginctl enable-linger \"$USER\"\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			probe := serviceProbe(func(ctx context.Context) (client.TaskPage, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 2*time.Second {
					t.Errorf("unexpected socket probe deadline: %v, %v", deadline, ok)
				}
				return client.TaskPage{}, tt.probeErr
			})
			err := RunService(t.Context(), probe, []string{"status"}, "", &out, func() (service.Manager, error) {
				return service.Manager{GOOS: "linux", Home: home, UID: 1000, Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
					if name == "loginctl" && slices.Equal(args, []string{"show-user", "1000", "--property=Linger", "--value"}) {
						return []byte(tt.linger + "\n"), nil
					}
					if name != "systemctl" || !slices.Equal(args, []string{"--user", "is-active", "goworker.service"}) {
						t.Fatalf("unexpected call: %s %q", name, args)
					}
					return []byte(tt.state + "\n"), tt.err
				}}, nil
			})
			if err != nil || out.String() != tt.wantOutput {
				t.Fatalf("service status = %q, %v, want %q", out.String(), err, tt.wantOutput)
			}
		})
	}
}

func TestServiceInstall(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "custom state")
	var calls []string
	makeManager := func() (service.Manager, error) {
		return service.Manager{GOOS: "linux", Home: home, Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return nil, nil
		}}, nil
	}
	startPoll = time.Millisecond
	t.Cleanup(func() { startPoll = 100 * time.Millisecond })
	probes := 0
	starting := serviceProbe(func(context.Context) (client.TaskPage, error) {
		probes++
		if probes < 3 {
			return client.TaskPage{}, errors.New("connection refused")
		}
		return client.TaskPage{}, nil
	})
	var out strings.Builder
	if err := RunService(t.Context(), starting, []string{"install"}, stateDir, &out, makeManager); err != nil {
		t.Fatal(err)
	}
	if want := "the service is installed and its daemon is running\n"; probes != 3 || out.String() != want {
		t.Errorf("install asked %d times and printed %q, want 3 and %q", probes, out.String(), want)
	}
	wantCalls := []string{"systemctl --user daemon-reload", "systemctl --user enable --now goworker.service", "loginctl show-user 0 --property=Linger --value"}
	if !slices.Equal(calls, wantCalls) {
		t.Errorf("install calls = %q, want %q", calls, wantCalls)
	}
	logDir := filepath.Join(stateDir, "logs")
	info, err := os.Stat(logDir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("log directory mode = %v", info.Mode())
	}
	unit, err := os.ReadFile(filepath.Join(home, ".config", "systemd", "user", "goworker.service"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "--state-dir \""+stateDir+"\" serve") ||
		!strings.Contains(string(unit), "StandardOutput=append:"+filepath.Join(logDir, "daemon.log")) {
		t.Errorf("unit does not point to the selected state directory and log:\n%s", unit)
	}
}

func TestServiceInstallReportsADaemonThatDoesNotStart(t *testing.T) {
	startTimeout, startPoll = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() { startTimeout, startPoll = 30*time.Second, 100*time.Millisecond })
	stateDir := t.TempDir()
	manager, _ := lingerManager(t, false, "active", "yes")
	refused := serviceProbe(func(context.Context) (client.TaskPage, error) {
		return client.TaskPage{}, errors.New("connection refused")
	})
	var out strings.Builder
	err := RunService(t.Context(), refused, []string{"install"}, stateDir, &out, func() (service.Manager, error) { return manager, nil })
	want := "the service is installed, but its daemon does not answer after 20ms; it keeps trying, and the reason is in " + filepath.Join(stateDir, "logs", "daemon.log")
	if err == nil || err.Error() != want || ExitStatus(err) != 1 || out.String() != "" {
		t.Errorf("install = %v (exit %d), printed %q, want %q", err, ExitStatus(err), out.String(), want)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitForDaemonToAnswer(ctx, refused, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled wait = %v, want context.Canceled", err)
	}
}

// lingerManager is a Linux user service manager. Its unit file exists when
// installed is true, systemctl answers state and loginctl answers linger; a
// linger of "-" makes loginctl fail. It records the commands it was asked.
func lingerManager(t *testing.T, installed bool, state, linger string) (service.Manager, *[]string) {
	t.Helper()
	home := t.TempDir()
	if installed {
		dir := filepath.Join(home, ".config", "systemd", "user")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "goworker.service"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := &[]string{}
	return service.Manager{GOOS: "linux", Home: home, UID: 1000, Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, name)
		switch name {
		case "systemctl":
			if state == "active" {
				return []byte("active\n"), nil
			}
			return []byte(state + "\n"), errors.New("exit status 3")
		case "loginctl":
			if linger == "-" {
				return nil, errors.New("loginctl: command not found")
			}
			return []byte(linger + "\n"), nil
		}
		t.Errorf("unexpected command %s %q", name, args)
		return nil, nil
	}}, calls
}

func TestPrintServiceStatus(t *testing.T) {
	const note = "note: the daemon stops when your last session ends, SSH included, and does not start at boot; to keep it running: sudo loginctl enable-linger \"$USER\"\n"
	tests := []struct {
		name      string
		installed bool
		state     string
		linger    string
		probeErr  error
		want      string
		wantCalls []string
	}{
		{"not installed", false, "inactive", "no", nil, "installed: no\nrunning: no\nreachable: yes\n", []string{"systemctl"}},
		{"not installed and no daemon", false, "inactive", "no", errors.New("down"), "installed: no\nrunning: no\nreachable: no\n", []string{"systemctl"}},
		{"installed, running, kept after logout", true, "active", "yes", nil, "installed: yes\nrunning: yes\nreachable: yes\n", []string{"systemctl", "loginctl"}},
		{"installed, stops at logout", true, "active", "no", nil, "installed: yes\nrunning: yes\nreachable: yes\n" + note, []string{"systemctl", "loginctl"}},
		{"installed, stopped, stops at logout", true, "inactive", "no", errors.New("down"), "installed: yes\nrunning: no\nreachable: no\n" + note, []string{"systemctl", "loginctl"}},
		{"installed, linger unknown", true, "active", "-", nil, "installed: yes\nrunning: yes\nreachable: yes\n", []string{"systemctl", "loginctl"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager, calls := lingerManager(t, tt.installed, tt.state, tt.linger)
			var out strings.Builder
			probe := serviceProbe(func(context.Context) (client.TaskPage, error) { return client.TaskPage{}, tt.probeErr })
			if err := printServiceStatus(t.Context(), &out, manager, probe); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("status = %q, want %q", out.String(), tt.want)
			}
			if !slices.Equal(*calls, tt.wantCalls) {
				t.Errorf("commands = %q, want %q", *calls, tt.wantCalls)
			}
		})
	}
}

func TestPrintServiceStatusErrors(t *testing.T) {
	t.Run("the service manager fails", func(t *testing.T) {
		manager, _ := lingerManager(t, true, "bus unreachable", "no")
		var out strings.Builder
		probe := serviceProbe(func(context.Context) (client.TaskPage, error) {
			t.Error("the daemon was probed after the service manager failed")
			return client.TaskPage{}, nil
		})
		if err := printServiceStatus(t.Context(), &out, manager, probe); err == nil || out.Len() != 0 {
			t.Errorf("err = %v, output = %q, want an error and no output", err, out.String())
		}
	})
	t.Run("cancelled while probing", func(t *testing.T) {
		manager, _ := lingerManager(t, true, "active", "no")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		probe := serviceProbe(func(context.Context) (client.TaskPage, error) {
			cancel()
			return client.TaskPage{}, context.Canceled
		})
		var out strings.Builder
		if err := printServiceStatus(ctx, &out, manager, probe); !errors.Is(err, context.Canceled) || out.Len() != 0 {
			t.Errorf("err = %v, output = %q, want context.Canceled and no output", err, out.String())
		}
	})
}

func TestPrintLogoutNote(t *testing.T) {
	const note = "note: the daemon stops when your last session ends, SSH included, and does not start at boot; to keep it running: sudo loginctl enable-linger \"$USER\"\n"
	tests := []struct {
		name   string
		goos   string
		linger string
		want   string
	}{
		{"linux, session-bound", "linux", "no", note},
		{"linux, lingering", "linux", "yes", ""},
		{"linux, unknown", "linux", "-", ""},
		{"macOS", "darwin", "no", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager, calls := lingerManager(t, true, "active", tt.linger)
			manager.GOOS = tt.goos
			var out strings.Builder
			if err := printLogoutNote(t.Context(), &out, manager); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("note = %q, want %q", out.String(), tt.want)
			}
			if tt.goos != "linux" && len(*calls) != 0 {
				t.Errorf("asked %q on %s", *calls, tt.goos)
			}
		})
	}
}
