package report

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// stepsOf attributes each member placement to the invocation that used it.
// A member is held for a step and its repairs, so a placement and its wait
// belong to the first invocation after it was recorded; invocations that
// reused the held member show no wait. Within one attempt and step the
// placements and the usage rows are both in invocation order: a placement is
// consumed by the first invocation that started at or after it, and a
// placement without any later invocation shifts nothing. A revision runs in a
// new attempt and so has its own placement.
func stepsOf(rows []storage.StepUsage, events []storage.AuditEvent) []client.ReportStep {
	type slot struct{ attempt, step int }
	// assignment is the part of a member_assigned event that a report shows.
	type assignment struct {
		Member   string `json:"member"`
		WaitedMS int64  `json:"waited_ms"`
	}
	type placement struct {
		at   time.Time
		data assignment
	}
	placed := map[slot][]placement{}
	for _, event := range events {
		if event.Kind != tasks.MemberAssigned {
			continue
		}
		var data assignment
		if json.Unmarshal(event.Data, &data) == nil {
			key := slot{event.Attempt, event.Step}
			placed[key] = append(placed[key], placement{event.At, data})
		}
	}
	steps := make([]client.ReportStep, 0, len(rows))
	next := map[slot]int{}
	for _, row := range rows {
		key := slot{row.Attempt, row.Step}
		step := client.ReportStep{
			Step: row.Step, StepID: row.StepID, Member: row.Member, Profile: row.Profile, Provider: row.Provider, Model: row.Model, Effort: row.Effort,
			DurationMS: row.Duration.Milliseconds(),
			TokensIn:   row.TokensIn, TokensCached: row.Cached, TokensOut: row.TokensOut,
		}
		list, i := placed[key], next[key]
		// The first invocation of a step in an attempt always takes the first
		// placement; later ones take the next only if it was recorded before they started.
		if i < len(list) && (i == 0 || list[i].at.UnixMilli() <= row.StartedAt.UnixMilli()) {
			step.WaitedMS = list[i].data.WaitedMS
			if step.Member == "" {
				step.Member = list[i].data.Member
			}
			next[key] = i + 1
		}
		steps = append(steps, step)
	}
	return steps
}

// readEvents fills checks, repairs, handoffs and out-of-scope notes.
func readEvents(report *client.TaskReport, events []storage.AuditEvent, actionCompletions map[int]bool) {
	lastFailed := -1          // index into report.Checks of the failure the next repair answers
	open := map[int]int{}     // step index -> index into report.Repairs of the repair in flight
	repairOf := map[int]int{} // index into report.Repairs -> index into report.Checks
	for i, event := range events {
		switch event.Kind {
		case tasks.StepDecided:
			var decision client.TaskDecision
			if json.Unmarshal(event.Data, &decision) == nil {
				report.Decisions = append(report.Decisions, decision)
			}
		case tasks.CheckFailed:
			var data struct {
				Step        string                       `json:"step"`
				ExitCode    int                          `json:"exit_code"`
				ScopeResult string                       `json:"scope_result"`
				Failures    []workflows.CheckTestFailure `json:"failures"`
			}
			if json.Unmarshal(event.Data, &data) != nil {
				continue
			}
			check := client.ReportCheck{Step: event.Step, StepID: data.Step, Result: "failed", ExitCode: data.ExitCode, ScopeResult: data.ScopeResult}
			for _, f := range data.Failures {
				check.Failures = append(check.Failures, client.ReportTestFailure{Package: f.Package, Tests: f.Tests})
			}
			report.Checks = append(report.Checks, check)
			lastFailed = len(report.Checks) - 1
		case tasks.CheckPassed:
			var data struct {
				Step string `json:"step"`
			}
			if json.Unmarshal(event.Data, &data) != nil {
				continue
			}
			report.Checks = append(report.Checks, client.ReportCheck{Step: event.Step, StepID: data.Step, Result: "passed"})
			lastFailed = -1
		case tasks.FixAttemptStarted:
			var data struct {
				Step    string `json:"step"`
				Attempt int    `json:"attempt"`
			}
			if json.Unmarshal(event.Data, &data) != nil {
				continue
			}
			report.Repairs = append(report.Repairs, client.ReportRepair{Step: event.Step, StepID: data.Step, Attempt: data.Attempt, State: "incomplete"})
			open[event.Step] = len(report.Repairs) - 1
			if lastFailed >= 0 {
				repairOf[len(report.Repairs)-1] = lastFailed
				report.Repairs[len(report.Repairs)-1].ScopeResult = report.Checks[lastFailed].ScopeResult
				lastFailed = -1
			}
		case tasks.FixAttemptCompleted:
			at, ok := open[event.Step]
			if !ok {
				continue
			}
			delete(open, event.Step)
			repair := &report.Repairs[at]
			repair.State = "completed"
			if check, ok := repairOf[at]; ok {
				report.Checks[check].Repaired = true
			}
			var data workflows.StepEvidence
			if json.Unmarshal(event.Data, &data) != nil || data.Output == "" {
				continue
			}
			repair.Kind, repair.Excerpt, repair.Truncated = excerptOf(report, event.Step, data)
		case tasks.StepCompleted:
			var data workflows.StepEvidence
			if json.Unmarshal(event.Data, &data) != nil || data.Output == "" {
				continue
			}
			if actionCompletions[i] {
				// The actions show the output itself, so only its notes are missing.
				data.Output, _ = evidence.ActionPreview(json.RawMessage(data.Output), math.MaxInt)
				excerptOf(report, event.Step, data)
				continue
			}
			kind, excerpt, truncated := excerptOf(report, event.Step, data)
			report.Handoffs = append(report.Handoffs, client.ReportHandoff{
				Step: event.Step, StepID: data.Step, Kind: kind, Excerpt: excerpt, Truncated: truncated,
			})
		case tasks.AgentNote:
			var data struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(event.Data, &data) != nil {
				continue
			}
			if text := strings.TrimSpace(data.Text); strings.HasPrefix(strings.ToLower(text), "out_of_scope") {
				clipped, _ := clipExcerpt(text)
				report.OutOfScope = append(report.OutOfScope, client.ReportNote{Step: event.Step, Source: "note", Text: clipped})
			}
		}
	}
}

