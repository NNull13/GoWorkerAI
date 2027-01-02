package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// maxCell is how many characters of a free text fit in one line of a view.
const maxCell = 60

func (o output) viewHub(b *strings.Builder, hub client.HubStatus) {
	state := "running"
	if hub.Paused {
		state = "paused" + because(hub.PausedBy, hub.PausedWhy)
	}
	fmt.Fprintf(b, "Daemon: %s\n", state)
	if hub.Disk != nil {
		b.WriteString(hub.Disk.Message + "\n")
	}
	if hub.Revision == nil {
		b.WriteString("No configuration is published.\n")
		o.next(b, "config apply goworker.yaml")
		return
	}
	active := "none"
	if len(hub.ActiveTasks) > 0 {
		active = cell(strings.Join(hub.ActiveTasks, ", "))
	}
	fmt.Fprintf(b, "Running: %s (%d of %d places)\nQueued: %d\n", active, len(hub.ActiveTasks), hub.MaxSlots, hub.Queued)
	if hub.StartApproval {
		b.WriteString("Start approval: on, new tasks of agents and triggers wait for you\n")
	}
	if hub.AutonomyPaused != nil {
		fmt.Fprintf(b, "Autonomy: paused%s\n", because(hub.AutonomyPaused.By, hub.AutonomyPaused.Why))
	}
	o.viewHeld(b, hub.Held)
	o.viewFull(b, hub.Full)
	if hub.Paused {
		o.next(b, "resume")
	}
	o.next(b, "next")
}

func because(by, why string) string {
	var text string
	if by != "" {
		text = " by " + cell(by)
	}
	if why != "" {
		text += ": " + cell(why)
	}
	return text
}

func (o output) viewHeld(b *strings.Builder, held []client.HeldProject) {
	for _, project := range held {
		fmt.Fprintf(b, "Project %s is held until its interrupted work is recovered: %s\n", cell(project.Project), cell(strings.Join(project.Tasks, ", ")))
		o.nextActions(b, project.NextActions)
	}
}

// viewFull says why the tasks of a project stay queued, and which ones wait for
// the person who reads it.
func (o output) viewFull(b *strings.Builder, full []client.FullProject) {
	for _, project := range full {
		fmt.Fprintf(b, "Waiting for a place in project %s: %d. Its places (max_parallel: %d) are taken by: %s\n",
			cell(project.Project), project.Waiting, project.MaxParallel, cell(strings.Join(project.Tasks, ", ")))
		if len(project.AwaitingApproval) > 0 {
			fmt.Fprintf(b, "  waiting for your approval: %s\n", cell(strings.Join(project.AwaitingApproval, ", ")))
			o.next(b, "approvals show "+project.AwaitingApproval[0])
		}
	}
}

// nextActions writes commands that the daemon names, which start with goworker.
func (o output) nextActions(b *strings.Builder, actions []string) {
	for _, action := range actions {
		o.next(b, cell(strings.TrimPrefix(action, "goworker ")))
	}
}

// viewQueued is the answer to a command that starts or moves a task.
func (o output) viewQueued(b *strings.Builder, task client.Task) {
	known := ""
	if task.Deduplicated {
		known = ", and was there already"
	}
	fmt.Fprintf(b, "Task %s is %s%s: %s on %s\n", cell(task.ID), words(string(task.Status)), known, cell(task.Workflow), cell(task.Project))
	o.nextOf(b, task)
}

// nextOf names the commands that make sense for a task where it stands.
func (o output) nextOf(b *strings.Builder, task client.Task) {
	switch task.Status {
	case client.TaskQueued, client.TaskRunning:
		o.next(b, "watch "+task.ID)
	case client.TaskAwaitingApproval:
		o.next(b, "approvals show "+task.ID)
	case client.TaskPaused:
		o.next(b, "next")
	case client.TaskInterrupted:
		o.next(b, "recover show "+task.ID)
	case client.TaskFailed, client.TaskRejected, client.TaskCancelled:
		again := "resubmit " + task.ID
		if task.Resolves != "" {
			again = "resolve " + task.Resolves
		}
		o.next(b, "report "+task.ID, again)
	case client.TaskSucceeded:
		if task.Delivery != nil && (task.Integration == nil || task.Integration.State != client.IntegrationDelivered) {
			o.next(b, "diff "+task.ID, "deliver "+task.ID)
		}
	}
}

