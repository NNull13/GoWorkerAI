package report

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// WorkKinds are the events that Work reads.
var WorkKinds = []tasks.EventKind{
	tasks.MemberAssigned, tasks.StepCompleted, tasks.CheckPassed, tasks.CheckFailed, tasks.ReviewRevise,
	tasks.ApprovalApproved, tasks.ApprovalRejected, tasks.ApprovalChangesRequested,
}

// workFailures start the reason of a task that failed for its work, and not for
// its setup, its provider or a limit.
var workFailures = []string{"check_failed", "no_changes", "incomplete"}

// workEvent holds what Work reads of the data of its events.
type workEvent struct {
	Member  string      `json:"member"`
	Step    string      `json:"step"`
	Target  string      `json:"target"`
	Actor   tasks.Actor `json:"actor"`
	Handoff bool        `json:"handoff"`
	Output  string      `json:"output"`
}

type workKey struct{ step, member string }

// workCount follows the events of a task to give each member its part.
type workCount struct {
	task     storage.TaskWork
	workflow workflows.Workflow
	work     []client.MemberWork
	index    map[workKey]int
	member   map[string]string // step ID to the member that has it now
	passed   map[workKey]bool
	verdict  map[string]string // step ID of a reviewer to its last verdict
}

// Work lists what each member did in each step of a task that ended, in the
// order of their first run. Steps without a member are left out.
func Work(task storage.TaskWork, workflow workflows.Workflow) []client.MemberWork {
	c := workCount{
		task: task, workflow: workflow,
		index: map[workKey]int{}, member: map[string]string{}, passed: map[workKey]bool{}, verdict: map[string]string{},
	}
	c.usage()
	for _, event := range task.Events {
		var data workEvent
		if json.Unmarshal(event.Data, &data) == nil {
			c.event(event, data)
		}
	}
	for i := range c.work {
		c.work[i].Outcome = c.outcome(c.work[i].StepID)
	}
	return c.work
}

func (c *workCount) usage() {
	title := workTitle(c.task.Task)
	for _, u := range c.task.Steps {
		at := slices.IndexFunc(c.workflow.Steps, func(s workflows.Step) bool { return s.ID == u.StepID })
		if u.Member == "" || at < 0 {
			continue
		}
		key := workKey{u.StepID, u.Member}
		i, ok := c.index[key]
		if !ok {
			i = len(c.work)
			c.index[key] = i
			c.work = append(c.work, client.MemberWork{
				TaskID: c.task.ID, Title: title, Workflow: c.task.Workflow, Status: client.TaskStatus(c.task.Status),
				FinishedAt: c.task.EndedAt, Member: u.Member, Role: c.workflow.Steps[at].Role, StepID: u.StepID,
				Kind: workKind(c.workflow, at), Runs: []client.WorkRuns{}, CostMicroUSD: new(int64),
			})
		}
		w := &c.work[i]
		run := slices.IndexFunc(w.Runs, func(r client.WorkRuns) bool { return r.Provider == u.Provider && r.Model == u.Model })
		if run < 0 {
			run = len(w.Runs)
			w.Runs = append(w.Runs, client.WorkRuns{Provider: u.Provider, Model: u.Model})
		}
		w.Runs[run].N++
		w.DurationMS += u.Duration.Milliseconds()
		if u.CostMicroUSD == nil {
			w.CostMicroUSD = nil
		} else if w.CostMicroUSD != nil {
			*w.CostMicroUSD += *u.CostMicroUSD
		}
	}
}

func workKind(workflow workflows.Workflow, at int) client.WorkKind {
	step := workflow.Steps[at]
	judges := slices.ContainsFunc(workflow.Steps, func(s workflows.Step) bool { return s.Judge != "" && s.Judge == step.ID })
	switch {
	case step.Wake != nil:
		return client.WorkCoordinated
	case step.Rework != nil || judges:
		return client.WorkReviewed
	default:
		return client.WorkMade
	}
}

// of returns the part of the member that has a step now, or nil.
func (c *workCount) of(step string) *client.MemberWork {
	if i, ok := c.index[workKey{step, c.member[step]}]; ok {
		return &c.work[i]
	}
	return nil
}

