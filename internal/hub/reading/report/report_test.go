package report

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestKeepsEveryDescendantInTheTotals(t *testing.T) {
	const depth = maxNesting + 40
	tree := make([]storage.TaskAudit, depth)
	for i := range tree {
		task := tasks.Task{ID: fmt.Sprintf("t_%04d", i+1)}
		if i > 0 {
			task.ParentID = tree[i-1].Task.ID
		}
		tree[i] = storage.TaskAudit{Task: task, Steps: []storage.StepUsage{{Step: 0, StepID: "implement", Profile: "p", Provider: "fake", Duration: time.Second}}}
	}
	report := Build(tree, nil)
	if report.TreeTotals.Tasks != depth || report.TreeTotals.Steps != depth {
		t.Fatalf("tree totals = %+v, want %d tasks", report.TreeTotals, depth)
	}
	node, nested := report, 0
	for len(node.Children) > 0 {
		node, nested = node.Children[0], nested+1
	}
	if nested != maxNesting || node.OmittedTasks != depth-1-maxNesting || node.TreeTotals.Tasks != depth-maxNesting {
		t.Fatalf("nested %d, omitted %d, tree %+v", nested, node.OmittedTasks, node.TreeTotals)
	}
	if raw, err := json.Marshal(report); err != nil || json.Unmarshal(raw, new(client.TaskReport)) != nil {
		t.Fatalf("a deep report must round-trip: %v", err)
	}
}

func TestDropsDetailToFitTheClientLimit(t *testing.T) {
	big := strings.Repeat("x", client.MaxReportExcerptBytes)
	const tasksInTree = 3000
	tree := make([]storage.TaskAudit, tasksInTree)
	for i := range tree {
		task := tasks.Task{ID: fmt.Sprintf("t_%04d", i+1)}
		if i > 0 {
			task.ParentID = tree[0].Task.ID
		}
		var events []storage.AuditEvent
		for range 4 {
			events = append(events, storage.AuditEvent{Event: tasks.Event{Kind: tasks.StepCompleted, Data: json.RawMessage(`{"step":"s","output":"` + big + `"}`)}})
		}
		tree[i] = storage.TaskAudit{Task: task, Events: events, Steps: []storage.StepUsage{{StepID: "s", Profile: "p", Provider: "fake", TokensIn: new(int64(1))}}}
	}
	report := Build(tree, nil)
	raw, err := json.Marshal(report)
	if err != nil || len(raw) > client.MaxReportBytes {
		t.Fatalf("report is %d bytes, limit %d: %v", len(raw), client.MaxReportBytes, err)
	}
	if report.DetailOmitted || len(report.Handoffs) != 4 || report.TreeTotals.Tasks != tasksInTree || *report.TreeTotals.TokensIn != tasksInTree {
		t.Fatalf("root kept detail %v, handoffs %d, tree %+v", !report.DetailOmitted, len(report.Handoffs), report.TreeTotals)
	}
	last := report.Children[len(report.Children)-1]
	if !last.DetailOmitted || len(last.Handoffs) != 0 || last.Totals.Steps != 1 {
		t.Fatalf("last child = %+v", last)
	}
}

func manyNotes(n int) []storage.AuditEvent {
	text := strings.Repeat("y", client.MaxReportExcerptBytes)
	events := make([]storage.AuditEvent, n)
	for i := range events {
		events[i] = storage.AuditEvent{Event: tasks.Event{Kind: tasks.AgentNote, Data: json.RawMessage(`{"text":"out_of_scope ` + text + `"}`)}}
	}
	return events
}

func TestKeepsAnOversizedRootUnderTheLimit(t *testing.T) {
	tree := []storage.TaskAudit{{Task: tasks.Task{ID: "t_0001"}, Events: manyNotes(3000)}}
	for i := 2; i <= 4; i++ {
		tree = append(tree, storage.TaskAudit{Task: tasks.Task{ID: fmt.Sprintf("t_%04d", i), ParentID: "t_0001", Source: "agent/t_0001"}, Events: manyNotes(1)})
	}
	report := Build(tree, nil)
	raw, err := json.Marshal(report)
	if err != nil || len(raw) > client.MaxReportBytes {
		t.Fatalf("report is %d bytes, limit %d: %v", len(raw), client.MaxReportBytes, err)
	}
	if !report.DetailOmitted || report.TreeTotals.Tasks != 4 || len(report.Choices) != 3 || len(report.Children) != 3 {
		t.Fatalf("detail omitted %v, tree %+v, choices %d, children %d", report.DetailOmitted, report.TreeTotals, len(report.Choices), len(report.Children))
	}
}

func TestKeepsLargeChoicesUnderTheLimit(t *testing.T) {
	// One byte over the excerpt limit is clipped like any longer text.
	text := strings.Repeat("z", client.MaxReportExcerptBytes+1)
	inputs := json.RawMessage(`{"brief":"` + text + `","touches":"` + text + `"}`)
	const kids = 3000
	tree := make([]storage.TaskAudit, kids+1)
	tree[0] = storage.TaskAudit{Task: tasks.Task{ID: "t_0001"}}
	for i := 1; i <= kids; i++ {
		tree[i] = storage.TaskAudit{Task: tasks.Task{ID: fmt.Sprintf("t_%04d", i+1), ParentID: "t_0001", Source: "agent/t_0001", Inputs: inputs}}
	}
	report := Build(tree, nil)
	raw, err := json.Marshal(report)
	if err != nil || len(raw) > client.MaxReportBytes {
		t.Fatalf("report is %d bytes, limit %d: %v", len(raw), client.MaxReportBytes, err)
	}
	if report.TreeTotals.Tasks != kids+1 || len(report.Choices)+report.OmittedChoices != kids {
		t.Fatalf("tree %+v, choices %d, omitted %d", report.TreeTotals, len(report.Choices), report.OmittedChoices)
	}
	if err := json.Unmarshal(raw, new(client.TaskReport)); err != nil {
		t.Fatal(err)
	}
}

