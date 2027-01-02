package report

import (
	"encoding/json"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

type actionEvent struct {
	tasks.ActionAnswer
	Step          string              `json:"step"`
	Tool          string              `json:"tool"`
	Destination   string              `json:"destination"`
	DataTruncated bool                `json:"data_truncated"`
	Corrected     bool                `json:"corrected"`
	ApprovalID    string              `json:"approval_id"`
	Actor         *client.Actor       `json:"actor"`
	Reason        string              `json:"reason"`
	Action        *evidence.ActionEnd `json:"action"`
	Output        string              `json:"output"`
	Skipped       bool                `json:"skipped"`
}

type actionState struct {
	row    int
	active bool
	run    int
	permit *actionPermit
}

type actionPermit struct {
	tasks.ActionAnswer
	proposal *tasks.Action
	actor    *client.Actor
}

// readActions follows starts, gates and completions in audit order. A gate
// can end a call without completing the step, and its approval is for the
// next call. It returns the event positions already represented as actions.
func readActions(report *client.TaskReport, audit storage.TaskAudit, goesOn GoesOn) map[int]bool {
	proposals := map[string]*tasks.Action{}
	for _, approval := range audit.Approvals {
		var subject struct {
			Action *tasks.Action `json:"action"`
		}
		if json.Unmarshal(approval.Subject, &subject) == nil && subject.Action != nil {
			proposals[approval.ID] = subject.Action
		}
	}

	states := map[int]*actionState{}
	completed := map[int]bool{}
	workflow := &client.Actor{Kind: tasks.ActorWorkflow}
	for i, event := range audit.Events {
		switch event.Kind {
		case tasks.ToolStarted, tasks.StepCompleted, tasks.StepSkipped,
			tasks.EventKind(tasks.AwaitingApproval), tasks.ApprovalApproved, tasks.ApprovalRejected,
			tasks.ApprovalCancelled, tasks.ApprovalExpired, tasks.ApprovalSuperseded:
		default:
			continue
		}
		var data actionEvent
		if json.Unmarshal(event.Data, &data) != nil {
			continue
		}
		proposal := proposals[data.ApprovalID]
		step, name := data.Step, data.Tool
		switch {
		case proposal != nil:
			step, name = proposal.Step, proposal.Name
		case data.Action != nil:
			name = data.Action.Name
		}

		state := states[event.Step]
		if name != "" && (state == nil || report.Actions[state.row].StepID != step || report.Actions[state.row].Name != name) {
			state = &actionState{row: len(report.Actions)}
			states[event.Step] = state
			report.Actions = append(report.Actions, client.ReportAction{
				Step: event.Step, StepID: step, Name: name, Result: "pending", Attempts: []client.ReportActionAttempt{},
			})
		}
		if state == nil {
			continue
		}
		row := &report.Actions[state.row]
		switch event.Kind {
		case tasks.ToolStarted:
			attempt := client.ReportActionAttempt{
				Result: "uncertain", DecidedBy: workflow, Destination: data.Destination, DataTruncated: data.DataTruncated, Corrected: data.Corrected,
			}
			if len(data.Data) != 0 {
				_ = json.Unmarshal(data.Data, &attempt.Data)
			}
			if state.permit != nil {
				attempt.DecidedBy = state.permit.actor
				if attempt.Data == "" {
					raw := state.permit.proposal.Data
					attempt.Corrected = len(state.permit.Data) > 0
					if attempt.Corrected {
						raw = state.permit.Data
					}
					attempt.Data, attempt.DataTruncated = evidence.ActionPreview(raw, client.MaxReportExcerptBytes)
				}
			}
			row.Attempts = append(row.Attempts, attempt)
			row.Result, row.Reason, row.DecidedBy = attempt.Result, "", attempt.DecidedBy
			row.Output, row.OutputTruncated = "", false
			state.active, state.run, state.permit = true, event.Attempt, nil
		case tasks.EventKind(tasks.AwaitingApproval):
			if proposal == nil {
				continue
			}
			row.Output, row.OutputTruncated = "", false
			if proposal.Why == tasks.AskFailed || proposal.Why == tasks.AskUncertain {
				row.Result, row.Reason = proposal.Why, actionReason(proposal.Detail)
				if proposal.Why == tasks.AskFailed && state.run != event.Attempt {
					state.active = false
				}
				if state.active && proposal.Why == tasks.AskFailed {
					attempt := &row.Attempts[len(row.Attempts)-1]
					if attempt.Data == "" {
						attempt.Data, attempt.DataTruncated = evidence.ActionPreview(proposal.Data, client.MaxReportExcerptBytes)
					}
				}
				finishActionAttempt(row, state)
			} else {
				row.Result, row.Reason, row.DecidedBy = "pending", "", nil
			}
			state.permit = nil
		case tasks.ApprovalApproved:
			if proposal != nil {
				actor := data.Actor
				if actor == nil {
					actor = &client.Actor{Kind: tasks.ActorOperator}
				}
				state.permit = &actionPermit{ActionAnswer: data.ActionAnswer, proposal: proposal, actor: actor}
				row.DecidedBy = actor
			}
		case tasks.ApprovalRejected, tasks.ApprovalCancelled, tasks.ApprovalExpired, tasks.ApprovalSuperseded:
			if proposal != nil {
				row.Result, row.Reason, row.DecidedBy = strings.TrimPrefix(string(event.Kind), "approval_"), actionReason(data.Reason), data.Actor
				state.permit = nil
			}
		case tasks.StepCompleted, tasks.StepSkipped:
			if row.StepID != step || data.Action == nil && (event.Kind != tasks.StepCompleted || !state.active && state.permit == nil) {
				continue
			}
			row.Result, row.Reason = actionOutcome(data, state.permit, func() bool { return goesOn(audit.Task, step) })
			row.Output, row.OutputTruncated = evidence.ActionPreview(json.RawMessage(data.Output), client.MaxReportExcerptBytes)
			if row.Output == "{}" {
				row.Output = ""
			}
			if state.permit != nil {
				row.DecidedBy = state.permit.actor
			} else if !state.active {
				row.DecidedBy = workflow
			}
			finishActionAttempt(row, state)
			state.permit = nil
			completed[i] = true
		}
	}
	if audit.Task.Status.Terminal() {
		for step, state := range states {
			row := &report.Actions[state.row]
			if row.Result == "pending" {
				row.Result, row.DecidedBy = "cancelled", nil
			}
			if state.active && step == audit.Task.Step && audit.Task.Status == tasks.Failed &&
				strings.HasPrefix(audit.Task.Reason, "tool_failed: step "+row.StepID+": ") {
				row.Result, row.Reason = "failed", actionReason(audit.Task.Reason)
				report.Task.Reason = row.Reason
				finishActionAttempt(row, state)
			}
		}
	}
	return completed
}

func finishActionAttempt(row *client.ReportAction, state *actionState) {
	if state.active {
		attempt := &row.Attempts[len(row.Attempts)-1]
		attempt.Result, attempt.Reason = row.Result, row.Reason
		state.active = false
	}
}

// actionOutcome reads how the step ended. Events without an outcome come from
// older versions. Their ok and error fields speak for the step only if it goes
// on after a failure: otherwise they are what the tool returned.
func actionOutcome(data actionEvent, permit *actionPermit, goesOn func() bool) (result, reason string) {
	if data.Action != nil {
		reason := data.Action.Reason
		if reason == "" && (data.Action.Result == "failed" || data.Action.Result == "skipped") {
			_, reason = handedError(data.Output)
		}
		return data.Action.Result, actionReason(reason)
	}
	if data.Skipped {
		return "skipped", ""
	}
	if permit != nil && permit.Answer == tasks.AnswerDone {
		return "done_by_person", ""
	}
	if failed, cause := handedError(data.Output); failed && goesOn() {
		return "failed", actionReason(cause)
	}
	return "done", ""
}

// handedError reads the error that a step that goes on leaves in its handoff.
func handedError(output string) (failed bool, cause string) {
	var answer struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(output), &answer) != nil || answer.OK == nil || *answer.OK {
		return false, ""
	}
	return true, answer.Error
}

func actionReason(text string) string {
	return clipText(evidence.SafeActionText(text))
}
