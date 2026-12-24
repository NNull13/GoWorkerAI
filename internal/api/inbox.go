package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// handleInbox lists what needs the operator: a paused autonomy, pending approvals, then open
// failures, then failed deliveries, then triggers that stopped working, then paused tasks. A failure that a newer identical task
// replaced is not listed. It reads existing state only.
func (s *server) handleInbox(w http.ResponseWriter, r *http.Request) {
	inbox, err := s.inbox(r)
	respond(w, inbox, err)
}

func (s *server) inbox(r *http.Request) (client.Inbox, error) {
	ctx := r.Context()
	items := []client.InboxItem{}
	status, err := s.reader.HubStatus(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	if a := status.AutonomyPaused; a != nil {
		items = append(items, client.InboxItem{Kind: client.InboxAutonomyPaused, Reason: a.Why,
			NextActions: []string{"goworker autonomy resume"}})
	}
	approvals, err := s.hub.PendingApprovals(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	for _, approval := range approvals {
		task, err := s.reader.Get(ctx, approval.TaskID)
		if err != nil {
			return client.Inbox{}, err
		}
		steps, err := s.reader.TaskSteps(ctx, task.ID)
		if err != nil {
			return client.Inbox{}, err
		}
		item := inboxItem(client.InboxApproval, task)
		item.ApprovalID, item.Hash, item.Step = approval.ID, approval.Hash, approval.Step
		item.Revisions, item.MaxRevisions = approval.Revisions, approval.MaxRevisions
		review := wireApproval(approval)
		item.Verdict, item.Findings, item.Risk = review.Verdict, review.Findings, review.Risk
		if review.Risk != nil && review.Risk.Blocked {
			item.Reason = workflows.RailBlocked
		}
		if i := slices.IndexFunc(steps, func(u storage.StepUsage) bool { return u.Step == approval.Step }); i >= 0 {
			item.StepID, item.Member = steps[i].StepID, steps[i].Member
		}
		item.NextActions = approvalActions(task.ID, approval, review.Risk)
		items = append(items, item)
	}
	list, err := s.reader.List(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	wire := make([]client.Task, len(list))
	for i, task := range list {
		wire[i] = wireTask(task)
	}
	superseded := client.Superseded(wire)
	// An interrupted task that holds its project stays listed, even if handled
	// or replaced, until it is reconciled.
	holds := map[string]string{}
	for _, held := range status.Held {
		for _, id := range held.Tasks {
			holds[id] = held.Project
		}
	}
	deliveries, err := s.reader.Deliveries(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	var undelivered []client.InboxItem
	var paused, spent []tasks.Task
	for _, task := range list {
		switch {
		case task.Status == tasks.Paused:
			paused = append(paused, task)
		case task.Status == tasks.Waiting:
			events, err := s.reader.Events(ctx, task.ID, tasks.CoordinatorBudgetSpent)
			if err != nil {
				return client.Inbox{}, err
			}
			if len(events) > 0 {
				spent = append(spent, task)
			}
		case holds[task.ID] != "":
			item := inboxItem(client.InboxFailure, task)
			item.Holds, item.NextActions = holds[task.ID], recoverActions(task.ID)
			items = append(items, item)
		case (task.Status == tasks.Failed || task.Status == tasks.Interrupted) && task.HandledAt.IsZero() && !superseded[task.ID]:
			item := inboxItem(client.InboxFailure, task)
			item.NextActions = failureActions(task)
			items = append(items, item)
		case deliveries[task.ID].Kind == tasks.DeliveryFailed:
			failed, err := hub.ReadIntegration(deliveries[task.ID])
			if err != nil {
				return client.Inbox{}, err
			}
			item := inboxItem(client.InboxDelivery, task)
			item.Reason, item.Conflicts = failed.Reason, failed.Conflicts
			item.NextActions = deliveryActions(task.ID, failed)
			undelivered = append(undelivered, item)
		}
	}
	items = append(items, undelivered...)
	failing, err := s.hub.FailingTriggers(ctx)
	if err != nil {
		return client.Inbox{}, err
	}
	for _, trigger := range failing {
		items = append(items, client.InboxItem{Kind: client.InboxTrigger, TriggerID: trigger.State.ID, Workflow: trigger.Workflow,
			Project: trigger.Project, Reason: trigger.State.LastError, NextActions: triggerActions(trigger)})
	}
	// Pauses that wait for the operator have no resume time and come first.
	slices.SortStableFunc(paused, func(a, b tasks.Task) int { return a.ResumeAt.Compare(b.ResumeAt) })
	for _, task := range paused {
		item := inboxItem(client.InboxPaused, task)
		if task.Reason == tasks.PauseBudget {
			// The kind says why it is paused.
			item.Kind, item.Reason = client.InboxBudget, ""
		}
		if task.Reason == tasks.PauseDecisionNeeded {
			if _, item.Question, err = s.hub.Decisions(ctx, task); err != nil {
				return client.Inbox{}, err
			}
			if item.Question != nil {
				item.Step, item.StepID = task.Step, item.Question.Step
			}
		}
		item.NextActions = pauseActions(task, item.Question)
		items = append(items, item)
	}
	for _, task := range spent {
		item := inboxItem(client.InboxCoordinator, task)
		item.Reason = "used every wake; waiting for you"
		item.NextActions = []string{"goworker status " + task.ID, "goworker cancel " + task.ID + " --tree"}
		items = append(items, item)
	}
	return client.Inbox{Items: items}, nil
}

func inboxItem(kind string, task tasks.Task) client.InboxItem {
	var in struct {
		Summary string `json:"summary"`
	}
	_ = json.Unmarshal(task.Inputs, &in)
	wire := wireTask(task)
	return client.InboxItem{
		Kind: kind, TaskID: task.ID, Workflow: task.Workflow, Project: task.Project,
		Summary: in.Summary, Status: wire.Status, Reason: task.Reason, ResumeAt: wire.ResumeAt,
	}
}

func approvalActions(taskID string, approval tasks.Approval, risk *client.ApprovalRisk) []string {
	actions := []string{"goworker approve " + taskID}
	if risk != nil && risk.Blocked {
		// Only a person with a written reason can approve over a rails block.
		actions[0] += ` --reason "..."`
	}
	if approval.Revisions < approval.MaxRevisions {
		actions = append(actions, "goworker request-changes "+taskID+" --feedback -")
	}
	return append(actions, `goworker reject `+taskID+` --reason "..."`)
}

// pauseActions resolves a pause by its reason: a repin for a changed
// configuration, a path for an open decision, a resume after logging in, or a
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
	case tasks.PauseLoginRequired:
		return []string{"goworker resume"}
	case tasks.PauseBudget:
		// It resumes by itself when the next day starts.
		return []string{"goworker cancel " + task.ID}
	default:
		return []string{"goworker resubmit " + task.ID + " --cancel"}
	}
}

// triggerActions show why a trigger fails, or stop it. Most mailboxes that
// fail have a password that the provider revoked.
func triggerActions(trigger hub.TriggerStatus) []string {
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
	return []string{deliver, `goworker handle ` + taskID + ` --note "..."`}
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
// which releases the hold on its project.
func recoverActions(id string) []string {
	return []string{"goworker recover show " + id, "goworker recover retry " + id, "goworker recover keep " + id, "goworker recover discard " + id}
}

func failureActions(task tasks.Task) []string {
	actions := []string{`goworker handle ` + task.ID + ` --note "..."`, "goworker resubmit " + task.ID}
	if task.Status == tasks.Interrupted {
		actions = append(actions, "goworker recover show "+task.ID)
	}
	return actions
}
