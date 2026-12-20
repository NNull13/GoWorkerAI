package main

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
)

func TestViewTypesKeepEveryField(t *testing.T) {
	at := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	ct := client.Task{
		ID: "t_1", Seq: 7, Revision: "rev", Workflow: "w", Project: "p",
		Inputs: json.RawMessage(`{"a":1}`), Status: client.TaskAwaitingApproval,
		Step: 2, AttemptID: "at_1", Reason: "why", Delivery: &client.Delivery{Branch: "goworker/t_1", Commit: "commit"}, Deduplicated: true,
	}
	want := task{
		ID: "t_1", Seq: 7, Revision: "rev", Workflow: "w", Project: "p",
		Inputs: json.RawMessage(`{"a":1}`), Status: "awaiting_approval",
		Step: 2, AttemptID: "at_1", Reason: "why", Delivery: &client.Delivery{Branch: "goworker/t_1", Commit: "commit"}, Deduplicated: true,
	}
	if got := viewTasks([]client.Task{ct}); !reflect.DeepEqual(got, []task{want}) {
		t.Fatalf("viewTasks = %+v, want %+v", got, want)
	}
	ca := client.Approval{
		ID: "a_1", TaskID: "t_1", AttemptID: "at_1", Step: 2, Hash: "abc",
		Subject: json.RawMessage(`{"s":true}`), State: client.ApprovalPending, Expires: at,
		Revisions: 1, MaxRevisions: 3, Feedback: "fix typo",
	}
	wantA := approval{
		ID: "a_1", TaskID: "t_1", AttemptID: "at_1", Step: 2, Hash: "abc",
		Subject: json.RawMessage(`{"s":true}`), State: "pending", Expires: at,
		Revisions: 1, MaxRevisions: 3, Feedback: "fix typo",
	}
	if got := viewApprovals([]client.Approval{ca}); !reflect.DeepEqual(got, []approval{wantA}) {
		t.Fatalf("viewApprovals = %+v, want %+v", got, wantA)
	}

}

func TestViewListsEncodeAsArrays(t *testing.T) {
	raw, err := json.Marshal(struct {
		T []task     `json:"t"`
		A []approval `json:"a"`
	}{viewTasks(nil), viewApprovals(nil)})
	if err != nil || string(raw) != `{"t":[],"a":[]}` {
		t.Fatalf("empty lists encode as %s, %v", raw, err)
	}
}
