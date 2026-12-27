//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

const (
	branch = "work" // where the work of every project goes

	pollInterval = 300 * time.Millisecond
	// deliveryPatience is how long a succeeded task may wait for its automatic
	// delivery to start, once nothing of its project is running.
	deliveryPatience = 30 * time.Second
)

const (
	sendsParts  = "batch"    // the workflow that sends each part of a job to another one
	hasBranches = "branches" // the workflow with a parallel branch for each part of a job
	jobParts    = 2
)

// workflowCycle gives each new job its workflow. Its length and the number of
// projects have no common factor, so each project gets every workflow.
var workflowCycle = []string{"plain", sendsParts, hasBranches, "approved", "plain"}

// job is one piece of work that a person asked for. It needs a new task when
// one fails or is interrupted, and it is done when its work is in the branch.
type job struct {
	id       string // p1-000042
	project  string
	workflow string
	tries    int // submissions; the key of each one names it
	pending  bool
	task     string // the task that carries the job now
	past     []string
	children []string  // what the task of a job with parts started
	changed  time.Time // when status last changed
	status   client.TaskStatus
	done     bool
}

func (j *job) summary() string { return jobInputs(j.id)["summary"] }

func jobInputs(id string) map[string]string {
	summary := "endurance job " + id
	return map[string]string{"summary": summary, "brief": "Write the file of " + summary + "."}
}

// partsOf names the parts of a job that is done in parts.
func partsOf(id string) []string {
	parts := make([]string, jobParts)
	for i := range parts {
		parts[i] = fmt.Sprintf("%s-%d", id, i+1)
	}
	return parts
}

func (j *job) request() client.SubmitTaskRequest {
	// Marshalling a map of strings cannot fail.
	inputs, _ := json.Marshal(jobInputs(j.id))
	return client.SubmitTaskRequest{Workflow: j.workflow, Project: j.project, Inputs: inputs, Key: fmt.Sprintf("%s-%d", j.id, j.tries)}
}

// operator plays the person at the CLI: it submits, approves, resumes, recovers
// what several crashes in a row interrupted, and repeats what failed for a known reason.
type operator struct {
	client *client.Client
	faults string // where the stand-in records its faults
	jobs   []*job
	next   int
	report *report

	discarded []string // branches that were running in several crashes in a row
}

// submit asks for one more job. The daemon may die before it answers: the job
// is then submitted again with the same key.
func (o *operator) submit(ctx context.Context) error {
	project := o.next % len(projects)
	j := &job{id: fmt.Sprintf("%s-%06d", projects[project], o.next), project: projects[project], workflow: workflowCycle[o.next%len(workflowCycle)], tries: 1, pending: true}
	o.next++
	o.jobs = append(o.jobs, j)
	o.report.Jobs++
	return o.send(ctx, j)
}

func (o *operator) send(ctx context.Context, j *job) error {
	task, err := o.client.SubmitTask(ctx, j.request())
	if err != nil {
		return err
	}
	if task.Deduplicated {
		o.report.Deduplicated++
	}
	j.pending, j.task = false, task.ID
	return nil
}

func (o *operator) open() int {
	n := 0
	for _, j := range o.jobs {
		if !j.done {
			n++
		}
	}
	return n
}

// step moves every open job on. An error means that the daemon did not answer.
func (o *operator) step(ctx context.Context) error {
	hub, err := o.client.Hub(ctx)
	if err != nil {
		return err
	}
	tasks, err := o.tasks(ctx)
	if err != nil {
		return err
	}
	approvals, err := o.client.ListApprovals(ctx)
	if err != nil {
		return err
	}
	resume := hub.Paused
	for _, j := range o.jobs {
		if j.done {
			continue
		}
		if j.pending {
			if err := o.send(ctx, j); err != nil {
				return err
			}
			continue
		}
		task, ok := tasks[j.task]
		if !ok {
			if task, err = o.client.GetTask(ctx, j.task); err != nil {
				return fmt.Errorf("read the task of %s: %w", j.id, err)
			}
		}
		if task.Status != j.status {
			j.status, j.changed = task.Status, time.Now()
		}
		if err := o.move(ctx, j, task, approvals.Approvals, &resume); err != nil {
			return err
		}
	}
	if resume {
		if _, err := o.client.Resume(ctx); err != nil {
			return err
		}
	}
	return nil
}