func (o output) viewTask(b *strings.Builder, task taskStatus) {
	fmt.Fprintf(b, "Task %s: %s\n", cell(task.ID), words(string(task.Status)))
	w := newTable(b)
	for _, row := range [][2]string{
		{"work", summaryOf(task.Inputs)}, {"workflow", task.Workflow}, {"project", task.Project},
		{"started by", task.Source}, {"part of", task.ParentID}, {"built on", task.BaseTask}, {"resolves", task.Resolves}, {"resolved by", strings.Join(task.ResolvedBy, ", ")},
		{"accepted when", task.Acceptance},
		{"tasks", strings.Join(task.Children, ", ")}, {"resumes", momentOf(task.ResumeAt)}, {"note", task.HandledNote},
	} {
		if row[1] != "" {
			_, _ = fmt.Fprintf(w, "  %s\t%s\n", row[0], clip(row[1], 2*maxCell))
		}
	}
	_ = w.Flush()
	if task.Reason != "" {
		reason := task.Reason
		if task.Status == client.TaskPaused {
			reason = words(reason)
		}
		title := "why"
		if task.Status == client.TaskSucceeded {
			title = "note"
		}
		b.WriteString("  " + title + ":\n")
		block(b, "    ", reason)
	}
	if len(task.Steps) > 0 {
		b.WriteString("\n")
		w = newTable(b)
		_, _ = fmt.Fprintln(w, "STEP\tMEMBER\tTOOL\tTIME\tTOKENS\tCOST")
		for _, step := range task.Steps {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", cell(step.StepID), cell(cmp.Or(step.Member, step.Profile)), cell(step.Provider),
				took(step.DurationMS), tokens(step.TokensIn, step.TokensOut), money(step.CostMicroUSD))
		}
		_ = w.Flush()
	}
	writeDecisions(b, task.Decisions)
	if task.Question != nil {
		b.WriteString("\n")
		printQuestion(b, *task.Question)
	}
	if task.AnswerNeeded != nil {
		b.WriteString("\n")
		writeAgentQuestion(b, *task.AnswerNeeded)
	}
	var next strings.Builder
	o.nextOf(&next, task.Task)
	if next.Len() > 0 {
		b.WriteString("\n" + next.String())
	}
}

func viewTasks(b *strings.Builder, list []client.Task) {
	if len(list) == 0 {
		b.WriteString("No tasks.\n")
		return
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "TASK\tSTATUS\tWORKFLOW\tPROJECT\tWORK")
	for _, task := range list {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", cell(task.ID), statusOf(task), cell(task.Workflow), cell(task.Project), dashEmpty(clip(summaryOf(task.Inputs), maxCell)))
	}
	_ = w.Flush()
}

// statusOf is the status of a task in a list, with what happened after its end.
func statusOf(task client.Task) string {
	switch {
	case task.Integration != nil && task.Integration.State == client.IntegrationDelivered:
		return "delivered"
	case task.Handled:
		return words(string(task.Status)) + ", handled"
	case task.Superseded:
		return words(string(task.Status)) + ", replaced"
	}
	return words(string(task.Status))
}

// summaryOf names a task by its summary or by the first line of its main text.
func summaryOf(raw json.RawMessage) string {
	var inputs map[string]any
	if json.Unmarshal(raw, &inputs) != nil {
		return ""
	}
	if line := tasks.FirstLine(inputs["summary"]); line != "" {
		return line
	}
	_, line := tasks.MainText(inputs)
	return line
}

func (o output) viewWait(b *strings.Builder, wait client.TaskWait) {
	fmt.Fprintf(b, "Task %s: %s\n", cell(wait.ID), words(string(wait.Status)))
	if wait.Reason != "" {
		block(b, "  ", wait.Reason)
	}
	o.nextActions(b, wait.NextActions)
}

func viewAcceptance(b *strings.Builder, result client.Acceptance) {
	switch {
	case !result.Accepted:
		b.WriteString("Nothing changed.\n")
	case len(result.Cancelled) > 0:
		fmt.Fprintf(b, "Cancelled: %s\n", cell(strings.Join(result.Cancelled, ", ")))
	default:
		b.WriteString("Done.\n")
	}
}

