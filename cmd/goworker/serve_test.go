package main

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestServeRequiresDependencies(t *testing.T) {
	deps := daemonDeps(t.TempDir())
	deps.NewAgent = nil
	if err := serve(t.Context(), deps); err == nil {
		t.Fatal("serve accepted missing dependencies")
	}
}

func TestServeOwnsPrivateSocket(t *testing.T) {
	d := startDaemonTest(t)
	for path, mode := range map[string]os.FileMode{
		d.state:                               0o700,
		client.SocketPath(d.state):            0o600,
		filepath.Join(d.state, "daemon.lock"): 0o600,
	} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s permissions = %v, want %v", filepath.Base(path), info.Mode().Perm(), mode)
		}
	}
	err := serve(t.Context(), daemonDeps(d.state))
	if err == nil || !strings.Contains(err.Error(), "state directory is already owned by a daemon:") {
		t.Fatalf("second serve = %v, want lock failure", err)
	}
	d.call(t, http.MethodGet, "/tasks", nil, http.StatusOK, nil)

	d.stop()
	socket := client.SocketPath(d.state)
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket after shutdown = %v, want it removed", err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	d.start(t)
	d.call(t, http.MethodGet, "/tasks", nil, http.StatusOK, nil)
}
