package hub

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxReportNesting bounds how many generations of child tasks a report nests.
// Deeper descendants still count in the tree totals. The limit stays well below
// the depth at which encoding/json refuses to decode a document.
const maxReportNesting = 256

// reportKinds are the audit events a report reads.
var reportKinds = []tasks.EventKind{
	tasks.StepCompleted, tasks.CheckFailed, tasks.CheckPassed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted,
	tasks.MemberAssigned, tasks.AgentNote,
	tasks.EventKind(tasks.AwaitingApproval),
	tasks.ApprovalApproved, tasks.ApprovalRejected, tasks.ApprovalExpired, tasks.ApprovalCancelled,
	tasks.ApprovalSuperseded, tasks.ApprovalChangesRequested, tasks.StepDecided,
}

// Report builds the audit report of a task and, recursively, the tasks it
// launched. Every task of the tree is read from one snapshot of the store.
func (h *Hub) Report(ctx context.Context, id string) (client.TaskReport, error) {
	tree, err := h.db.ReportTree(ctx, id, reportKinds...)
	if err != nil {
		return client.TaskReport{}, err
	}
	return assembleReport(tree), nil
}

// reportOverhead is reserved per task for the commas and the "children" and
// "omitted_tasks" members a nested task adds to its parent's document.
const reportOverhead = 64

// assembleReport turns the tasks of a tree, parents before children, into one
// nested report. Totals always cover the whole tree. The serialized report
// stays under client.MaxReportBytes: when it would not, the detail of the
// latest tasks goes first, then the root's, then whole tasks, and the report
// says so.
func assembleReport(tree []storage.TaskAudit) client.TaskReport {
	nodes := make([]*client.TaskReport, len(tree))
	index := make(map[string]int, len(tree))
	for i, audit := range tree {
		report := taskReport(audit)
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
			// Choices are what the coordinator launched; a recovery retry is
			// the operator's replacement of an interrupted task.
			if strings.HasPrefix(tree[c].Task.Source, "agent") {
				childInputs := stringInputs(tree[c].Task.Inputs)
				node.Choices = append(node.Choices, client.ReportChoice{
					ID: tree[c].Task.ID, Workflow: tree[c].Task.Workflow,
					Brief: clipText(childInputs["brief"]), Touches: clipText(childInputs["touches"]),
				})
			}
			node.TreeTotals = addTotals(node.TreeTotals, nodes[c].TreeTotals)
			descendants[i] += 1 + descendants[c]
		}
		if depth[i] >= maxReportNesting {
			node.OmittedTasks = descendants[i]
		}
	}
	kept := make([]bool, len(tree))
	for i := range kept {
		kept[i] = depth[i] <= maxReportNesting
	}
	fitToBudget(nodes, kept, parents)
	for i := len(tree) - 1; i >= 0; i-- {
		for _, c := range children[i] {
			if kept[c] && depth[i] < maxReportNesting {
				nodes[i].Children = append(nodes[i].Children, *nodes[c])
			}
		}
	}
	root := *nodes[0]
	enforceFinalSize(&root)
	return root
}

