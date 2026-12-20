package api

import (
	"encoding/json"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"net/http/httptest"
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
		assertJSONRoundTrip(t, wireTask(task), `{"id":"t_0001","seq":1,"revision":"revision","workflow":"test","project":"project","inputs":{"limit":10},"status":"queued","step":0,"deduplicated":false}`)
	})
	t.Run("cancelling task", func(t *testing.T) {
		task := tasks.Task{
			ID: "t_0002", Seq: 2, Revision: "revision", Workflow: "test",
			Project: "project", Inputs: json.RawMessage(`{}`), Status: tasks.Cancelling,
			Step: 1, AttemptID: "attempt", Reason: "requested", Deduplicated: true,
		}
		assertJSONRoundTrip(t, wireTask(task), `{"id":"t_0002","seq":2,"revision":"revision","workflow":"test","project":"project","inputs":{},"status":"cancelling","step":1,"attempt_id":"attempt","reason":"requested","deduplicated":true}`)
	})
	t.Run("approval", func(t *testing.T) {
		approval := tasks.Approval{
			ID: "ap_0001", TaskID: "t_0001", AttemptID: "attempt", Step: 1,
			Hash: "subject-hash", Subject: json.RawMessage(`{"step":1}`),
			State: "pending", Expires: now,
		}
		assertJSONRoundTrip(t, wireApproval(approval), `{"id":"ap_0001","task_id":"t_0001","attempt_id":"attempt","step":1,"hash":"subject-hash","subject":{"step":1},"state":"pending","expires":"2026-12-19T12:30:00Z"}`)
	})
	t.Run("revision", func(t *testing.T) {
		revision := tasks.Revision{ID: "revision", Data: []byte("{}")}
		assertJSONRoundTrip(t, wireRevision(revision), `{"id":"revision","data":"e30="}`)
	})
	t.Run("event", func(t *testing.T) {
		event := tasks.Event{Seq: 7, Kind: "cancelled", Step: 1, Data: json.RawMessage(`{"reason":"requested"}`), At: now}
		id := "t_0001"
		assertJSONRoundTrip(t, wireEvent(event, &id), `{"seq":7,"task_id":"t_0001","kind":"cancelled","step":1,"data":{"reason":"requested"},"at":"2026-12-19T12:30:00Z"}`)
	})
}

func TestWireTaskDelivery(t *testing.T) {
	task := tasks.Task{Inputs: json.RawMessage(`{}`), Status: tasks.Succeeded, Delivery: &tasks.Delivery{Branch: "goworker/t_0001", Commit: "commit"}}
	assertJSONRoundTrip(t, wireTask(task), `{"id":"","seq":0,"revision":"","workflow":"","project":"","inputs":{},"status":"succeeded","step":0,"delivery":{"branch":"goworker/t_0001","commit":"commit"},"deduplicated":false}`)
}

func TestWireListPreservesEmptyShapes(t *testing.T) {
	assertJSONRoundTrip(t, wireList(nil, wireTask), "null")
	assertJSONRoundTrip(t, wireList([]tasks.Task{}, wireTask), "[]")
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

func TestBrokerErrorsHTTP(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{{tools.ErrNotGranted, 403}, {tools.ErrNeedsApproval, 403}, {tools.ErrInvalidInput, 400}, {tools.ErrUnknownTool, 404}, {tools.ErrTimeout, 504}} {
		w := httptest.NewRecorder()
		respond(w, nil, tc.err)
		if w.Code != tc.status {
			t.Errorf("%v: %d", tc.err, w.Code)
		}
	}
}
