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
	if err := RunService(t.Context(), nil, []string{"install"}, stateDir, io.Discard, makeManager); err != nil {
		t.Fatal(err)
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