// enforceFinalSize checks the limit against the serialized report as it will
// be sent, children and choices included, and trims it deterministically if
// the per-task estimate was not enough: first every excerpt, then the detail
// of every nested task from the latest, then the nested tasks themselves, then
// the root's detail and choices. Whatever is cut sets truncated.
func enforceFinalSize(root *client.TaskReport) {
	fits := func() bool { return marshaledSize(root) <= client.MaxReportBytes }
	root.Truncated = treeTruncated(root)
	if fits() {
		return
	}
	root.Truncated = true
	walk := func(node *client.TaskReport, visit func(*client.TaskReport)) {
		var rec func(*client.TaskReport)
		rec = func(n *client.TaskReport) {
			visit(n)
			for i := range n.Children {
				rec(&n.Children[i])
			}
		}
		rec(node)
	}
	walk(root, func(n *client.TaskReport) {
		for i := range n.Handoffs {
			n.Handoffs[i].Excerpt, n.Handoffs[i].Truncated = shorten(n.Handoffs[i].Excerpt, n.Handoffs[i].Truncated)
		}
		for i := range n.Repairs {
			n.Repairs[i].Excerpt, n.Repairs[i].Truncated = shorten(n.Repairs[i].Excerpt, n.Repairs[i].Truncated)
		}
		for i := range n.OutOfScope {
			n.OutOfScope[i].Text, _ = shorten(n.OutOfScope[i].Text, false)
		}
		for i := range n.Approvals {
			n.Approvals[i].Feedback, _ = shorten(n.Approvals[i].Feedback, false)
			n.Approvals[i].Reason, _ = shorten(n.Approvals[i].Reason, false)
		}
		for i := range n.Choices {
			n.Choices[i].Brief, _ = shorten(n.Choices[i].Brief, false)
			n.Choices[i].Touches, _ = shorten(n.Choices[i].Touches, false)
		}
		n.Brief, _ = shorten(n.Brief, false)
		n.Truncated = true
	})
	if fits() {
		return
	}
	// Strip nested tasks, deepest and latest first.
	var nested []*client.TaskReport
	walk(root, func(n *client.TaskReport) {
		if n != root {
			nested = append(nested, n)
		}
	})
	for i := len(nested) - 1; i >= 0 && (i%16 != 0 || !fits()); i-- {
		omitted, children := nested[i].OmittedTasks, nested[i].Children
		stripDetail(nested[i])
		nested[i].Truncated, nested[i].Children, nested[i].OmittedTasks = true, children, omitted
	}
	if fits() {
		return
	}
	// Drop the nested tasks; the totals still count them.
	var count func(*client.TaskReport) int
	count = func(n *client.TaskReport) int {
		total := n.OmittedTasks
		for i := range n.Children {
			total += 1 + count(&n.Children[i])
		}
		return total
	}
	root.OmittedTasks = count(root)
	root.Children = nil
	if fits() {
		return
	}
	stripDetail(root)
	root.Truncated = true
	for !fits() && len(root.Choices) > 0 {
		cut := max(len(root.Choices)/10, 1)
		root.OmittedChoices += cut
		root.Choices = root.Choices[:len(root.Choices)-cut]
	}
	if !fits() {
		root.Brief = ""
	}
}

// shortTextLimit is the byte length enforceFinalSize cuts excerpts and other
// free text to when a report is too large.
const shortTextLimit = 256

// shorten cuts text to shortTextLimit bytes on a character boundary and
// reports whether it cut.
func shorten(text string, already bool) (string, bool) {
	if len(text) <= shortTextLimit {
		return text, already
	}
	cut := shortTextLimit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}

func marshaledSize(node *client.TaskReport) int {
	raw, err := json.Marshal(node)
	if err != nil {
		return 0
	}
	return len(raw) + reportOverhead
}

// stripDetail keeps a task's row and totals and drops the rest of its evidence.
func stripDetail(node *client.TaskReport) {
	*node = client.TaskReport{
		Task: node.Task, Totals: node.Totals, TreeTotals: node.TreeTotals, OmittedTasks: node.OmittedTasks, DetailOmitted: true, Truncated: true,
		Brief: node.Brief, Choices: node.Choices, OmittedChoices: node.OmittedChoices,
		Steps: []client.ReportStep{}, Checks: []client.ReportCheck{}, Repairs: []client.ReportRepair{},
		Handoffs: []client.ReportHandoff{}, Approvals: []client.ReportApproval{}, OutOfScope: []client.ReportNote{},
	}
}

