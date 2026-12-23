package hub

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestEnforceFinalSizeTrimsTheSerializedReport(t *testing.T) {
	big := strings.Repeat("h", client.MaxReportExcerptBytes)
	node := func() client.TaskReport {
		r := client.TaskReport{Steps: []client.ReportStep{}}
		for range 6 {
			r.Handoffs = append(r.Handoffs, client.ReportHandoff{Excerpt: big})
		}
		return r
	}
	root := node()
	for range 400 { // 400 tasks of 12 KiB each is over 4 MiB
		root.Children = append(root.Children, node())
	}
	root.Choices = []client.ReportChoice{{ID: "t_0002", Brief: big}}
	if marshaledSize(&root) <= client.MaxReportBytes {
		t.Fatal("fixture is not oversized")
	}
	enforceFinalSize(&root)
	if size := marshaledSize(&root); size > client.MaxReportBytes {
		t.Fatalf("final size %d over the limit", size)
	}
	if !root.Truncated {
		t.Fatal("root is not marked truncated")
	}
	again := node()
	again.Children = append(again.Children, node())
	enforceFinalSize(&again)
	if again.Truncated || len(again.Handoffs[0].Excerpt) != len(big) {
		t.Fatal("a report within the limit was trimmed")
	}
}

func TestReportStepsCarryTheModelAndMatchWaitsToInvocations(t *testing.T) {
	base := time.Unix(1000, 0)
	assigned := func(attempt, step int, at time.Time, member string, waited int64) storage.AuditEvent {
		data, _ := json.Marshal(memberAssignment{Member: member, Profile: member, Provider: "fake", WaitedMS: waited})
		return storage.AuditEvent{Event: tasks.Event{Kind: tasks.MemberAssigned, Step: step, Data: data, At: at}, Attempt: attempt}
	}
	rows := []storage.StepUsage{
		{Attempt: 1, Step: 0, StepID: "a", Member: "ada", Profile: "ada", Model: "m1", StartedAt: base.Add(time.Second)},
		{Attempt: 1, Step: 0, StepID: "a", Member: "ada", Profile: "ada", Model: "m1", StartedAt: base.Add(2 * time.Second)},  // repair on the held lease
		{Attempt: 1, Step: 0, StepID: "a", Member: "bob", Profile: "bob", Model: "m2", StartedAt: base.Add(10 * time.Second)}, // lease released, then a new placement
		{Attempt: 2, Step: 0, StepID: "a", Member: "ada", Profile: "ada", Model: "m1", StartedAt: base.Add(20 * time.Second)},
	}
	events := []storage.AuditEvent{
		assigned(1, 0, base, "ada", 5),
		assigned(1, 0, base.Add(9*time.Second), "bob", 700),
		assigned(2, 0, base.Add(19*time.Second), "ada", 90),
	}
	steps := reportSteps(rows, events)
	waits := []int64{steps[0].WaitedMS, steps[1].WaitedMS, steps[2].WaitedMS, steps[3].WaitedMS}
	if waits[0] != 5 || waits[1] != 0 || waits[2] != 700 || waits[3] != 90 {
		t.Fatalf("waits = %v", waits)
	}
	if steps[2].Member != "bob" || steps[2].Model != "m2" || steps[0].Model != "m1" {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestTaskReportShowsHandledAndFailedRepairs(t *testing.T) {
	repair := func(kind tasks.EventKind) storage.AuditEvent {
		return storage.AuditEvent{Event: tasks.Event{Kind: kind, Data: json.RawMessage(`{"step":"implement","attempt":1}`)}}
	}
	audit := storage.TaskAudit{
		Task:   tasks.Task{ID: "t_0001", Status: tasks.Failed, HandledAt: time.Unix(5, 0), HandledNote: "fixed by hand"},
		Events: []storage.AuditEvent{repair(tasks.FixAttemptStarted)},
	}
	report := taskReport(audit)
	if !report.Task.Handled || report.Task.HandledNote != "fixed by hand" || len(report.Repairs) != 1 || report.Repairs[0].State != "failed" {
		t.Fatalf("report = %+v", report)
	}
	audit.Task.Status = tasks.Running
	if got := taskReport(audit).Repairs[0].State; got != "incomplete" {
		t.Fatalf("running repair = %q", got)
	}
}

func TestReportRootFlagsTruncatedDescendants(t *testing.T) {
	root := client.TaskReport{Children: []client.TaskReport{{Children: []client.TaskReport{{OmittedTasks: 3}}}}}
	enforceFinalSize(&root)
	if !root.Truncated {
		t.Fatal("root must say the report is partial when a nested task omitted its descendants")
	}
	whole := client.TaskReport{Children: []client.TaskReport{{}}}
	enforceFinalSize(&whole)
	if whole.Truncated {
		t.Fatal("a complete report must not be flagged truncated")
	}
}
