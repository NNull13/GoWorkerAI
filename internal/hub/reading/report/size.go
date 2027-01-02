package report

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// overhead is reserved per task for the commas and the "children" and
// "omitted_tasks" members a nested task adds to its parent's document.
const overhead = 64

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
	walk(root, shortenTexts)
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
		nested[i].Children, nested[i].OmittedTasks = children, omitted
	}
	if fits() {
		return
	}
	// Drop the nested tasks; the totals still count them.
	root.OmittedTasks = countNested(root)
	root.Children = nil
	if fits() {
		return
	}
	stripDetail(root)
	for !fits() && len(root.Choices) > 0 {
		dropChoices(root)
	}
	if !fits() {
		root.Brief = ""
	}
}

// walk visits a task and then each one nested in it.
func walk(node *client.TaskReport, visit func(*client.TaskReport)) {
	visit(node)
	for i := range node.Children {
		walk(&node.Children[i], visit)
	}
}

// shortenTexts cuts the free text of one task.
func shortenTexts(n *client.TaskReport) {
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
	for i := range n.Actions {
		action := &n.Actions[i]
		action.Reason, _ = shorten(action.Reason, false)
		action.Output, action.OutputTruncated = shorten(action.Output, action.OutputTruncated)
		for j := range action.Attempts {
			attempt := &action.Attempts[j]
			attempt.Reason, _ = shorten(attempt.Reason, false)
			attempt.Data, attempt.DataTruncated = shorten(attempt.Data, attempt.DataTruncated)
		}
	}
	for i := range n.Choices {
		n.Choices[i].Brief, _ = shorten(n.Choices[i].Brief, false)
		n.Choices[i].Touches, _ = shorten(n.Choices[i].Touches, false)
	}
	n.Brief, _ = shorten(n.Brief, false)
	n.Truncated = true
}

// countNested counts the tasks below node, with those already left out.
func countNested(node *client.TaskReport) int {
	total := node.OmittedTasks
	for i := range node.Children {
		total += 1 + countNested(&node.Children[i])
	}
	return total
}

// dropChoices leaves out the last tenth of the choices, and at least one.
func dropChoices(node *client.TaskReport) {
	dropped := max(len(node.Choices)/10, 1)
	node.OmittedChoices += dropped
	node.Choices = node.Choices[:len(node.Choices)-dropped]
}

// shortTextLimit is the byte length enforceFinalSize cuts excerpts and other
// free text to when a report is too large.
const shortTextLimit = 256

// shorten cuts text to shortTextLimit bytes on a character boundary and
// reports whether it cut.
func shorten(text string, already bool) (string, bool) {
	short, cut := clip(text, shortTextLimit)
	return short, cut || already
}

func marshaledSize(node *client.TaskReport) int {
	raw, err := json.Marshal(node)
	if err != nil {
		return 0
	}
	return len(raw) + overhead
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
		sizes[parents[i]] += overhead
		total += overhead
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
		dropChoices(root)
	}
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
func clipExcerpt(text string) (string, bool) { return clip(text, client.MaxReportExcerptBytes) }

// clip cuts text to limit bytes on a character boundary and reports whether it
// cut.
func clip(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit], true
}