// fitToBudget shrinks the report until the sum of the task documents, which
// bounds the serialized tree, fits client.MaxReportBytes. kept marks the tasks
// the report lists; tasks it drops are counted in their parent's omitted_tasks.
func fitToBudget(nodes []*client.TaskReport, kept []bool, parents []int) {
	sizes := make([]int, len(nodes))
	total := 0
	for i, node := range nodes {
		if kept[i] {
			sizes[i] = marshaledSize(node)
			total += sizes[i]
		}
	}
	shrink := func(i int, change func(*client.TaskReport)) {
		change(nodes[i])
		size := marshaledSize(nodes[i])
		total += size - sizes[i]
		sizes[i] = size
	}
	if total <= client.MaxReportBytes {
		return
	}
	// A root that cannot fit by itself loses its detail before anyone else does.
	if sizes[0] > client.MaxReportBytes {
		shrink(0, stripDetail)
	}
	for i := len(nodes) - 1; i > 0 && total > client.MaxReportBytes; i-- {
		if kept[i] {
			shrink(i, func(n *client.TaskReport) { n.Choices = nil; n.Brief = ""; stripDetail(n) })
		}
	}
	if total > client.MaxReportBytes {
		shrink(0, stripDetail)
	}
	for i := len(nodes) - 1; i > 0 && total > client.MaxReportBytes; i-- {
		if !kept[i] {
			continue
		}
		kept[i] = false
		nodes[parents[i]].OmittedTasks += 1 + nodes[i].OmittedTasks
		total -= sizes[i]
		// The parent only gains an omitted_tasks count; re-measuring it would
		// serialize its whole document again for every dropped task.
		sizes[parents[i]] += reportOverhead
		total += reportOverhead
	}
	if total <= client.MaxReportBytes {
		return
	}
	// Only the root is left, and its choices are what is too large.
	root := nodes[0]
	for i := range root.Choices {
		root.Choices[i].Brief, root.Choices[i].Touches = "", ""
	}
	for len(root.Choices) > 0 && marshaledSize(root)+total-sizes[0] > client.MaxReportBytes {
		cut := max(len(root.Choices)/10, 1)
		root.OmittedChoices += cut
		root.Choices = root.Choices[:len(root.Choices)-cut]
	}
}

// taskReport reports one task alone: no children and own totals only.
func taskReport(audit storage.TaskAudit) client.TaskReport {
	task := audit.Task
	inputs := stringInputs(task.Inputs)
	report := client.TaskReport{
		Task: client.ReportTask{
			ID: task.ID, Workflow: task.Workflow, Summary: clipText(inputs["summary"]), BoardID: clipText(inputs["board_id"]),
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
	report.Steps = reportSteps(audit.Steps, audit.Events)
	readEvents(&report, audit.Events)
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

// reportSteps attributes each member placement to the invocation that used it.
// A member is held for a step and its repairs, so a placement and its wait
// belong to the first invocation after it was recorded; invocations that
// reused the held member show no wait. Within one attempt and step the
// placements and the usage rows are both in invocation order: a placement is
// consumed by the first invocation that started at or after it, and a
// placement without any later invocation shifts nothing. A revision runs in a
// new attempt and so has its own placement.
func reportSteps(rows []storage.StepUsage, events []storage.AuditEvent) []client.ReportStep {
	type slot struct{ attempt, step int }
	type placement struct {
		at   time.Time
		data memberAssignment
	}
	placed := map[slot][]placement{}
	for _, event := range events {
		if event.Kind != tasks.MemberAssigned {
			continue
		}
		var data memberAssignment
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
			Step: row.Step, StepID: row.StepID, Member: row.Member, Profile: row.Profile, Provider: row.Provider, Model: row.Model,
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
func readEvents(report *client.TaskReport, events []storage.AuditEvent) {
	lastFailed := -1          // index into report.Checks of the failure the next repair answers
	open := map[int]int{}     // step index -> index into report.Repairs of the repair in flight
	repairOf := map[int]int{} // index into report.Repairs -> index into report.Checks
	for _, event := range events {
		switch event.Kind {
		case tasks.StepDecided:
			if decision, err := wireDecision(event.Data); err == nil {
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
			kind, excerpt, truncated := excerptOf(report, event.Step, data)
			report.Handoffs = append(report.Handoffs, client.ReportHandoff{
				Step: event.Step, StepID: data.Step, Kind: kind, Excerpt: excerpt, Truncated: truncated,
			})
		case tasks.AgentNote:
			var data agentNoteRecord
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

// treeTruncated reports whether any task of the tree lost detail, nested tasks
// or choices, so the root flag alone says the report is partial.
func treeTruncated(node *client.TaskReport) bool {
	if node.Truncated || node.OmittedTasks > 0 || node.OmittedChoices > 0 || node.DetailOmitted {
		return true
	}
	for i := range node.Children {
		if treeTruncated(&node.Children[i]) {
			return true
		}
	}
	return false
}

func clipText(text string) string {
	clipped, _ := clipExcerpt(text)
	return clipped
}

// clipExcerpt cuts text to client.MaxReportExcerptBytes on a character boundary.
func clipExcerpt(text string) (string, bool) {
	if len(text) <= client.MaxReportExcerptBytes {
		return text, false
	}
	cut := client.MaxReportExcerptBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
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
