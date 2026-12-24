package triggers

import (
	"context"
	"maps"
	"time"
)

// WorkflowSource is the manifest name of the source of tasks that end.
const WorkflowSource = "workflow"

// How a task has to end for a workflow trigger. OutcomeFailed includes the
// tasks whose work a person rejected. A task that a person cancelled, or that
// was interrupted and waits for one, has no outcome yet.
const (
	OutcomeSucceeded = "succeeded"
	OutcomeFailed    = "failed"
	OutcomeAny       = "any"
)

// RefusedOwnChain refuses a task that the trigger itself led to.
const RefusedOwnChain = "own_chain"

const (
	maxFinishedResult = 16 << 10
	maxFinishedReason = 512
)

// FinishedTask is a task that ended.
type FinishedTask struct {
	ID, Workflow, Status, Reason, Title string
	// Result is what its last agent step answered.
	Result string
	// Branch and Commit are where its work is, if it left any.
	Branch, Commit string
	Inputs         map[string]any
	At             time.Time
	// OwnChain says that the trigger started the task or something before it.
	OwnChain bool
}

// FinishedLog reads the tasks that ended, in the order in which they did.
type FinishedLog interface {
	// Next returns the first task that ended after cursor, or none and the
	// cursor up to which there is none. Both are empty while the first one is
	// still on its way into a branch.
	Next(ctx context.Context, cursor string) (task *FinishedTask, end string, err error)
	Task(ctx context.Context, id string) (FinishedTask, error)
}

// Finished reports the tasks of a workflow that end. The key of an item is the
// ID of its task.
type Finished struct {
	project, workflow, outcome string
	sample                     map[string]any
	log                        FinishedLog
}

// NewFinished watches a workflow in a project. The sample has a representative
// value for each input that the workflow takes. Reading needs [Finished.WithLog].
func NewFinished(project, workflow, outcome string, sample map[string]any) *Finished {
	return &Finished{project: project, workflow: workflow, outcome: outcome, sample: sample}
}

// WithLog returns a copy that reads through log.
func (f *Finished) WithLog(log FinishedLog) *Finished {
	copied := *f
	copied.log = log
	return &copied
}

// SourceKey identifies what it waits for, so changing it restarts the trigger
// from the tasks that end later.
func (f *Finished) SourceKey() string {
	return WorkflowSource + "/" + f.project + "/" + f.workflow + "/" + f.outcome
}

// Fields returns representative values for validating input templates.
func (f *Finished) Fields() map[string]any {
	return f.Item(FinishedTask{ID: "t_0001", Workflow: f.workflow, Status: OutcomeSucceeded, Reason: "Reason",
		Result: "Example result", Branch: "branch", Commit: "0000000", Inputs: f.sample}).Fields
}

// Poll reports the first task that ended after cursor.
func (f *Finished) Poll(ctx context.Context, cursor string, _ time.Time) (Poll, error) {
	task, end, err := f.log.Next(ctx, cursor)
	if err != nil || task == nil {
		return Poll{Cursor: end}, err
	}
	return Poll{Item: f.Item(*task)}, nil
}

// Resolve reads a task again.
func (f *Finished) Resolve(ctx context.Context, key, _ string) (Item, error) {
	task, err := f.log.Task(ctx, key)
	if err != nil {
		return Item{}, err
	}
	return f.Item(task), nil
}

// Item describes a task that ended. An input that it did not get is empty.
func (f *Finished) Item(task FinishedTask) Item {
	inputs := make(map[string]any, len(f.sample))
	for name := range f.sample {
		inputs[name] = ""
	}
	maps.Copy(inputs, task.Inputs)
	item := Item{Key: task.ID, Title: task.Title, By: task.ID, At: task.At, Fields: map[string]any{
		"task": task.ID, "workflow": task.Workflow, "status": task.Status, "reason": Trunc(maxFinishedReason, task.Reason),
		"title": Trunc(maxCommitTitle, task.Title), "result": Trunc(maxFinishedResult, task.Result),
		"branch": task.Branch, "commit": task.Commit, "inputs": inputs,
	}}
	if task.OwnChain {
		item.Refused = RefusedOwnChain
	}
	return item
}