func (c *workCount) event(event tasks.Event, data workEvent) {
	switch event.Kind {
	case tasks.MemberAssigned:
		if event.Step < len(c.workflow.Steps) {
			c.member[c.workflow.Steps[event.Step].ID] = data.Member
		}
	case tasks.StepCompleted:
		if w := c.of(data.Step); w != nil {
			w.Rounds++
		}
		if data.Handoff {
			c.verdict[data.Step] = handoffVerdict(data.Output)
		}
	case tasks.CheckPassed, tasks.CheckFailed:
		step := c.checked(data.Step)
		w := c.of(step)
		if w == nil {
			return
		}
		w.Checked = true
		key := workKey{step, w.Member}
		if event.Kind == tasks.CheckPassed {
			c.passed[key] = true
		} else if !c.passed[key] {
			w.CheckFailures++
		}
	case tasks.ReviewRevise:
		if w := c.of(data.Target); w != nil {
			w.SentBack.Review++
		}
		if w := c.of(data.Step); w != nil {
			w.ReviewsSentBack++
		}
	case tasks.ApprovalApproved, tasks.ApprovalRejected, tasks.ApprovalChangesRequested:
		c.decided(event, data.Actor.Kind)
	}
}

// checked is the ID of the agent step whose work a check step reads.
func (c *workCount) checked(check string) string {
	at := slices.IndexFunc(c.workflow.Steps, func(s workflows.Step) bool { return s.ID == check })
	if at < 1 || c.workflow.Steps[at-1].Kind != workflows.StepAgent {
		return ""
	}
	return c.workflow.Steps[at-1].ID
}

// decided counts a decision at an approval for who did the work, and for the
// reviewer that a person agreed with or not.
func (c *workCount) decided(event tasks.Event, actor string) {
	if event.Step >= len(c.workflow.Steps) {
		return
	}
	rules := actor == tasks.ActorAuto
	if event.Kind == tasks.ApprovalChangesRequested {
		if target, ok := c.revised(event.Step); ok {
			if w := c.of(target); w != nil && rules {
				w.SentBack.Rules++
			} else if w != nil {
				w.SentBack.Person++
			}
		}
	}
	reviewer := c.reviewer(event.Step)
	w := c.of(reviewer)
	if rules || w == nil || c.verdict[reviewer] != "approve" {
		return
	}
	w.PersonDecided++
	if event.Kind != tasks.ApprovalApproved {
		w.PersonDisagreed++
	}
}

// revised is the last step before an approval that did work and that the approval can send back.
func (c *workCount) revised(gate int) (string, bool) {
	name := c.workflow.Steps[gate].Revise
	for _, step := range slices.Backward(c.workflow.Steps[:gate]) {
		_, ran := c.member[step.ID]
		if step.Kind == workflows.StepAgent && ran && (name == "" || step.ID == name) {
			return step.ID, true
		}
	}
	return "", false
}

// reviewer is the step whose verdict stands next to an approval.
func (c *workCount) reviewer(gate int) string {
	if judge := c.workflow.Steps[gate].Judge; judge != "" {
		return judge
	}
	for _, step := range slices.Backward(c.workflow.Steps[:gate]) {
		if _, ran := c.member[step.ID]; ran && step.Rework != nil {
			return step.ID
		}
	}
	return ""
}

func (c *workCount) outcome(step string) client.WorkOutcome {
	switch c.task.Status {
	case tasks.Succeeded:
		return client.WorkAccepted
	case tasks.TaskRejected:
		return client.WorkNotAccepted
	case tasks.Failed:
		code, _, _ := strings.Cut(c.task.Reason, ":")
		if slices.Contains(workFailures, code) && c.failedStep() == step {
			return client.WorkNotAccepted
		}
	}
	return client.WorkNotCounted
}

// failedStep is the agent step that a failed task stopped at, or whose check failed.
func (c *workCount) failedStep() string {
	if c.task.Step >= len(c.workflow.Steps) {
		return ""
	}
	step := c.workflow.Steps[c.task.Step]
	if step.Kind == workflows.StepCheck {
		return c.checked(step.ID)
	}
	return step.ID
}

func handoffVerdict(output string) string {
	var fields struct {
		Verdict string `json:"verdict"`
	}
	_ = json.Unmarshal([]byte(output), &fields) // A handoff without a verdict has none.
	return fields.Verdict
}

// maxWorkTitle bounds the characters of a title.
const maxWorkTitle = 120

// workTitle names a task by its summary, or by the first line of its first text input.
func workTitle(task tasks.Task) string {
	var inputs map[string]any
	_ = json.Unmarshal(task.Inputs, &inputs) // Admission validated them.
	names := []string{"summary", "brief", "issue", "title", "goal", "prompt", "request"}
	rest := make([]string, 0, len(inputs))
	for name := range inputs {
		rest = append(rest, name)
	}
	slices.Sort(rest)
	for _, name := range append(names, rest...) {
		text, _ := inputs[name].(string)
		line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
		if runes := []rune(line); len(runes) > maxWorkTitle {
			line = string(runes[:maxWorkTitle-1]) + "…"
		}
		if line != "" {
			return line
		}
	}
	return task.Workflow
}
