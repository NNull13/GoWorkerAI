package report

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestActionHistoryFromEarlierEvents(t *testing.T) {
	t.Parallel()
	event := func(kind tasks.EventKind, step int, data string) storage.AuditEvent {
		return storage.AuditEvent{Event: tasks.Event{Kind: kind, Step: step, Data: json.RawMessage(data)}}
	}
	audit := storage.TaskAudit{
		Approvals: []tasks.Approval{{ID: "ap_1", Subject: json.RawMessage(`{"action":{"step":"tell","name":"notify","why":"policy","data":{"message":"before"}}}`)}},
		Events: []storage.AuditEvent{
			event(tasks.EventKind(tasks.AwaitingApproval), 0, `{"approval_id":"ap_1"}`),
			event(tasks.ApprovalApproved, 0, `{"approval_id":"ap_1","data":{"message":"after","token":"hide"},"actor":{"kind":"token","name":"reviewer"}}`),
			event(tasks.ToolStarted, 0, `{"step":"tell","tool":"notify"}`),
			event(tasks.StepCompleted, 0, `{"step":"tell","handoff":true,"output":"{\"ok\":false,\"error\":\"network refused\"}"}`),
			event(tasks.ToolStarted, 1, `{"step":"land","tool":"merge"}`),
			event(tasks.StepCompleted, 1, `{"step":"land","handoff":true,"output":"{}"}`),
			event(tasks.StepSkipped, 2, `{"step":"archive","action":{"name":"move","result":"skipped","reason":"the workflow path was not taken"}}`),
			event(tasks.StepCompleted, 3, `{"step":"agent","handoff":true,"output":"{}"}`),
		},
	}
	audit.Events = append(audit.Events,
		event(tasks.ToolStarted, 4, `{"step":"query","tool":"lookup"}`),
		event(tasks.StepCompleted, 4, `{"step":"query","handoff":true,"output":"{\"ok\":false,\"error\":\"no such user\"}"}`))
	report := Build([]storage.TaskAudit{audit}, func(_ tasks.Task, step string) bool { return step == "tell" })
	if len(report.Actions) != 4 || len(report.Handoffs) != 1 || report.Handoffs[0].StepID != "agent" {
		t.Fatalf("actions = %+v, handoffs = %+v", report.Actions, report.Handoffs)
	}
	failed, done, skipped := report.Actions[0], report.Actions[1], report.Actions[2]
	if failed.Result != "failed" || failed.Reason != "network refused" || len(failed.Attempts) != 1 {
		t.Fatalf("failed action = %+v", failed)
	}
	attempt := failed.Attempts[0]
	if attempt.Data != `{"message":"after","token":"[redacted]"}` || !attempt.Corrected || attempt.DecidedBy == nil || attempt.DecidedBy.Name != "reviewer" {
		t.Errorf("corrected attempt = %+v", attempt)
	}
	if done.Result != "done" || done.Output != "" || len(done.Attempts) != 1 || done.Attempts[0].Data != "" {
		t.Errorf("legacy automatic action = %+v", done)
	}
	if returned := report.Actions[3]; returned.Result != "done" || returned.Reason != "" || returned.Attempts[0].Result != "done" {
		t.Errorf("legacy tool that returned an error field = %+v", returned)
	}
	if skipped.Result != "skipped" || len(skipped.Attempts) != 0 {
		t.Errorf("skipped action = %+v", skipped)
	}
}

func TestActionOutputPreview(t *testing.T) {
	t.Parallel()
	output, err := json.Marshal(map[string]string{
		"token": "hide-this",
		"url":   "https://git.test/o/r/pull/1",
		"z":     strings.Repeat("á", client.MaxReportExcerptBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(actionEvent{Step: "open", Action: &evidence.ActionEnd{Name: "open_pull_request", Result: "done"}, Output: string(output)})
	if err != nil {
		t.Fatal(err)
	}
	report := Build([]storage.TaskAudit{{Events: []storage.AuditEvent{{Event: tasks.Event{Kind: tasks.StepCompleted, Data: payload}}}}}, nil)
	if len(report.Actions) != 1 || len(report.Handoffs) != 0 {
		t.Fatalf("actions = %+v, handoffs = %+v", report.Actions, report.Handoffs)
	}
	action := report.Actions[0]
	if !action.OutputTruncated || len(action.Output) > client.MaxReportExcerptBytes ||
		!strings.Contains(action.Output, `"url":"https://git.test/o/r/pull/1"`) || !strings.Contains(action.Output, `"token":"[redacted]"`) {
		t.Errorf("output preview = %q, truncated = %t", action.Output, action.OutputTruncated)
	}
	shortenTexts(&report)
	if len(report.Actions[0].Output) > shortTextLimit || !report.Actions[0].OutputTruncated {
		t.Errorf("shortened output = %+v", report.Actions[0])
	}
}

func TestActionKeepsItsOutOfScopeNotes(t *testing.T) {
	t.Parallel()
	payload, err := json.Marshal(actionEvent{
		Step: "tell", Action: &evidence.ActionEnd{Name: "notify", Result: "done"},
		Output: `{"id":"m1","out_of_scope":["flaky test in y","refused Bearer secret-value"]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The report reads how the output was handed over from the stored evidence.
	payload = append([]byte(`{"handoff":true,`), payload[1:]...)
	report := Build([]storage.TaskAudit{{Events: []storage.AuditEvent{{Event: tasks.Event{Kind: tasks.StepCompleted, Step: 1, Data: payload}}}}}, nil)
	want := []client.ReportNote{{Step: 1, Source: "handoff", Text: "flaky test in y"}, {Step: 1, Source: "handoff", Text: "refused Bearer [redacted]"}}
	if !slices.Equal(report.OutOfScope, want) {
		t.Errorf("out of scope = %+v, want %+v", report.OutOfScope, want)
	}
	if len(report.Handoffs) != 0 || len(report.Actions) != 1 || !strings.Contains(report.Actions[0].Output, `"id":"m1"`) {
		t.Errorf("actions = %+v, handoffs = %+v", report.Actions, report.Handoffs)
	}
}

func TestActionApprovalCloses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		event  tasks.EventKind
		status tasks.Status
		want   string
	}{
		{tasks.ApprovalCancelled, tasks.Cancelled, "cancelled"},
		{tasks.ApprovalExpired, tasks.Failed, "expired"},
		{tasks.ApprovalSuperseded, tasks.Ready, "superseded"},
		{"", tasks.Cancelled, "cancelled"},
		{"", tasks.AwaitingApproval, "pending"},
	} {
		t.Run(string(tt.status)+"/"+string(tt.event), func(t *testing.T) {
			t.Parallel()
			gateID := json.RawMessage(`{"approval_id":"ap_1"}`)
			audit := storage.TaskAudit{
				Task:      tasks.Task{Status: tt.status},
				Approvals: []tasks.Approval{{ID: "ap_1", Subject: json.RawMessage(`{"action":{"step":"tell","name":"notify","why":"policy"}}`)}},
				Events:    []storage.AuditEvent{{Event: tasks.Event{Kind: tasks.EventKind(tasks.AwaitingApproval), Data: gateID}}},
			}
			if tt.event != "" {
				audit.Events = append(audit.Events, storage.AuditEvent{Event: tasks.Event{Kind: tt.event, Data: gateID}})
			}
			report := Build([]storage.TaskAudit{audit}, nil)
			if len(report.Actions) != 1 || report.Actions[0].Result != tt.want || len(report.Actions[0].Attempts) != 0 {
				t.Errorf("actions = %+v, want one %s action with no attempts", report.Actions, tt.want)
			}
		})
	}
}
