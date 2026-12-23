package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/service"
)

// fakeDaemon answers like a daemon that is up until Shutdown, then for
// hubCallsAfterStop more requests, then like a daemon that is gone.
type fakeDaemon struct {
	active            []string
	downAtStart       bool
	stays             bool // never goes away after Shutdown
	shutdownErr       error
	hubCallsAfterStop int

	shutdowns int
}

func (d *fakeDaemon) Hub(context.Context) (client.HubStatus, error) {
	gone := &client.TransportError{Err: &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ENOENT)}}
	switch {
	case d.downAtStart:
		return client.HubStatus{}, gone
	case d.shutdowns == 0 || d.stays:
		return client.HubStatus{ActiveTasks: d.active}, nil
	case d.hubCallsAfterStop > 0:
		d.hubCallsAfterStop--
		return client.HubStatus{}, nil
	}
	return client.HubStatus{}, gone
}

func (d *fakeDaemon) Shutdown(context.Context) (client.Acceptance, error) {
	if d.shutdownErr != nil {
		// A daemon that answers no more is gone when the next question comes.
		if daemonGone(d.shutdownErr) {
			d.shutdowns++
		}
		return client.Acceptance{}, d.shutdownErr
	}
	d.shutdowns++
	return client.Acceptance{Accepted: true}, nil
}

// serviceManager is a user service manager whose unit file exists (or not) and
// whose systemctl says state.
func serviceManager(t *testing.T, installed bool, state string) func() (service.Manager, error) {
	t.Helper()
	home := t.TempDir()
	if installed {
		unitDir := home + "/.config/systemd/user"
		if err := os.MkdirAll(unitDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unitDir+"/goworker.service", nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return func() (service.Manager, error) {
		return service.Manager{GOOS: "linux", Home: home, Run: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(state + "\n"), nil
		}}, nil
	}
}

func TestStop(t *testing.T) {
	stopTimeout, stopPoll = 200*time.Millisecond, time.Millisecond
	t.Cleanup(func() { stopTimeout, stopPoll = 30*time.Second, 100*time.Millisecond })
	const startedByService = "the service starts it again at the next login; goworker service uninstall removes it"
	tests := []struct {
		name         string
		args         []string
		daemon       fakeDaemon
		manager      func() (service.Manager, error)
		wantShutdown int
		wantStatus   int
		wantOut      []string // each must be in the output
		wantNotOut   string
	}{
		{"idle", nil, fakeDaemon{hubCallsAfterStop: 2}, serviceManager(t, false, "inactive"),
			1, 0, []string{"the daemon stopped"}, "service"},
		{"running tasks without force", nil, fakeDaemon{active: []string{"t_0001", "t_0002"}}, serviceManager(t, false, "inactive"),
			0, 4, []string{"2 tasks", "t_0001, t_0002", "stop --force", "repeats the step", "nothing was stopped"}, ""},
		{"running tasks with force", []string{"--force"}, fakeDaemon{active: []string{"t_0001"}}, serviceManager(t, false, "inactive"),
			1, 0, []string{"the daemon stopped", "stopped halfway: t_0001", "goes on by itself"}, "service"},
		{"no daemon", nil, fakeDaemon{downAtStart: true}, serviceManager(t, true, "active"),
			0, 0, []string{"the daemon is not running"}, "stopped"},
		{"under the service", nil, fakeDaemon{}, serviceManager(t, true, "active"),
			1, 0, []string{"the daemon stopped", startedByService}, ""},
		{"service installed but not running", nil, fakeDaemon{}, serviceManager(t, true, "inactive"),
			1, 0, []string{"the daemon stopped"}, "service"},
		{"daemon that does not go away", nil, fakeDaemon{stays: true}, serviceManager(t, false, "inactive"),
			1, 1, []string{"did not stop within"}, ""},
		{"unknown flag", []string{"--now"}, fakeDaemon{}, serviceManager(t, false, "inactive"),
			0, 2, nil, ""},
		{"extra argument", []string{"--force", "x"}, fakeDaemon{}, serviceManager(t, false, "inactive"),
			0, 2, nil, ""},
		{"daemon went away before the request", nil, fakeDaemon{shutdownErr: &client.TransportError{Err: &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}}, serviceManager(t, false, "inactive"),
			1, 0, []string{"the daemon stopped"}, ""},
		{"refused", nil, fakeDaemon{shutdownErr: &client.APIError{StatusCode: 403, Code: "PERSON_REQUIRED", Message: "a person must do this"}}, serviceManager(t, false, "inactive"),
			0, 6, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			err := RunStop(t.Context(), &tt.daemon, tt.args, "--state-dir /srv/gw ", t.TempDir(), &out, tt.manager)
			got := 0
			if err != nil {
				got = ExitStatus(err)
			}
			if got != tt.wantStatus {
				t.Fatalf("exit status = %d (%v), want %d", got, err, tt.wantStatus)
			}
			if tt.daemon.shutdowns != tt.wantShutdown {
				t.Fatalf("shutdown requests = %d, want %d", tt.daemon.shutdowns, tt.wantShutdown)
			}
			text := out.String()
			if err != nil {
				text += err.Error()
			}
			for _, want := range tt.wantOut {
				if !strings.Contains(text, want) {
					t.Errorf("output %q does not say %q", text, want)
				}
			}
			if tt.wantNotOut != "" && strings.Contains(text, tt.wantNotOut) {
				t.Errorf("output %q says %q", text, tt.wantNotOut)
			}
			if tt.wantStatus == 4 && !strings.Contains(text, "goworker --state-dir /srv/gw stop --force") {
				t.Errorf("output %q does not give the command for the same daemon", text)
			}
		})
	}
}

func TestStopSaysItGaveUpWaiting(t *testing.T) {
	stopTimeout, stopPoll = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { stopTimeout, stopPoll = 30*time.Second, 100*time.Millisecond })
	err := RunStop(t.Context(), &fakeDaemon{stays: true}, nil, "", t.TempDir(), &strings.Builder{}, serviceManager(t, false, "inactive"))
	if err == nil || !strings.Contains(err.Error(), "did not stop within") || errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the time limit", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = RunStop(ctx, &fakeDaemon{stays: true}, nil, "", t.TempDir(), &strings.Builder{}, serviceManager(t, false, "inactive"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error after Ctrl-C = %v, want context.Canceled", err)
	}
}

func TestCountTasks(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{0: "0 tasks", 1: "1 task", 2: "2 tasks", 11: "11 tasks"} {
		if got := countTasks(n); got != want {
			t.Errorf("countTasks(%d) = %q, want %q", n, got, want)
		}
	}
}
