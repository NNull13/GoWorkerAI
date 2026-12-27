package sqlite

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestDayUsageCountsBranchesForTheirWorkflow(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	since := time.Now().Add(-time.Hour)
	spend := func(task tasks.Task, tokens int64) {
		t.Helper()
		if err := s.RecordStepUsage(ctx, task.ID, task.AttemptID, storage.StepUsage{StepID: "review", Member: "agent", Profile: "agent", Provider: "fake", StartedAt: time.Now(), TokensIn: &tokens}); err != nil {
			t.Fatal(err)
		}
	}
	parent := claimID(t, s, submitProjectTask(t, s, revision, "repo").ID)
	spend(parent, 1)
	child, err := s.Submit(ctx, revision.ID, storage.Request{Workflow: tasks.ParallelWorkflow("demo", "both", "left", "Left"), Project: "repo", Signature: testHash("left"),
		Source: tasks.SourceWorkflow, ParentTaskID: parent.ID, ParentAttempt: parent.AttemptID, WaitForChild: true, Branch: &tasks.BranchStart{Ref: "refs/x", Snapshot: "abc"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ParkSend(ctx, parent.ID, parent.AttemptID, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	spend(claimID(t, s, child.ID), 10)
	for _, tt := range []struct {
		project, workflow string
		want              storage.DayUsage
	}{
		{"", "demo", storage.DayUsage{Tokens: 11, Started: 1}},
		{"repo", "", storage.DayUsage{Tokens: 11, Started: 1}},
		{"", "dem", storage.DayUsage{}},
		{"other", "", storage.DayUsage{}},
	} {
		if got, err := s.DayUsage(ctx, since, tt.project, tt.workflow); err != nil || got != tt.want {
			t.Errorf("DayUsage(%q, %q) = %+v, %v, want %+v", tt.project, tt.workflow, got, err, tt.want)
		}
	}
}