func (o output) viewResumed(b *strings.Builder, result client.ResumeResult) {
	if result.Resumed {
		b.WriteString("The daemon starts new work again.\n")
	} else {
		b.WriteString("Nothing changed.\n")
	}
	o.viewHeld(b, result.Held)
}

func (o output) viewAutonomy(b *strings.Builder, result client.AutonomyResult) {
	if !result.Paused {
		b.WriteString("Work that nobody watches goes on again.\n")
		return
	}
	b.WriteString("Work that nobody watches is paused.\n")
	o.next(b, "autonomy resume")
}

func (o output) viewApprovals(b *strings.Builder, approvals []client.Approval) {
	if len(approvals) == 0 {
		b.WriteString("No work waits for your approval.\n")
		return
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "APPROVAL\tTASK\tREVIEWER\tEXPIRES")
	for _, approval := range approvals {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", cell(approval.ID), cell(approval.TaskID), dashEmpty(cell(approval.Verdict)), moment(approval.ExpiresAt))
	}
	_ = w.Flush()
	o.next(b, "approvals show "+approvals[0].TaskID)
}

func viewApproval(b *strings.Builder, approval client.Approval) {
	fmt.Fprintf(b, "Approval %s of task %s: %s\n", cell(approval.ID), cell(approval.TaskID), words(string(approval.State)))
	if approval.State == client.ApprovalPending {
		fmt.Fprintf(b, "  expires %s\n", moment(approval.ExpiresAt))
	}
	if approval.Action != nil {
		writeAction(b, "  ", *approval.Action, nil)
	}
	if approval.Verdict != "" {
		fmt.Fprintf(b, "  reviewer verdict: %s\n", cell(approval.Verdict))
	}
	if strings.TrimSpace(approval.Findings) != "" {
		b.WriteString("  findings:\n")
		block(b, "    ", approval.Findings)
	}
	if approval.Risk != nil && len(approval.Risk.Reasons) > 0 {
		b.WriteString("  why a person decides:\n")
		for _, reason := range approval.Risk.Reasons {
			block(b, "    ", reason)
		}
	}
	if approval.Risk != nil && approval.Risk.Blocked {
		b.WriteString("  the rails block this change: approving it needs --reason\n")
	}
	if approval.Feedback != "" {
		b.WriteString("  changes requested:\n")
		block(b, "    ", approval.Feedback)
	}
}

func viewIntegration(b *strings.Builder, result client.Integration) {
	switch result.State {
	case client.IntegrationDelivered:
		fmt.Fprintf(b, "Delivered into %s (commit %.7s)\n", cell(result.Into), result.Commit)
	case client.IntegrationPending:
		fmt.Fprintf(b, "The work merges cleanly into %s. Nothing was changed and the project check did not run.\n", cell(result.Into))
	default:
		fmt.Fprintf(b, "Delivery into %s: %s\n", dashEmpty(cell(result.Into)), words(result.State))
	}
	if result.Reason != "" {
		block(b, "  ", result.Reason)
	}
	if len(result.Conflicts) > 0 {
		b.WriteString("  conflicts:\n")
		for _, file := range result.Conflicts {
			block(b, "    ", file)
		}
	}
}

