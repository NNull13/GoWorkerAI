package tasks_test

import (
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestStatusTransitions(t *testing.T) {
	all := []tasks.Status{
		tasks.Queued, tasks.Running, tasks.Cancelling, tasks.AwaitingApproval,
		tasks.Ready, tasks.Succeeded, tasks.Failed, tasks.Cancelled, tasks.Interrupted, tasks.Paused, tasks.TaskRejected, tasks.Waiting, "unknown",
	}
	allowed := map[[2]tasks.Status]bool{
		{tasks.Queued, tasks.Running}:                true,
		{tasks.Queued, tasks.Cancelled}:              true,
		{tasks.Running, tasks.AwaitingApproval}:      true,
		{tasks.Running, tasks.Succeeded}:             true,
		{tasks.Running, tasks.Failed}:                true,
		{tasks.Running, tasks.Cancelling}:            true,
		{tasks.Running, tasks.Interrupted}:           true,
		{tasks.AwaitingApproval, tasks.Ready}:        true,
		{tasks.AwaitingApproval, tasks.Failed}:       true,
		{tasks.AwaitingApproval, tasks.Cancelled}:    true,
		{tasks.AwaitingApproval, tasks.TaskRejected}: true,
		{tasks.Ready, tasks.Running}:                 true,
		{tasks.Ready, tasks.Cancelled}:               true,
		{tasks.Running, tasks.Paused}:                true,
		{tasks.Paused, tasks.Ready}:                  true,
		{tasks.Paused, tasks.Cancelled}:              true,
		{tasks.Paused, tasks.Failed}:                 true,
		{tasks.Paused, tasks.Queued}:                 true,
		{tasks.Paused, tasks.TaskRejected}:           true,
		{tasks.Cancelling, tasks.Cancelled}:          true,
		{tasks.Cancelling, tasks.Interrupted}:        true,
		{tasks.Running, tasks.Waiting}:               true,
		{tasks.Waiting, tasks.Ready}:                 true,
		{tasks.Waiting, tasks.Cancelled}:             true,
		{tasks.Waiting, tasks.Failed}:                true,
		{tasks.Waiting, tasks.Succeeded}:             true,
		{tasks.Waiting, tasks.Interrupted}:           true,
	}
	terminal := map[tasks.Status]bool{
		tasks.Succeeded: true, tasks.Failed: true, tasks.Cancelled: true, tasks.Interrupted: true, tasks.TaskRejected: true,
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

func TestCanHandleCoversOnlyUnsuccessfulEndings(t *testing.T) {
	for status, want := range map[tasks.Status]bool{
		tasks.Failed: true, tasks.TaskRejected: false, tasks.Cancelled: true, tasks.Interrupted: true,
		tasks.Succeeded: false, tasks.Queued: false, tasks.Running: false, tasks.AwaitingApproval: false,
		tasks.Paused: false, tasks.Cancelling: false, tasks.Ready: false,
	} {
		if got := status.CanHandle(); got != want {
			t.Errorf("%s.CanHandle() = %t, want %t", status, got, want)
		}
	}
	if (tasks.Task{}).Handled() || !(tasks.Task{HandledAt: time.Unix(1, 0)}).Handled() {
		t.Error("Handled must follow HandledAt")
	}
}

func TestBranchNames(t *testing.T) {
	t.Parallel()
	branch := tasks.Task{Workflow: tasks.ParallelWorkflow("review-change", "review", "security", "Security / keys")}
	if name, label := branch.Branch(); name != "security" || label != "Security / keys" {
		t.Errorf("branch = %q, %q", name, label)
	}
	if got := branch.WorkflowTitle(); got != "review-change \u00b7 Security / keys" || branch.Title() != got {
		t.Errorf("titles = %q, %q", got, branch.Title())
	}
	whole := tasks.Task{Workflow: "review-change"}
	if name, label := whole.Branch(); name != "" || label != "" || whole.WorkflowTitle() != "review-change" {
		t.Errorf("whole workflow = %q, %q, %q", name, label, whole.WorkflowTitle())
	}
}
