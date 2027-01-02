// Package report builds the audit report of a task and of the tasks it launched.
package report

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// maxNesting bounds how many generations of child tasks a report nests.
// Deeper descendants still count in the tree totals. The limit stays well below
// the depth at which encoding/json refuses to decode a document.
const maxNesting = 256

// Kinds are the events that Build reads.
var Kinds = []tasks.EventKind{
	tasks.StepCompleted, tasks.CheckFailed, tasks.CheckPassed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted,
	tasks.MemberAssigned, tasks.AgentNote,
	tasks.EventKind(tasks.AwaitingApproval),
	tasks.ApprovalApproved, tasks.ApprovalRejected, tasks.ApprovalExpired, tasks.ApprovalCancelled,
	tasks.ApprovalSuperseded, tasks.ApprovalChangesRequested, tasks.StepDecided,
	tasks.ToolStarted, tasks.StepSkipped,
}

// GoesOn reports whether the step of a task is known to go on when its tool fails.
type GoesOn func(task tasks.Task, step string) bool

// Build turns the tasks of a tree, parents before children, into one
// nested report. Totals always cover the whole tree. The serialized report
// stays under client.MaxReportBytes: when it would not, the detail of the
// latest tasks goes first, then the root's, then whole tasks, and the report
// says so. It asks goesOn only about events that lack the outcome of an action.
func Build(tree []storage.TaskAudit, goesOn GoesOn) client.TaskReport {
	nodes := make([]*client.TaskReport, len(tree))
	index := make(map[string]int, len(tree))
	for i, audit := range tree {
		report := ofTask(audit, goesOn)
		nodes[i] = &report
		index[audit.Task.ID] = i
	}
	children := make([][]int, len(tree))
	parents := make([]int, len(tree))
	depth := make([]int, len(tree))
	for i := 1; i < len(tree); i++ {
		parent := index[tree[i].Task.ParentID]
		parents[i] = parent
		children[parent] = append(children[parent], i)
		depth[i] = depth[parent] + 1
	}
	descendants := make([]int, len(tree))
	for i := len(tree) - 1; i >= 0; i-- {
		node := nodes[i]
		for _, c := range children[i] {
			// Choices cover launches by an agent or workflow step.
			if source := tree[c].Task.Source; source == tasks.SourceWorkflow || strings.HasPrefix(source, "agent") {
				childInputs := stringInputs(tree[c].Task.Inputs)
				node.Choices = append(node.Choices, client.ReportChoice{
					ID: tree[c].Task.ID, Workflow: tree[c].Task.WorkflowTitle(),
					Brief: clipText(childInputs["brief"]), Touches: clipText(childInputs["touches"]),
				})
			}
			node.TreeTotals = addTotals(node.TreeTotals, nodes[c].TreeTotals)
			descendants[i] += 1 + descendants[c]
		}
		if depth[i] >= maxNesting {
			node.OmittedTasks = descendants[i]
		}
	}
	kept := make([]bool, len(tree))
	for i := range kept {
		kept[i] = depth[i] <= maxNesting
	}
	fitToBudget(nodes, kept, parents)
	for i := range slices.Backward(tree) {
		for _, c := range children[i] {
			if kept[c] && depth[i] < maxNesting {
				nodes[i].Children = append(nodes[i].Children, *nodes[c])
			}
		}
	}
	root := *nodes[0]
	enforceFinalSize(&root)
	return root
}

// ofTask reports one task alone: no children and own totals only.
func ofTask(audit storage.TaskAudit, goesOn GoesOn) client.TaskReport {
	task := audit.Task
	inputs := stringInputs(task.Inputs)
	report := client.TaskReport{
		Task: client.ReportTask{
			ID: task.ID, Workflow: task.WorkflowTitle(), Summary: clipText(inputs["summary"]), BoardID: clipText(inputs["board_id"]),
			Status: client.TaskStatus(task.Status), Reason: clipText(task.Reason), ParentID: task.ParentID, Source: clipText(task.Source),
		},
		Brief:      clipText(inputs["brief"]),
		Steps:      []client.ReportStep{},
		Checks:     []client.ReportCheck{},
		Repairs:    []client.ReportRepair{},
		Handoffs:   []client.ReportHandoff{},
		Approvals:  []client.ReportApproval{},
		OutOfScope: []client.ReportNote{},
	}
	if task.Handled() {
		report.Task.Handled, report.Task.HandledNote = true, clipText(task.HandledNote)
	}
	if task.Delivery != nil {
		report.Task.Branch, report.Task.Commit = task.Delivery.Branch, task.Delivery.Commit
	}
	report.Steps = stepsOf(audit.Steps, audit.Events)
	actionCompletions := readActions(&report, audit, goesOn)
	readEvents(&report, audit.Events, actionCompletions)
	if task.Status.Terminal() {
		for i := range report.Repairs {
			if report.Repairs[i].State == "incomplete" {
				report.Repairs[i].State = "failed"
			}
		}
	}
	readApprovals(&report, audit)
	report.Totals = ownTotals(report)
	report.TreeTotals = report.Totals
	return report
}

// stringInputs returns the string-valued fields of a task's inputs.
func stringInputs(raw json.RawMessage) map[string]string {
	var fields map[string]json.RawMessage
	out := map[string]string{}
	if json.Unmarshal(raw, &fields) != nil {
		return out
	}
	for name, value := range fields {
		var text string
		if json.Unmarshal(value, &text) == nil {
			out[name] = text
		}
	}
	return out
}

func ownTotals(report client.TaskReport) client.ReportTotals {
	totals := client.ReportTotals{Tasks: 1, Steps: len(report.Steps), Repairs: len(report.Repairs)}
	for _, check := range report.Checks {
		if check.Result == "failed" {
			totals.FailedChecks++
		}
	}
	for _, step := range report.Steps {
		totals.DurationMS += step.DurationMS
		totals.WaitedMS += step.WaitedMS
		totals.TokensIn = sumKnown(totals.TokensIn, step.TokensIn)
		totals.TokensCached = sumKnown(totals.TokensCached, step.TokensCached)
		totals.TokensOut = sumKnown(totals.TokensOut, step.TokensOut)
	}
	for _, approval := range report.Approvals {
		if approval.State == client.ApprovalChangesRequested {
			totals.Revisions++
		}
	}
	return totals
}

func addTotals(a, b client.ReportTotals) client.ReportTotals {
	return client.ReportTotals{
		Tasks: a.Tasks + b.Tasks, Steps: a.Steps + b.Steps,
		DurationMS: a.DurationMS + b.DurationMS, WaitedMS: a.WaitedMS + b.WaitedMS,
		TokensIn: sumKnown(a.TokensIn, b.TokensIn), TokensCached: sumKnown(a.TokensCached, b.TokensCached),
		TokensOut:    sumKnown(a.TokensOut, b.TokensOut),
		FailedChecks: a.FailedChecks + b.FailedChecks, Repairs: a.Repairs + b.Repairs, Revisions: a.Revisions + b.Revisions,
	}
}

// sumKnown adds two counts. It stays nil only while both are unknown.
func sumKnown(a, b *int64) *int64 {
	if a == nil && b == nil {
		return nil
	}
	var sum int64
	if a != nil {
		sum += *a
	}
	if b != nil {
		sum += *b
	}
	return &sum
}
