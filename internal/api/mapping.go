package api

import (
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func wireHub(value storage.HubStatus) client.HubStatus {
	status := client.HubStatus{
		Paused: value.Paused, PausedBy: value.PausedBy, PausedWhy: value.PausedWhy,
		ActiveTasks: value.ActiveTasks, MaxSlots: value.MaxSlots, Queued: value.Queued, Revision: value.Revision,
	}
	if a := value.AutonomyPaused; a != nil {
		status.AutonomyPaused = &client.Autonomy{By: a.By, Why: a.Why}
	}
	status.StartApproval = value.StartApproval
	status.Held = wireHeld(value.Held)
	status.Full = make([]client.FullProject, len(value.Full))
	for i, project := range value.Full {
		status.Full[i] = client.FullProject(project)
	}
	status.Retained = value.Retained
	return status
}

// wireHeld maps held projects, never returning nil.
func wireHeld(held []storage.HeldProject) []client.HeldProject {
	result := make([]client.HeldProject, len(held))
	for i, project := range held {
		result[i] = client.HeldProject{Project: project.Project, Tasks: project.Tasks, NextActions: recoverActions(project.Tasks[0])}
	}
	return result
}

func wireTask(value tasks.Task) client.Task {
	result := client.Task{
		ID: value.ID, Seq: value.Seq, Revision: value.Revision,
		Workflow: value.WorkflowTitle(), Project: value.Project, Inputs: value.Inputs,
		Status: client.TaskStatus(value.Status), Step: value.Step,
		AttemptID: value.AttemptID, Reason: value.Reason, Deduplicated: value.Deduplicated,
		Source: value.Source, ParentID: value.ParentID, BaseTask: value.BaseTaskID, Acceptance: value.Acceptance,
	}
	if value.Delivery != nil && !tasks.IsParallelWorkflow(value.Workflow) {
		result.Delivery = &client.Delivery{Branch: value.Delivery.Branch, Commit: value.Delivery.Commit}
	}
	if !value.HandledAt.IsZero() {
		at := value.HandledAt
		result.Handled, result.HandledAt, result.HandledNote = true, &at, value.HandledNote
	}
	if !value.ResumeAt.IsZero() {
		at := value.ResumeAt
		result.ResumeAt = &at
	}
	return result
}

func wireTaskSteps(steps []storage.StepUsage) []client.TaskStep {
	out := make([]client.TaskStep, 0, len(steps))
	for _, s := range steps {
		out = append(out, client.TaskStep{
			Step: s.Step, StepID: s.StepID, Member: s.Member, Profile: s.Profile, Provider: s.Provider,
			DurationMS: s.Duration.Milliseconds(),
			TokensIn:   s.TokensIn, TokensOut: s.TokensOut, TokensCached: s.Cached, CostMicroUSD: s.CostMicroUSD,
		})
	}
	return out
}

func wireUsage(report reading.UsageReport) client.UsageReport {
	out := client.UsageReport{
		Days:     report.Days,
		Attempts: make([]client.UsageAttempt, 0, len(report.Attempts)),
		Totals:   make([]client.UsageTotal, 0, len(report.Totals)),
		Models:   make([]client.UsageModel, 0, len(report.Models)),
	}
	for _, a := range report.Attempts {
		out.Attempts = append(out.Attempts, client.UsageAttempt{
			TaskID: a.TaskID, Attempt: a.Attempt, Member: a.Member, Profile: a.Profile, Provider: a.Provider,
			StartedAt: a.StartedAt, DurationMS: a.Duration.Milliseconds(),
			TokensIn: a.TokensIn, TokensOut: a.TokensOut, TokensCached: a.Cached, TokensReasoning: a.Reasoning,
			CostMicroUSD: a.CostMicroUSD,
		})
	}
	for _, d := range report.Totals {
		out.Totals = append(out.Totals, client.UsageTotal{
			Day: d.Day, Profile: d.Profile, Provider: d.Provider, Attempts: d.Attempts,
			UnknownAttempts: d.UnknownAttempts, UnknownCostAttempts: d.UnknownCostAttempts,
			TokensIn: d.TokensIn, TokensOut: d.TokensOut, TokensCached: d.Cached, TokensReasoning: d.Reasoning,
			CostMicroUSD: d.CostMicroUSD, DurationMS: d.Duration.Milliseconds(),
		})
	}
	for _, model := range report.Models {
		out.Models = append(out.Models, client.UsageModel{
			Day: model.Day, Provider: model.Provider, Model: model.Model, Members: model.Members, Attempts: model.Attempts,
			UnknownAttempts: model.UnknownAttempts, UnknownOutputAttempts: model.UnknownOutputAttempts,
			UnknownCacheAttempts: model.UnknownCacheAttempts, UnknownCostAttempts: model.UnknownCostAttempts,
			TokensIn: model.TokensIn, TokensOut: model.TokensOut, TokensCached: model.Cached, TokensReasoning: model.Reasoning,
			CostMicroUSD: model.CostMicroUSD, DurationMS: model.DurationMS,
		})
	}
	return out
}

func wireRevision(value tasks.Revision) client.Revision {
	return client.Revision{ID: value.ID, Data: value.Data, Repinned: value.Repinned, RepinConflicts: value.RepinConflicts}
}

// wirePreview keeps an empty list as [], so a program finds every key.
func wirePreview(value hub.Preview) client.ConfigPreview {
	return client.ConfigPreview{
		Active: value.Active, Authority: append([]string{}, value.Authority...), Stops: append([]string{}, value.Stops...),
		Changes: append([]client.ConfigChange{}, wireList(value.Changes, wireConfigChange)...),
	}
}

func wireConfigChange(value hub.PreviewChange) client.ConfigChange {
	return client.ConfigChange{
		Kind: value.Kind, Thing: value.Thing, Name: value.Name, Workflow: value.Workflow, Project: value.Project, Within: value.Within,
		Field: value.Field, Old: value.Old, New: value.New, Permission: value.Permission, Secret: value.Secret,
	}
}

func wireEvent(value tasks.Event, taskID *string) client.Event {
	return client.Event{Seq: value.Seq, TaskID: taskID, Kind: string(value.Kind), Step: value.Step, Data: value.Data, At: value.At}
}

func wireApproval(value tasks.Approval) client.Approval {
	result := client.Approval{
		ID: value.ID, TaskID: value.TaskID, AttemptID: value.AttemptID,
		Step: value.Step, Hash: value.Hash, Subject: value.Subject,
		State: client.ApprovalState(value.State), ExpiresAt: value.Expires,
		Revisions: value.Revisions, MaxRevisions: value.MaxRevisions, Feedback: value.Feedback,
	}
	var action struct {
		Action *client.ApprovalAction `json:"action"`
	}
	if json.Unmarshal(value.Subject, &action) == nil {
		result.Action = action.Action
	}
	var subject tasks.Subject[workflows.StepEvidence]
	if json.Unmarshal(value.Subject, &subject) == nil {
		var findings string
		result.Verdict, findings, _ = workflows.LatestReview(subject.Evidence)
		result.Findings = clipFindings(findings)
		var risk struct {
			Policy  string               `json:"policy"`
			Outcome string               `json:"outcome"`
			Why     []string             `json:"why"`
			Codes   []string             `json:"codes"`
			Facts   []workflows.RiskFact `json:"facts"`
		}
		if len(subject.Risk) > 0 && json.Unmarshal(subject.Risk, &risk) == nil {
			blocked := slices.ContainsFunc(risk.Facts, func(f workflows.RiskFact) bool { return f.Level == workflows.RiskBlock })
			result.Risk = &client.ApprovalRisk{Policy: risk.Policy, Outcome: risk.Outcome, Blocked: blocked, Reasons: risk.Why, Codes: risk.Codes}
		}
	}
	return result
}

// clipFindings cuts reviewer findings to client.MaxReportExcerptBytes on a
// character boundary.
func clipFindings(text string) string {
	if len(text) <= client.MaxReportExcerptBytes {
		return text
	}
	cut := client.MaxReportExcerptBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func wireList[Record, Wire any](values []Record, convert func(Record) Wire) []Wire {
	if values == nil {
		return nil
	}
	result := make([]Wire, len(values))
	for i, value := range values {
		result[i] = convert(value)
	}
	return result
}
