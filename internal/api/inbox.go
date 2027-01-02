package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// handleInbox lists what needs the operator: a full disk, a paused autonomy, pending approvals, then open
// failures, then failed deliveries, then triggers that stopped working, then paused tasks. A failure that a newer identical task
// replaced is not listed. It reads existing state only.
func (s *server) handleInbox(w http.ResponseWriter, r *http.Request) {
	inbox, err := s.inbox(r.Context())
	respond(w, inbox, err)
}

func (s *server) inbox(ctx context.Context) (client.Inbox, error) {
	items := []client.InboxItem{}
	status, err := s.reader.HubStatus(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	if a := status.AutonomyPaused; a != nil {
		items = append(items, client.InboxItem{Kind: client.InboxAutonomyPaused, Reason: a.Why,
			NextActions: []string{"goworker autonomy resume"}})
	}
	approvals, err := s.approvalItems(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	items = append(items, approvals...)
	list, err := s.reader.List(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	failures, err := s.failureItems(ctx, list, status)
	if err != nil {
		return client.Inbox{}, err
	}
	items = append(items, failures...)
	failing, err := s.hub.FailingTriggers(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	for _, trigger := range failing {
		items = append(items, client.InboxItem{Kind: client.InboxTrigger, TriggerID: trigger.State.ID, Workflow: trigger.Workflow,
			Project: trigger.Project, Reason: trigger.State.LastError, NextActions: triggerActions(trigger)})
	}
	stopped, err := s.stoppedItems(ctx, list)
	if err != nil {
		return client.Inbox{}, err
	}
	ready, err := s.readyItems(ctx, list)
	if err != nil {
		return client.Inbox{}, err
	}
	items = append(items, stopped...)
	if disk := s.hub.DiskWarning(); disk != nil {
		item := client.InboxItem{Kind: client.InboxDisk, Reason: disk.Message,
			NextActions: []string{"goworker storage prune --older-than 168h --dry-run"}}
		if disk.Blocked {
			items = slices.Insert(items, 0, item)
		} else {
			items = append(items, item)
		}
	}
	return client.Inbox{Items: items, Ready: ready}, nil
}

// readyItems lists the finished work that waits for a person to deliver it.
func (s *server) readyItems(ctx context.Context, list []tasks.Task) ([]client.InboxItem, error) {
	last, err := s.reader.Deliveries(ctx)
	if err != nil {
		return nil, err
	}
	var items []client.InboxItem
	for _, work := range s.hub.ReadyToDeliver(ctx, list, last) {
		item := inboxItem(client.InboxReady, work.Task)
		item.Into = work.Into
		item.NextActions = []string{"goworker deliver " + work.Task.ID, "goworker diff " + work.Task.ID, `goworker handle ` + work.Task.ID + ` --note "..."`}
		items = append(items, item)
	}
	return items, nil
}

// approvalItems lists the approvals that wait for a decision.
func (s *server) approvalItems(ctx context.Context) ([]client.InboxItem, error) {
	approvals, err := s.hub.PendingApprovals(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]client.InboxItem, 0, len(approvals))
	for _, approval := range approvals {
		task, err := s.reader.Get(ctx, approval.TaskID)
		if err != nil {
			return nil, err
		}
		steps, err := s.reader.TaskSteps(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		item := inboxItem(client.InboxApproval, task)
		item.ApprovalID, item.Hash, item.Step = approval.ID, approval.Hash, approval.Step
		item.Revisions, item.MaxRevisions = approval.Revisions, approval.MaxRevisions
		review := wireApproval(approval)
		item.Verdict, item.Findings, item.Risk, item.Action = review.Verdict, review.Findings, review.Risk, review.Action
		if review.Risk != nil && review.Risk.Blocked {
			item.Reason = workflows.RailBlocked
		}
		if i := slices.IndexFunc(steps, func(u storage.StepUsage) bool { return u.Step == approval.Step }); i >= 0 {
			item.StepID, item.Member = steps[i].StepID, steps[i].Member
		}
		item.NextActions = approvalActions(task.ID, approval, review.Risk, review.Action)
		items = append(items, item)
	}
	return items, nil
}

// failureItems lists the failures that nobody handled or replaced, and then the
// failed deliveries. An interrupted task that holds its project or retains
// unsaved work stays listed, even if handled or replaced, until it is reconciled.
func (s *server) failureItems(ctx context.Context, list []tasks.Task, status storage.HubStatus) ([]client.InboxItem, error) {
	wire := make([]client.Task, len(list))
	for i, task := range list {
		wire[i] = wireTask(task)
	}
	superseded := client.Superseded(wire)
	for _, task := range list {
		if task.Status == tasks.Failed && tasks.IsParallelWorkflow(task.Workflow) {
			superseded[task.ID] = true // its parent says what to do
		}
	}
	holds := map[string]string{}
	for _, project := range status.Held {
		for _, id := range project.Tasks {
			holds[id] = project.Project
		}
	}
	deliveries, err := s.reader.Deliveries(ctx)
	if err != nil {
		return nil, err
	}
	var failures, undelivered []client.InboxItem
	for _, task := range list {
		switch {
		case task.Status == tasks.Paused, task.Status == tasks.Waiting:
		case holds[task.ID] != "", slices.Contains(status.Retained, task.ID):
			item := inboxItem(client.InboxFailure, task)
			item.Holds, item.Retained = holds[task.ID], holds[task.ID] == ""
			item.NextActions = recoverActions(task.ID)
			if tasks.IsParallelWorkflow(task.Workflow) {
				// A branch does not run again on its own.
				item.NextActions = slices.DeleteFunc(item.NextActions, func(action string) bool { return strings.Contains(action, " retry ") })
			}
			var err error
			if item.NextActions, err = s.withoutCopies(ctx, task, item.NextActions); err != nil {
				return nil, err
			}
			failures = append(failures, item)
		case (task.Status == tasks.Failed || task.Status == tasks.Interrupted) && task.HandledAt.IsZero() && !superseded[task.ID]:
			item := inboxItem(client.InboxFailure, task)
			item.NextActions = failureActions(task)
			var err error
			if item.NextActions, err = s.withoutCopies(ctx, task, item.NextActions); err != nil {
				return nil, err
			}
			failures = append(failures, item)
		case deliveries[task.ID].Kind == tasks.DeliveryFailed:
			failed, err := delivery.ReadIntegration(deliveries[task.ID])
			if err != nil {
				return nil, err
			}
			if len(failed.Conflicts) > 0 {
				open, err := s.hub.OpenResolution(ctx, task.ID, failed.Into)
				if err != nil {
					return nil, err
				}
				if open != nil {
					continue // the team has it
				}
			}
			item := inboxItem(client.InboxDelivery, task)
			item.Reason, item.Conflicts = failed.Reason, failed.Conflicts
			item.NextActions = deliveryActions(task.ID, failed)
			undelivered = append(undelivered, item)
		}
	}
	return append(failures, undelivered...), nil
}

// stoppedItems lists the paused tasks and then the coordinators that used every
// wake. Pauses that wait for the operator have no resume time and come first.
func (s *server) stoppedItems(ctx context.Context, list []tasks.Task) ([]client.InboxItem, error) {
	var paused []tasks.Task
	var spent []client.InboxItem
	for _, task := range list {
		switch task.Status {
		case tasks.Paused:
			paused = append(paused, task)
		case tasks.Waiting:
			events, err := s.reader.Events(ctx, task.ID, tasks.CoordinatorBudgetSpent)
			if err != nil {
				return nil, err
			}
			if len(events) == 0 {
				continue
			}
			item := inboxItem(client.InboxCoordinator, task)
			item.Reason = "used every wake; waiting for you"
			item.NextActions = []string{"goworker status " + task.ID, "goworker cancel " + task.ID + " --tree"}
			spent = append(spent, item)
		}
	}
	slices.SortStableFunc(paused, func(a, b tasks.Task) int { return a.ResumeAt.Compare(b.ResumeAt) })
	items := make([]client.InboxItem, 0, len(paused)+len(spent))
	for _, task := range paused {
		item, err := s.pausedItem(ctx, task)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return append(items, spent...), nil
}

func (s *server) pausedItem(ctx context.Context, task tasks.Task) (client.InboxItem, error) {
	item := inboxItem(client.InboxPaused, task)
	switch task.Reason {
	case tasks.PauseBudget:
		// The kind says why it is paused.
		item.Kind, item.Reason = client.InboxBudget, ""
	case tasks.PauseDecisionNeeded:
		var err error
		if _, item.Question, err = s.hub.Decisions(ctx, task); err != nil {
			return client.InboxItem{}, err
		}
		if item.Question != nil {
			item.Step, item.StepID = task.Step, item.Question.Step
		}
	case tasks.PauseAnswerNeeded:
		var err error
		if _, item.AnswerNeeded, err = s.hub.Answers(ctx, task); err != nil {
			return client.InboxItem{}, err
		}
		if item.AnswerNeeded != nil {
			item.Step, item.StepID = task.Step, item.AnswerNeeded.Step
		}
	}
	var err error
	item.NextActions, err = s.withoutCopies(ctx, task, pauseActions(task, item.Question))
	return item, err
}

// withoutCopies replaces the actions that would run a conflict resolution again
// as a copy, which would not have the merge.
func (s *server) withoutCopies(ctx context.Context, task tasks.Task, actions []string) ([]string, error) {
	// Only a task that builds on another can resolve its conflicts.
	if task.BaseTaskID == "" {
		return actions, nil
	}
	resolution, err := s.hub.Resolution(ctx, task)
	if err != nil || resolution == nil {
		return actions, err
	}
	actions = slices.DeleteFunc(actions, func(action string) bool {
		return strings.Contains(action, " resubmit ") || strings.Contains(action, " retry ")
	})
	switch task.Status {
	case tasks.Failed:
		actions = append(actions, "goworker resolve "+resolution.Of+" --into "+shellBranch(resolution.Into))
	case tasks.Paused:
		if cancel := "goworker cancel " + task.ID; !slices.Contains(actions, cancel) {
			actions = append(actions, cancel)
		}
	}
	return actions, nil
}

func inboxItem(kind string, task tasks.Task) client.InboxItem {
	wire := wireTask(task)
	return client.InboxItem{
		Kind: kind, TaskID: task.ID, Workflow: task.WorkflowTitle(), Project: task.Project,
		Summary: taskSummary(task.Inputs), Status: wire.Status, Reason: task.Reason, ResumeAt: wire.ResumeAt,
	}
}

// taskSummary is the summary input of a task or, without one, the first line of
// its main text.
func taskSummary(raw json.RawMessage) string {
	var inputs map[string]any
	if json.Unmarshal(raw, &inputs) != nil {
		return ""
	}
	if text, ok := inputs["summary"].(string); ok && strings.TrimSpace(text) != "" {
		return text
	}
	_, line := tasks.MainText(inputs)
	return clipText(line)
}

func approvalActions(taskID string, approval tasks.Approval, risk *client.ApprovalRisk, action *client.ApprovalAction) []string {
	actions := []string{"goworker approve " + taskID}
	if action != nil && action.Target != nil && action.Target.Protected != "" {
		actions[0] += " --confirm-protected " + shellBranch(action.Target.Protected)
	}
	if risk != nil && risk.Blocked {
		// Only a person with a written reason can approve over a rails block.
		actions[0] += ` --reason "..."`
	}
	if approval.Revisions < approval.MaxRevisions {
		actions = append(actions, "goworker request-changes "+taskID+" --feedback -")
	}
	if action != nil {
		if action.Why == tasks.AskUncertain {
			actions = append(actions, "goworker approve "+taskID+" --done")
		}
		actions = append(actions, "goworker approve "+taskID+" --skip")
	}
	return append(actions, `goworker reject `+taskID+` --reason "..."`)
}

// pauseActions resolves a pause by its reason: a repin for a changed
// configuration, a path for an open decision, an answer to a question, a resume after logging in, or a
// fresh run for a limit.
func pauseActions(task tasks.Task, question *client.TaskDecision) []string {
	switch task.Reason {
	case tasks.PauseConfigChanged:
		return []string{"goworker repin " + task.ID, "goworker cancel " + task.ID}
	case tasks.PauseDecisionNeeded:
		var actions []string
		if question != nil {
			for _, path := range question.Paths {
				actions = append(actions, "goworker choose "+task.ID+" "+path.Name)
			}
		}
		return append(actions, "goworker cancel "+task.ID)
	case tasks.PauseAnswerNeeded:
		return []string{"goworker answer " + task.ID + ` "..."`, "goworker cancel " + task.ID}
	case tasks.PauseStartApproval:
		return []string{"goworker approve " + task.ID, `goworker reject ` + task.ID + ` --reason "..."`}
	case tasks.PauseLoginRequired:
		return []string{"goworker resume"}
	case tasks.PauseBudget:
		// It resumes by itself when the next day starts.
		return []string{"goworker cancel " + task.ID}
	default:
		if tasks.IsParallelWorkflow(task.Workflow) {
			return []string{"goworker cancel " + task.ID}
		}
		return []string{"goworker resubmit " + task.ID + " --cancel"}
	}
}

// triggerActions show why a trigger fails, or stop it. Most mailboxes that
// fail have a password that the provider revoked.
func triggerActions(trigger triggering.TriggerStatus) []string {
	id := trigger.State.ID
	actions := []string{"goworker triggers log " + id, "goworker triggers pause " + id}
	if trigger.Source == triggers.MailSource {
		actions = append([]string{"goworker triggers password " + id}, actions...)
	}
	return actions
}

// deliveryActions repeats a failed delivery as it was asked for, or dismisses it.
func deliveryActions(taskID string, failed *client.Integration) []string {
	deliver := "goworker deliver " + taskID
	if failed.Into != "" {
		deliver += " --into " + shellBranch(failed.Into)
	}
	if failed.Method != "" {
		deliver += " --" + failed.Method
	}
	if failed.KeepBranch {
		deliver += " --keep-branch"
	}
	actions := []string{deliver}
	if len(failed.Conflicts) > 0 {
		actions = append(actions, "goworker resolve "+taskID+" --into "+shellBranch(failed.Into))
	}
	return append(actions, `goworker handle `+taskID+` --note "..."`)
}

// shellBranch quotes a branch name that a shell would not read as one plain word.
func shellBranch(name string) string {
	if !strings.ContainsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._/-", r)
	}) {
		return name
	}
	return "'" + strings.ReplaceAll(name, "'", `'\''`) + "'"
}

// recoverActions inspect an unreconciled interrupted task and reconcile it,
// which releases any hold on its project.
func recoverActions(id string) []string {
	return []string{"goworker recover show " + id, "goworker recover retry " + id, "goworker recover keep " + id, "goworker recover discard " + id}
}

func failureActions(task tasks.Task) []string {
	actions := []string{`goworker handle ` + task.ID + ` --note "..."`}
	if !tasks.IsParallelWorkflow(task.Workflow) {
		actions = append(actions, "goworker resubmit "+task.ID)
	}
	if task.Status == tasks.Interrupted {
		actions = append(actions, "goworker recover show "+task.ID)
	}
	return actions
}