func TestChoicesExcludeRecoveryRetries(t *testing.T) {
	tree := []storage.TaskAudit{
		{Task: tasks.Task{ID: "t_0001"}},
		{Task: tasks.Task{ID: "t_0002", ParentID: "t_0001", Source: "agent/t_0001", Workflow: "implement"}},
		{Task: tasks.Task{ID: "t_0003", ParentID: "t_0001", Source: "recovery", Workflow: "implement"}},
	}
	report := Build(tree, nil)
	if len(report.Choices) != 1 || report.Choices[0].ID != "t_0002" || len(report.Children) != 2 || report.TreeTotals.Tasks != 3 {
		t.Fatalf("choices %+v, children %d, tree %+v", report.Choices, len(report.Children), report.TreeTotals)
	}
}

func TestRepairsCarryTheScopeOfTheirCheck(t *testing.T) {
	ev := func(kind tasks.EventKind, step int, data string) storage.AuditEvent {
		return storage.AuditEvent{Event: tasks.Event{Kind: kind, Step: step, Data: json.RawMessage(data)}}
	}
	audit := storage.TaskAudit{Task: tasks.Task{ID: "t_0001"}, Events: []storage.AuditEvent{
		ev(tasks.CheckFailed, 1, `{"step":"check","exit_code":1,"scope_result":"in_scope"}`),
		ev(tasks.FixAttemptStarted, 0, `{"step":"implement","attempt":1}`),
		ev(tasks.CheckFailed, 1, `{"step":"check","exit_code":1,"scope_result":"mixed"}`),
		ev(tasks.FixAttemptStarted, 0, `{"step":"implement","attempt":2}`),
	}}
	report := Build([]storage.TaskAudit{audit}, nil)
	if len(report.Repairs) != 2 || report.Repairs[0].ScopeResult != "in_scope" || report.Repairs[1].ScopeResult != "mixed" {
		t.Fatalf("repairs = %+v", report.Repairs)
	}
}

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

func TestStepsCarryTheModelAndMatchWaitsToInvocations(t *testing.T) {
	base := time.Unix(1000, 0)
	assigned := func(attempt, step int, at time.Time, member string, waited int64) storage.AuditEvent {
		data, _ := json.Marshal(map[string]any{"member": member, "waited_ms": waited})
		return storage.AuditEvent{Event: tasks.Event{Kind: tasks.MemberAssigned, Step: step, Data: data, At: at}, Attempt: attempt}
	}
	rows := []storage.StepUsage{
		{Attempt: 1, Step: 0, StepID: "a", Member: "ada", Profile: "ada", Model: "m1", StartedAt: base.Add(time.Second)},
		{Attempt: 1, Step: 0, StepID: "a", Member: "ada", Profile: "ada", Model: "m1", StartedAt: base.Add(2 * time.Second)},                  // repair on the held lease
		{Attempt: 1, Step: 0, StepID: "a", Member: "bob", Profile: "bob", Model: "m2", Effort: "high", StartedAt: base.Add(10 * time.Second)}, // lease released, then a new placement
		{Attempt: 2, Step: 0, StepID: "a", Member: "ada", Profile: "ada", Model: "m1", StartedAt: base.Add(20 * time.Second)},
	}
	events := []storage.AuditEvent{
		assigned(1, 0, base, "ada", 5),
		assigned(1, 0, base.Add(9*time.Second), "bob", 700),
		assigned(2, 0, base.Add(19*time.Second), "ada", 90),
	}
	steps := stepsOf(rows, events)
	waits := []int64{steps[0].WaitedMS, steps[1].WaitedMS, steps[2].WaitedMS, steps[3].WaitedMS}
	if waits[0] != 5 || waits[1] != 0 || waits[2] != 700 || waits[3] != 90 {
		t.Fatalf("waits = %v", waits)
	}
	if steps[2].Member != "bob" || steps[2].Model != "m2" || steps[2].Effort != "high" || steps[0].Effort != "" || steps[0].Model != "m1" {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestShowsHandledAndFailedRepairs(t *testing.T) {
	repair := func(kind tasks.EventKind) storage.AuditEvent {
		return storage.AuditEvent{Event: tasks.Event{Kind: kind, Data: json.RawMessage(`{"step":"implement","attempt":1}`)}}
	}
	audit := storage.TaskAudit{
		Task:   tasks.Task{ID: "t_0001", Status: tasks.Failed, HandledAt: time.Unix(5, 0), HandledNote: "fixed by hand"},
		Events: []storage.AuditEvent{repair(tasks.FixAttemptStarted)},
	}
	report := ofTask(audit, nil)
	if !report.Task.Handled || report.Task.HandledNote != "fixed by hand" || len(report.Repairs) != 1 || report.Repairs[0].State != "failed" {
		t.Fatalf("report = %+v", report)
	}
	audit.Task.Status = tasks.Running
	if got := ofTask(audit, nil).Repairs[0].State; got != "incomplete" {
		t.Fatalf("running repair = %q", got)
	}
}

func TestRootFlagsTruncatedDescendants(t *testing.T) {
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
