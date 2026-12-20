package tasks_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestStateWireFormat(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	t.Run("queued task", func(t *testing.T) {
		task := tasks.Task{
			ID: "t_0001", Seq: 1, Revision: "revision", Workflow: "test",
			Project: "project", Inputs: json.RawMessage(`{"limit":10}`), Status: tasks.Queued,
		}
		assertJSONRoundTrip(t, task, `{"id":"t_0001","seq":1,"revision":"revision","workflow":"test","project":"project","inputs":{"limit":10},"status":"queued","step":0,"deduplicated":false}`)
	})
	t.Run("cancelling task", func(t *testing.T) {
		task := tasks.Task{
			ID: "t_0002", Seq: 2, Revision: "revision", Workflow: "test",
			Project: "project", Inputs: json.RawMessage(`{}`), Status: tasks.Cancelling,
			Step: 1, AttemptID: "attempt", Reason: "requested", Deduplicated: true,
		}
		assertJSONRoundTrip(t, task, `{"id":"t_0002","seq":2,"revision":"revision","workflow":"test","project":"project","inputs":{},"status":"cancelling","step":1,"attempt_id":"attempt","reason":"requested","deduplicated":true}`)
	})
	t.Run("approval", func(t *testing.T) {
		approval := tasks.Approval{
			ID: "ap_0001", TaskID: "t_0001", AttemptID: "attempt", Step: 1,
			Hash: "subject-hash", Subject: json.RawMessage(`{"step":1}`),
			State: "pending", Expires: now,
		}
		assertJSONRoundTrip(t, approval, `{"id":"ap_0001","task_id":"t_0001","attempt_id":"attempt","step":1,"hash":"subject-hash","subject":{"step":1},"state":"pending","expires":"2026-12-19T12:30:00Z"}`)
	})
	t.Run("revision", func(t *testing.T) {
		revision := tasks.Revision{ID: "revision", Data: []byte("{}")}
		assertJSONRoundTrip(t, revision, `{"id":"revision","data":"e30="}`)
	})
	t.Run("event", func(t *testing.T) {
		event := tasks.Event{Seq: 7, Kind: "cancelled", Step: 1, Data: json.RawMessage(`{"reason":"requested"}`), At: now}
		assertJSONRoundTrip(t, event, `{"seq":7,"kind":"cancelled","step":1,"data":{"reason":"requested"},"at":"2026-12-19T12:30:00Z"}`)
	})
}

func assertJSONRoundTrip[T any](t *testing.T, value T, wire string) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != wire {
		t.Fatalf("encoded %s, want %s", encoded, wire)
	}
	var decoded T
	if err := json.Unmarshal([]byte(wire), &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, value) {
		t.Fatalf("decoded %#v, want %#v", decoded, value)
	}
}

func TestStatusTransitions(t *testing.T) {
	all := []tasks.Status{
		tasks.Queued, tasks.Running, tasks.Cancelling, tasks.AwaitingApproval,
		tasks.Ready, tasks.Succeeded, tasks.Failed, tasks.Cancelled, tasks.Interrupted, "unknown",
	}
	allowed := map[[2]tasks.Status]bool{
		{tasks.Queued, tasks.Running}:             true,
		{tasks.Queued, tasks.Cancelled}:           true,
		{tasks.Running, tasks.AwaitingApproval}:   true,
		{tasks.Running, tasks.Succeeded}:          true,
		{tasks.Running, tasks.Failed}:             true,
		{tasks.Running, tasks.Cancelling}:         true,
		{tasks.Running, tasks.Interrupted}:        true,
		{tasks.AwaitingApproval, tasks.Ready}:     true,
		{tasks.AwaitingApproval, tasks.Failed}:    true,
		{tasks.AwaitingApproval, tasks.Cancelled}: true,
		{tasks.Ready, tasks.Running}:              true,
		{tasks.Ready, tasks.Cancelled}:            true,
		{tasks.Cancelling, tasks.Cancelled}:       true,
		{tasks.Cancelling, tasks.Interrupted}:     true,
	}
	terminal := map[tasks.Status]bool{
		tasks.Succeeded: true, tasks.Failed: true, tasks.Cancelled: true, tasks.Interrupted: true,
	}
	for _, from := range all {
		if got, want := from.Terminal(), terminal[from]; got != want {
			t.Errorf("%s.Terminal() = %t, want %t", from, got, want)
		}
		for _, to := range all {
			if got, want := tasks.CanTransition(from, to), allowed[[2]tasks.Status{from, to}]; got != want {
				t.Errorf("CanTransition(%s, %s) = %t, want %t", from, to, got, want)
			}
		}
	}
}