// waits reports whether a task of the workflow waits for the ones it started.
func (o *operator) waits(workflow string) bool {
	return slices.ContainsFunc(o.jobs, func(j *job) bool {
		return !j.done && j.workflow == workflow && j.status == client.TaskWaiting && len(j.children) == jobParts
	})
}

// follow looks at what the task of a job with parts started. A sent part becomes
// a job of its own, since its work arrives by itself. A branch is up to its
// parent, except for what needs a person.
func (o *operator) follow(ctx context.Context, j *job, resume *bool) error {
	parent, err := o.client.GetTask(ctx, j.task)
	if err != nil {
		return err
	}
	for _, id := range parent.Children {
		known := slices.Contains(j.children, id)
		if known && j.workflow == sendsParts {
			continue
		}
		child, err := o.client.GetTask(ctx, id)
		if err != nil {
			return err
		}
		if child.Source == "recovery" {
			continue // it belongs to the job of the part that it replaced
		}
		if !known {
			j.children = append(j.children, id)
			o.report.Children++
		}
		if j.workflow == sendsParts {
			var inputs struct{ Summary string }
			if err := json.Unmarshal(child.Inputs, &inputs); err != nil {
				return err
			}
			part := &job{id: strings.TrimPrefix(inputs.Summary, "endurance job "), project: j.project, workflow: "plain", tries: 1, task: id}
			o.jobs = append(o.jobs, part)
			o.report.Jobs++
			continue
		}
		switch {
		case child.Status == client.TaskPaused && child.Reason == client.PauseLoginRequired:
			*resume = true
		case child.Status == client.TaskInterrupted && !child.Handled:
			if !strings.HasPrefix(child.Reason, killedReason) {
				o.report.find("branch %s of %s did not go on by itself: %s", id, j.id, child.Reason)
			}
			// Its parent fails and the job starts again.
			if _, err := o.client.Recover(ctx, id, "discard"); err != nil {
				return err
			}
			o.discarded = append(o.discarded, id)
			o.report.Recovered++
		}
	}
	return nil
}

func (o *operator) move(ctx context.Context, j *job, task client.Task, approvals []client.Approval, resume *bool) error {
	if j.workflow == sendsParts || j.workflow == hasBranches {
		if err := o.follow(ctx, j, resume); err != nil {
			return err
		}
	}
	switch task.Status {
	case client.TaskAwaitingApproval:
		i := slices.IndexFunc(approvals, func(a client.Approval) bool { return a.TaskID == task.ID })
		if i < 0 {
			return nil // decided or created since the lists were read
		}
		if _, err := o.client.Decide(ctx, approvals[i].ID, client.DecisionRequest{Decision: client.DecisionApprove, Hash: approvals[i].Hash}); err != nil {
			return err
		}
		o.report.Approvals++
	case client.TaskPaused:
		if task.Reason == client.PauseLoginRequired {
			*resume = true
		}
	case client.TaskFailed:
		expected := o.injected(task.ID) || j.workflow == hasBranches && slices.ContainsFunc(j.children, o.failedAsExpected)
		if !expected {
			o.report.find("task %s of %s failed without an injected fault: %s", task.ID, j.id, task.Reason)
		}
		if j.workflow == sendsParts && len(j.children) > 0 {
			o.report.find("task %s of %s failed after it sent %v: %s", task.ID, j.id, j.children, task.Reason)
		}
		j.past, j.task, j.children = slices.Concat(j.past, []string{task.ID}, j.children), "", nil
		j.tries++
		j.pending = true
		o.report.Resubmitted++
	case client.TaskInterrupted:
		return o.recover(ctx, j, task)
	case client.TaskSucceeded:
		if j.workflow == sendsParts {
			j.done = true // its work is that of the parts
			return nil
		}
		return o.settle(ctx, j)
	case client.TaskCancelled, client.TaskRejected:
		o.report.find("task %s of %s ended %s and nobody asked for it: %s", task.ID, j.id, task.Status, task.Reason)
		j.done = true
	}
	return nil
}

