package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// startDaemon serves a daemon on a short state path and returns a client.
func startDaemon(t *testing.T) (context.Context, *client.Client) {
	t.Helper()
	c, _ := serveTestDaemon(t, func(*serveDeps) {})
	return t.Context(), c
}

// serveTestDaemon serves a daemon with the dependencies that adjust leaves, on
// a short state path, until the test ends.
func serveTestDaemon(t *testing.T, adjust func(*serveDeps)) (c *client.Client, state string) {
	t.Helper()
	state, err := os.MkdirTemp("/tmp", "gws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	deps := daemonDeps(state)
	adjust(&deps)
	go func() { done <- serve(ctx, deps) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	c = client.New(client.SocketPath(state))
	t.Cleanup(c.CloseIdleConnections)
	deadline := time.Now().Add(5 * time.Second)
	for {
		// The socket file exists a moment before the daemon listens on it.
		if conn, err := net.Dial("unix", client.SocketPath(state)); err == nil {
			_ = conn.Close()
			return c, state
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// testSignature is a well-formed request signature for tests that call the store directly.
const testSignature = "0000000000000000000000000000000000000000000000000000000000000000"

// feedStdin makes text the standard input until the test ends.
func feedStdin(t *testing.T, text string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() {
		os.Stdin = previous
		_ = stdin.Close()
	})
}
