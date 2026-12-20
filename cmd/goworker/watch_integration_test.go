package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestWatchPrintsFakeAgentEventsAndExits(t *testing.T) {
	d := startDaemonTest(t)
	d.publish(t, "none", "demo", "Implement the request.")
	task := d.submit(t, "watch", "fake output")
	d.awaitTask(t, task.ID, client.TaskAwaitingApproval)
	pending := d.pendingApproval(t, task.ID)
	d.call(t, http.MethodPost, "/approvals/"+pending.ID,
		client.DecideApprovalRequest{Approve: true, Hash: pending.Hash}, http.StatusOK, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	output := captureStdout(t, func() {
		if err := run(ctx, []string{"--state-dir", d.state, "watch", task.ID}); err != nil {
			t.Fatal(err)
		}
	})
	scanner := bufio.NewScanner(strings.NewReader(output))
	var previous int64
	var last string
	var sawMessage, sawUsage bool
	for scanner.Scan() {
		var event client.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatalf("watch line %q: %v", scanner.Text(), err)
		}
		if event.Seq <= previous || event.TaskID == nil || *event.TaskID != task.ID {
			t.Fatalf("unexpected event after %d: %+v", previous, event)
		}
		previous, last = event.Seq, event.Kind
		sawMessage = sawMessage || event.Kind == "agent_message" && strings.Contains(string(event.Data), "fake: ok")
		sawUsage = sawUsage || event.Kind == "agent_usage"
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if !sawMessage || !sawUsage || last != "succeeded" {
		t.Fatalf("missing agent output or terminal status in watch transcript:\n%s", output)
	}
}