func viewUsage(b *strings.Builder, report client.UsageReport) {
	if len(report.Totals) == 0 {
		fmt.Fprintf(b, "No agent ran in the last %d days.\n", report.Days)
		return
	}
	sum := client.UsageTotal{Day: "TOTAL"}
	for _, t := range report.Totals {
		sum.Attempts += t.Attempts
		sum.UnknownAttempts += t.UnknownAttempts
		sum.UnknownCostAttempts += t.UnknownCostAttempts
		sum.TokensIn += t.TokensIn
		sum.TokensCached += t.TokensCached
		sum.TokensOut += t.TokensOut
		sum.CostMicroUSD += t.CostMicroUSD
		sum.DurationMS += t.DurationMS
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "DAY\tPROFILE\tTOOL\tRUNS\tTIME\tIN\tCACHED\tOUT\tCOST")
	for _, t := range append(slices.Clip(report.Totals), sum) {
		in, cached, out, cost := "-", "-", "-", "-"
		if t.UnknownAttempts < t.Attempts {
			in, cached, out = strconv.FormatInt(t.TokensIn, 10), strconv.FormatInt(t.TokensCached, 10), strconv.FormatInt(t.TokensOut, 10)
		}
		if t.UnknownCostAttempts < t.Attempts {
			cost = money(&t.CostMicroUSD)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n", cell(t.Day), cell(t.Profile), cell(t.Provider), t.Attempts, took(t.DurationMS), in, cached, out, cost)
	}
	_ = w.Flush()
	if sum.UnknownAttempts > 0 || sum.UnknownCostAttempts > 0 {
		fmt.Fprintf(b, "Not counted: %d runs without tokens, %d without a cost.\n", sum.UnknownAttempts, sum.UnknownCostAttempts)
	}
}

func viewStorage(b *strings.Builder, stats client.StorageStats) {
	fmt.Fprintf(b, "Run data: %s in %d files\n  can be deleted: %s\n  in use: %s\n",
		size(stats.TotalBytes), stats.FileCount, size(stats.EligibleBytes), size(stats.ProtectedBytes))
}

func viewPruned(b *strings.Builder, result client.PruneResult) {
	verb := "Deleted"
	if result.DryRun {
		verb = "Would delete"
	}
	fmt.Fprintf(b, "%s %d files (%s). Left: %s\n", verb, result.PrunedCount, size(result.PrunedBytes), size(result.RemainingBytes))
}

func viewTriggers(b *strings.Builder, triggers []client.Trigger) {
	if len(triggers) == 0 {
		b.WriteString("The configuration has no triggers.\n")
		return
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "TRIGGER\tSOURCE\tWORKFLOW\tPROJECT\tSTATE\tNEXT")
	for _, t := range triggers {
		state := "on"
		switch {
		case t.Paused:
			state = "paused"
		case t.Failing:
			state = "failing"
		}
		next := t.NextAt
		if next == nil {
			next = t.NextPollAt
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", cell(t.ID), cell(t.Source), cell(t.Workflow), cell(t.Project), state, dashEmpty(momentOf(next)))
	}
	_ = w.Flush()
	for _, t := range triggers {
		if t.LastError != "" {
			fmt.Fprintf(b, "%s: %s\n", cell(t.ID), cell(t.LastError))
		}
	}
}

func viewTrial(b *strings.Builder, items []client.TriggerTrialItem) {
	if len(items) == 0 {
		b.WriteString("The trigger finds nothing now.\n")
		return
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "ITEM\tWHEN\tSTARTS A TASK\tTITLE")
	for _, item := range items {
		starts := "yes"
		if !item.Starts {
			starts = "no: " + words(cmp.Or(item.Detail, item.Reason))
		}
		if item.TaskID != "" {
			starts += " (" + cell(item.TaskID) + ")"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", cell(item.Item), dashEmpty(momentOf(item.At)), starts, dashEmpty(clip(item.Title, maxCell)))
	}
	_ = w.Flush()
}

func viewEvents(b *strings.Builder, events []client.Event) {
	if len(events) == 0 {
		b.WriteString("Nothing happened yet.\n")
	}
	for _, event := range events {
		b.WriteString(eventLine(event, "2006-01-02 15:04:05"))
	}
}

// eventLine is one event of a task or of a trigger. It is empty for the events
// that only programs need.
func eventLine(event client.Event, layout string) string {
	var data struct {
		StepID  string   `json:"step_id"`
		Step    any      `json:"step"`
		Member  string   `json:"member"`
		Text    string   `json:"text"`
		Tool    string   `json:"tool"`
		Reason  string   `json:"reason"`
		Error   string   `json:"error"`
		Verdict string   `json:"verdict"`
		Task    string   `json:"task_id"`
		Tasks   []string `json:"tasks"`
	}
	_ = json.Unmarshal(event.Data, &data)
	step, _ := data.Step.(string)
	step = cmp.Or(data.StepID, step)
	text := words(event.Kind)
	switch tasks.EventKind(event.Kind) {
	case tasks.AgentSession, tasks.AgentUsage, tasks.AgentToolResult:
		return ""
	case tasks.TasksSent:
		data.Text = strings.Join(data.Tasks, ", ")
	case tasks.AgentMessage:
		text = "says"
	case tasks.AgentToolCall:
		text, data.Text = "uses "+cell(data.Tool), callText(data.Text)
	}
	line := event.At.Local().Format(layout) + "  "
	if step != "" {
		line += cell(step) + "  "
	}
	line += text
	if data.Member != "" {
		line += " to " + cell(data.Member)
	}
	if data.Task != "" {
		line += " " + cell(data.Task)
	}
	if detail := cmp.Or(tasks.FirstLine(data.Text), tasks.FirstLine(data.Reason), tasks.FirstLine(data.Error), data.Verdict); detail != "" {
		line += ": " + clip(strings.Join(strings.Fields(detail), " "), 2*maxCell)
	}
	return line + "\n"
}

// callText is what an agent gave a tool. A lone command or path is shown as it
// is, without the JSON around it.
func callText(text string) string {
	var input map[string]any
	if json.Unmarshal([]byte(text), &input) != nil {
		return text
	}
	for _, name := range []string{"command", "file_path", "path", "pattern"} {
		if line := tasks.FirstLine(input[name]); line != "" {
			return line
		}
	}
	return text
}

func viewTokens(b *strings.Builder, tokens []client.Token) {
	if len(tokens) == 0 {
		b.WriteString("No tokens.\n")
		return
	}
	w := newTable(b)
	_, _ = fmt.Fprintln(w, "TOKEN\tSCOPE\tSTATE\tEXPIRES")
	for _, token := range tokens {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", cell(token.Name), cell(token.Scope), cell(token.State), moment(token.ExpiresAt))
	}
	_ = w.Flush()
}

func viewIdentity(b *strings.Builder, identity client.Identity) {
	fmt.Fprintf(b, "%s, with the scope %s\n", cell(identity.Actor.String()), cell(identity.Scope))
	if identity.ExpiresAt != nil {
		fmt.Fprintf(b, "  expires %s\n", moment(*identity.ExpiresAt))
	}
}

func viewRecovery(b *strings.Builder, recovery client.Recovery) {
	changes := "not known"
	switch {
	case recovery.ChangesError != "":
		changes += ": " + cell(recovery.ChangesError)
	case recovery.HasChanges != nil && *recovery.HasChanges:
		changes = "yes"
	case recovery.HasChanges != nil:
		changes = "no"
	}
	w := newTable(b)
	for _, row := range [][2]string{
		{"workspace", dashEmpty(cell(recovery.Workspace))}, {"has changes", changes},
		{"processes", dashEmpty(cell(recovery.ProcessGroup))}, {"recovered", yesNo(recovery.Reconciled)},
		{"you can", dashEmpty(cell(strings.Join(recovery.Actions, ", ")))},
	} {
		_, _ = fmt.Fprintf(w, "%s\t%s\n", row[0], row[1])
	}
	_ = w.Flush()
}

func (o output) viewRecovered(b *strings.Builder, result client.RecoveryResult) {
	if !result.Accepted {
		b.WriteString("Nothing changed.\n")
		return
	}
	b.WriteString("Recovered.\n")
	if result.Branch != "" {
		fmt.Fprintf(b, "  the work is on branch %s (commit %.7s)\n", cell(result.Branch), result.Commit)
	}
	if result.TaskID != "" {
		o.next(b, "watch "+cell(result.TaskID))
	}
}

// words is a code such as awaiting_approval as people write it.
func words(code string) string { return strings.ReplaceAll(cell(code), "_", " ") }

// clip makes text safe for one line and cuts it at limit characters.
func clip(text string, limit int) string {
	text = cell(text)
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit-1]) + "…"
}

func moment(at time.Time) string { return at.Local().Format("2006-01-02 15:04") }

func momentOf(at *time.Time) string {
	if at == nil {
		return ""
	}
	return moment(*at)
}

func took(ms int64) string {
	return (time.Duration(ms) * time.Millisecond).Round(time.Second).String()
}

func tokens(in, out *int64) string {
	if in == nil && out == nil {
		return "-"
	}
	return formatCount(in) + " in, " + formatCount(out) + " out"
}

// money shows an unknown cost as a dash, not as zero.
func money(microUSD *int64) string {
	if microUSD == nil {
		return "-"
	}
	return fmt.Sprintf("$%.2f", float64(*microUSD)/1e6)
}

func size(bytes int64) string {
	value, unit := float64(bytes), "B"
	for _, next := range []string{"KB", "MB", "GB"} {
		if value < 1024 {
			break
		}
		value, unit = value/1024, next
	}
	if unit == "B" {
		return strconv.FormatInt(bytes, 10) + " B"
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + unit
}