// tasks returns the newest tasks by ID.
func (o *operator) tasks(ctx context.Context) (map[string]client.Task, error) {
	page, err := o.client.ListTasks(ctx, client.ListTasksOptions{Limit: 200})
	if err != nil {
		return nil, err
	}
	tasks := make(map[string]client.Task, len(page.Tasks))
	for _, t := range page.Tasks {
		tasks[t.ID] = t
	}
	return tasks, nil
}

// injected reports whether the stand-in broke the task on purpose.
func (o *operator) injected(task string) bool {
	for _, fault := range []string{faultNetwork, faultCut} {
		if _, err := os.Stat(filepath.Join(o.faults, task+"."+fault)); err == nil {
			return true
		}
	}
	return false
}

// failedAsExpected reports whether a branch ended for a reason that the run gave it.
func (o *operator) failedAsExpected(task string) bool {
	return o.injected(task) || slices.Contains(o.discarded, task)
}

// killedReason starts the reason of a task that was running in too many crashes.
const killedReason = "the daemon was killed "

// recover replaces an interrupted task, as goworker recover retry does. A task
// goes on by itself after a crash, so one that needs this is a finding, unless
// it was running in several crashes in a row. The daemon may die before it answers: the replacement is then found by
// its parent.
func (o *operator) recover(ctx context.Context, j *job, task client.Task) error {
	if !strings.HasPrefix(task.Reason, killedReason) {
		o.report.find("task %s of %s did not go on by itself: %s", task.ID, j.id, task.Reason)
	}
	recovery, err := o.client.Recovery(ctx, task.ID)
	if err != nil {
		return err
	}
	var replacement string
	if recovery.Reconciled {
		if task, err = o.client.GetTask(ctx, task.ID); err != nil {
			return err
		}
		if len(task.Children) != 1 {
			o.report.find("task %s of %s was recovered into %d tasks", task.ID, j.id, len(task.Children))
			j.done = true
			return nil
		}
		replacement = task.Children[0]
	} else {
		result, err := o.client.Recover(ctx, task.ID, "retry")
		if err != nil {
			return err
		}
		replacement = result.TaskID
	}
	j.past, j.task = append(j.past, task.ID), replacement
	o.report.Recovered++
	return nil
}

// settle ends a job once its work is delivered. A person repeats a delivery
// that a crash cut.
func (o *operator) settle(ctx context.Context, j *job) error {
	task, err := o.client.GetTask(ctx, j.task)
	if err != nil {
		return err
	}
	state := client.IntegrationPending
	if task.Integration != nil {
		state = task.Integration.State
	}
	switch state {
	case client.IntegrationDelivered:
		j.done = true
		return nil
	case client.IntegrationRunning:
		return nil
	case client.IntegrationPending:
		if time.Since(j.changed) < deliveryPatience || o.busy(j.project) {
			return nil
		}
		o.report.find("the automatic delivery of %s (%s) never started, and nothing says so", j.task, j.id)
	case client.IntegrationFailed:
		if o.report.Kills == 0 {
			o.report.find("the delivery of %s (%s) failed without a crash: %s", j.task, j.id, task.Integration.Reason)
		}
	}
	_, err = o.client.DeliverTask(ctx, j.task, client.DeliverTaskRequest{})
	if refused, ok := errors.AsType[*client.APIError](err); ok {
		o.report.find("delivering %s (%s) by hand was refused: %s", j.task, j.id, refused.Message)
		j.done = true
		return nil
	}
	if err == nil {
		o.report.DeliveredByHand++
	}
	return err
}

// busy reports whether a task of the project is still on its way.
func (o *operator) busy(project string) bool {
	return slices.ContainsFunc(o.jobs, func(j *job) bool {
		return !j.done && j.project == project && j.status == client.TaskRunning
	})
}

// stuck names the open jobs whose task did not change for longer than limit.
func (o *operator) stuck(limit time.Duration) []string {
	var names []string
	for _, j := range o.jobs {
		if !j.done && !j.changed.IsZero() && time.Since(j.changed) > limit {
			names = append(names, fmt.Sprintf("%s: task %s has been %s since %s", j.id, j.task, j.status, j.changed.Format(time.TimeOnly)))
		}
	}
	return names
}
