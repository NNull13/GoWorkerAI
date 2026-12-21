package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/cli"
)

func TestWatchTerminalExitCodes(t *testing.T) {
	for status, want := range map[client.TaskStatus]int{
		client.TaskSucceeded:   0,
		client.TaskFailed:      10,
		client.TaskCancelled:   11,
		client.TaskInterrupted: 12,
	} {
		err := cli.WatchResult(client.Task{Status: status, Reason: "test reason"})
		got := 0
		if err != nil {
			got = cli.ExitStatus(err)
		}
		if got != want {
			t.Errorf("%s exit code = %d, want %d", status, got, want)
		}
		if err != nil && err.Error() != "test reason" {
			t.Errorf("%s error = %v", status, err)
		}
	}
}

// TestWatchPrintsContinuationEvents serves a feed from a stand-in daemon: the
// fake adapter always reports done, so it cannot produce a continuation.
func TestWatchPrintsContinuationEvents(t *testing.T) {
	state, err := os.MkdirTemp("/tmp", "gw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	listener, err := net.Listen("unix", client.SocketPath(state))
	if err != nil {
		t.Skipf("cannot listen on a Unix socket: %v", err)
	}
	id := "t_0001"
	data := `{"step":"implement","profile":"dev","provider":"fake","ordinal":1,"fix_attempt":0,"previous_log":"artifacts/t_0001/implement.log"}`
	mux := http.NewServeMux()
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(client.EventsPage{Next: 2, Events: []client.Event{
			{Seq: 1, TaskID: &id, Kind: "step_continued", Step: 0, Data: json.RawMessage(data)},
			{Seq: 2, TaskID: &id, Kind: "failed", Step: 0, Data: json.RawMessage(`{}`)},
		}})
	})
	mux.HandleFunc("/tasks/"+id, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(client.Task{ID: id, Status: client.TaskFailed, Reason: "continuation_limit_reached: step implement"})
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var runErr error
	output := captureStdout(t, func() { runErr = run(ctx, []string{"--state-dir", state, "watch", id}) })
	if cli.ExitStatus(runErr) != 10 {
		t.Fatalf("watch error = %v", runErr)
	}
	first, _, _ := strings.Cut(output, "\n")
	var event client.Event
	if err := json.Unmarshal([]byte(first), &event); err != nil || event.Kind != "step_continued" || string(event.Data) != data {
		t.Fatalf("first watch line = %q (%v)", first, err)
	}
}
