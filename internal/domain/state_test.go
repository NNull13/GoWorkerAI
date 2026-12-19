package domain_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/domain"
)

func TestStateWireFormat(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)

	t.Run("queued task", func(t *testing.T) {
		task := domain.Task{
			ID: "t_0001", Seq: 1, Revision: "revision", Workflow: "test",
			Project: "project", Inputs: json.RawMessage(`{"limit":10}`), Status: domain.Queued,
		}
		assertJSONRoundTrip(t, task, `{"id":"t_0001","seq":1,"revision":"revision","workflow":"test","project":"project","inputs":{"limit":10},"status":"queued","step":0,"deduplicated":false}`)
	})
	t.Run("cancelling task", func(t *testing.T) {
		task := domain.Task{
			ID: "t_0002", Seq: 2, Revision: "revision", Workflow: "test",
			Project: "project", Inputs: json.RawMessage(`{}`), Status: domain.Cancelling,
			Step: 1, AttemptID: "attempt", Reason: "requested", Deduplicated: true,
		}
		assertJSONRoundTrip(t, task, `{"id":"t_0002","seq":2,"revision":"revision","workflow":"test","project":"project","inputs":{},"status":"cancelling","step":1,"attempt_id":"attempt","reason":"requested","deduplicated":true}`)
	})
	t.Run("approval", func(t *testing.T) {
		approval := domain.Approval{
			ID: "ap_0001", TaskID: "t_0001", AttemptID: "attempt", Step: 1,
			Hash: "subject-hash", Subject: json.RawMessage(`{"step":1}`),
			State: "pending", Expires: now,
		}
		assertJSONRoundTrip(t, approval, `{"id":"ap_0001","task_id":"t_0001","attempt_id":"attempt","step":1,"hash":"subject-hash","subject":{"step":1},"state":"pending","expires":"2026-12-19T12:30:00Z"}`)
	})
	t.Run("revision", func(t *testing.T) {
		revision := domain.Revision{ID: "revision", Data: []byte("{}")}
		assertJSONRoundTrip(t, revision, `{"id":"revision","data":"e30="}`)
	})
	t.Run("event", func(t *testing.T) {
		event := domain.Event{Seq: 7, Kind: "cancelled", Step: 1, Data: json.RawMessage(`{"reason":"requested"}`), At: now}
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
