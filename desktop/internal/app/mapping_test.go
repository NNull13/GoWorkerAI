package app

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestViewTypesKeepEveryField(t *testing.T) {
	at := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	resumeAt := time.Date(2026, 12, 18, 15, 30, 0, 0, time.UTC)
	inTokens, outTokens := int64(1450), int64(320)
	steps := []client.TaskStep{
		{Step: 0, StepID: "implement", Profile: "dev", Provider: "codex", DurationMS: 4200, TokensIn: &inTokens, TokensOut: &outTokens},
		{Step: 1, StepID: "review", Profile: "reviewer", Provider: "antigravity", DurationMS: 1800},
	}
	decisions := []client.TaskDecision{{Step: "route", Path: "big"}}
	question := &client.TaskDecision{Step: "again", Missing: []string{"input.amount"}}
	ct := client.Task{
		ID: "t_1", Seq: 7, Revision: "rev", Workflow: "w", Project: "p",
		Inputs: json.RawMessage(`{"a":1}`), Status: client.TaskAwaitingApproval,
		Step: 2, AttemptID: "at_1", Reason: "why", ResumeAt: &resumeAt,
		Delivery:    &client.Delivery{Branch: "goworker/t_1", Commit: "commit"},
		Integration: &client.Integration{State: client.IntegrationPending, Into: "main", Protected: true, Untested: true},
		Steps:       steps, Deduplicated: true, Handled: true,
		Source: "agent", ParentID: "t_0", BaseTask: "t_9", Superseded: true,
		Decisions: decisions, Question: question,
		Resolves: "t_conflict", ResolvedBy: []string{"t_followup"},
	}
	want := task{
		ID: "t_1", Seq: 7, Revision: "rev", Workflow: "w", Project: "p",
		Inputs: json.RawMessage(`{"a":1}`), Status: "awaiting_approval",
		Step: 2, AttemptID: "at_1", Reason: "why", ResumeAt: &resumeAt,
		Delivery:    &client.Delivery{Branch: "goworker/t_1", Commit: "commit"},
		Integration: &client.Integration{State: client.IntegrationPending, Into: "main", Protected: true, Untested: true},
		Steps:       steps, Deduplicated: true, Handled: true,
		Source: "agent", ParentID: "t_0", BaseTask: "t_9", Superseded: true,
		Decisions: decisions, Question: question,
		Resolves: "t_conflict", ResolvedBy: []string{"t_followup"},
	}
	if got := viewTasks([]client.Task{ct}); !reflect.DeepEqual(got, []task{want}) {
		t.Fatalf("viewTasks = %+v, want %+v", got, want)
	}
	ca := client.Approval{
		ID: "a_1", TaskID: "t_1", AttemptID: "at_1", Step: 2, Hash: "abc",
		Subject: json.RawMessage(`{"s":true}`), State: client.ApprovalPending, ExpiresAt: at,
		Revisions: 1, MaxRevisions: 3, Feedback: "fix typo", Verdict: "changes", Findings: "add a test",
	}
	wantA := approval{
		ID: "a_1", TaskID: "t_1", AttemptID: "at_1", Step: 2, Hash: "abc",
		Subject: json.RawMessage(`{"s":true}`), State: "pending", ExpiresAt: at,
		Revisions: 1, MaxRevisions: 3, Feedback: "fix typo", Verdict: "changes", Findings: "add a test",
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