// excerptOf bounds the output of a step and collects the out-of-scope notes of a handoff.
func excerptOf(report *client.TaskReport, step int, data workflows.StepEvidence) (kind, excerpt string, truncated bool) {
	kind = "report"
	if data.Handoff {
		kind = "handoff"
		for _, text := range outOfScopeField(data.Output) {
			report.OutOfScope = append(report.OutOfScope, client.ReportNote{Step: step, Source: "handoff", Text: text})
		}
	}
	excerpt, truncated = clipExcerpt(data.Output)
	return kind, excerpt, truncated
}

// outOfScopeField reads the optional out_of_scope field of a handoff: a string or an array of strings.
func outOfScopeField(handoff string) []string {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(handoff), &fields) != nil {
		return nil
	}
	raw, ok := fields["out_of_scope"]
	if !ok {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one = strings.TrimSpace(one); one != "" {
			return []string{clipText(one)}
		}
		return nil
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil {
		return nil
	}
	var out []string
	for _, text := range many {
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, clipText(text))
		}
	}
	return out
}

// readApprovals lists each approval gate the task reached with its outcome.
func readApprovals(report *client.TaskReport, audit storage.TaskAudit) {
	reasons, deciders := map[string]string{}, map[string]*client.Actor{}
	for _, event := range audit.Events {
		var data struct {
			ApprovalID string        `json:"approval_id"`
			Reason     string        `json:"reason"`
			Actor      *client.Actor `json:"actor"`
		}
		if event.Kind != tasks.EventKind(tasks.AwaitingApproval) && !strings.HasPrefix(string(event.Kind), "approval_") || json.Unmarshal(event.Data, &data) != nil {
			continue
		}
		if data.Reason != "" {
			reasons[data.ApprovalID] = data.Reason
		}
		if data.Actor != nil {
			deciders[data.ApprovalID] = data.Actor
		}
	}
	for _, approval := range audit.Approvals {
		report.Approvals = append(report.Approvals, client.ReportApproval{
			ID: approval.ID, Step: approval.Step, State: client.ApprovalState(approval.State),
			Revisions: approval.Revisions, MaxRevisions: approval.MaxRevisions,
			Feedback: clipText(approval.Feedback), Reason: clipText(reasons[approval.ID]),
			DecidedBy: deciders[approval.ID],
		})
	}
}
