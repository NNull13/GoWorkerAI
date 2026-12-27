package client

import (
	"path/filepath"
	"testing"
)

func TestDefaultStateDirHonorsEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(StateDirEnv, dir)
	got, err := DefaultStateDir()
	if err != nil || got != dir {
		t.Fatalf("DefaultStateDir() = %q, %v; want %q", got, err, dir)
	}
}

func TestDefaultStateDirMakesRelativePathsAbsolute(t *testing.T) {
	t.Setenv(StateDirEnv, "rel/state")
	got, err := DefaultStateDir()
	if err != nil || !filepath.IsAbs(got) {
		t.Fatalf("DefaultStateDir() = %q, %v; want an absolute path", got, err)
	}
}

func TestDefaultStateDirFallsBackToConfigDir(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv(StateDirEnv, "")
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", cfg)
	got, err := DefaultStateDir()
	if err != nil || filepath.Base(got) != "goworker" || !filepath.IsAbs(got) {
		t.Fatalf("DefaultStateDir() = %q, %v", got, err)
	}
}

func TestSocketPath(t *testing.T) {
	if got := SocketPath("/s"); got != "/s/hub.sock" {
		t.Fatalf("SocketPath = %q", got)
	}
}

func TestOperatorTokenPath(t *testing.T) {
	if got := OperatorTokenPath("/s"); got != "/s/operator.token" {
		t.Fatalf("OperatorTokenPath = %q", got)
	}
}
