package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/daemon"
)

// startDaemon serves a daemon on a short state path and returns a client.
func startDaemon(t *testing.T) (context.Context, *client.Client) {
	t.Helper()
	state, err := os.MkdirTemp("/tmp", "gws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- daemon.Serve(ctx, daemonDeps(state)) }()
	t.Cleanup(func() { cancel(); <-done })
	c := client.New(daemon.SocketPath(state))
	t.Cleanup(c.CloseIdleConnections)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(daemon.SocketPath(state)); err == nil {
			return ctx, c
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
