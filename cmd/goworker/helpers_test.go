package main

import (
	"context"

	"github.com/NNull13/GoWorkerAI/client"
	"os"
	"testing"
	"time"
)

// startDaemon serves a daemon on a short state path and returns a client.

// testSignature is a well-formed request signature for tests that call the store directly.

func startDaemon(t *testing.T) (context.Context, *client.Client) {
	t.Helper()
	state, err := os.MkdirTemp("/tmp", "gws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, daemonDeps(state)) }()
	t.Cleanup(func() { cancel(); <-done })
	c := client.New(client.SocketPath(state))
	t.Cleanup(c.CloseIdleConnections)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(client.SocketPath(state)); err == nil {
			return ctx, c
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

const testSignature = "0000000000000000000000000000000000000000000000000000000000000000"
