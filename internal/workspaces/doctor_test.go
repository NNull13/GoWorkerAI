//go:build linux || darwin

package workspaces

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
)

func TestDoctorProject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	nested := filepath.Join(repo, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, path, want string
		deny             uint32
	}{
		{"missing", filepath.Join(root, "missing"), "folder does not exist", 0},
		{"file", file, "not a folder", 0},
		{"not git", root, "not a readable Git working tree", 0},
		{"inside parent repository", nested, "not a readable Git working tree", 0},
		{"unreadable", repo, "cannot read folder", unix.R_OK},
		{"unwritable", repo, "cannot write to folder", unix.W_OK},
		{"ready", repo, "ok", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			access := func(_ string, mode uint32) error {
				if mode&tt.deny != 0 {
					return os.ErrPermission
				}
				return nil
			}
			status, ok := doctorProject(t.Context(), tt.path, access)
			if !strings.Contains(status, tt.want) || ok != (tt.want == "ok") {
				t.Fatalf("diagnostic = %q, %t, want %q", status, ok, tt.want)
			}
		})
	}
}

func TestDoctorProjectStopsGitAndCanCheckAgain(t *testing.T) {
	root := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(git, "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	bin := t.TempDir()
	clitest.Write(t, filepath.Join(bin, "git"), "exec /bin/sleep 60")
	t.Setenv("PATH", bin)
	status, ok := doctorProject(t.Context(), root, effectiveAccess)
	if ok || !strings.Contains(status, "Git check timed out") {
		t.Fatalf("slow Git diagnostic = %q, %t", status, ok)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	status, ok = doctorProject(ctx, root, effectiveAccess)
	if ok || !strings.Contains(status, "canceled") {
		t.Fatalf("canceled diagnostic = %q, %t", status, ok)
	}

	t.Setenv("PATH", filepath.Dir(git))
	t.Setenv("GIT_DIR", filepath.Join(root, "missing"))
	status, ok = doctorProject(t.Context(), root, effectiveAccess)
	if !ok || status != "ok" {
		t.Fatalf("diagnostic after restart = %q, %t", status, ok)
	}
}
