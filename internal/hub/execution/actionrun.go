package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/actions"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// maxActionDetail bounds why an action asks, in words.
const maxActionDetail = 1000

// maxActionDestination bounds where an action goes, so its data still fits the event.
const maxActionDestination = 200

// actionRun is one try of an action step.
type actionRun struct {
	*TaskRun
	step     workflows.Step
	index    int
	tool     workflows.Tool
	snapshot string
	diff     []byte
	// proposal is the action as a person would see it.
	proposal tasks.Action
	permit   *evidence.Permit
}

// act carries out the action of the step at position index, or asks a person
// first. What fails or may have happened asks again, and the steps before it are
// never repeated.
func (r *TaskRun) act(ctx context.Context, step workflows.Step, index int) (int, tasks.Status, error) {
	a := actionRun{TaskRun: r, step: step, index: index}
	var ok bool
	if a.tool, ok = r.Cfg.ActionByName(step.Tool); !ok {
		return 0, "", fmt.Errorf("step %s: there is no action %q", step.ID, step.Tool)
	}
	var err error
	if a.snapshot, a.diff, err = r.Tree.Snapshot(ctx); err != nil {
		return 0, "", fmt.Errorf("capture workspace: %w", err)
	}
	if permit := r.evidence.Permit; permit != nil && permit.Action.Step == step.ID {
		a.permit = permit
		switch permit.Answer.Answer {
		case tasks.AnswerSkip:
			return a.finish(ctx, nil, errors.New("a person left the action out"), true)
		case tasks.AnswerDone:
			return a.finish(ctx, nil, nil, false)
		}
	}
	return a.run(ctx)
}

func (a *actionRun) run(ctx context.Context) (int, tasks.Status, error) {
	step := a.step
	data, err := step.ToolInput(a.tool, a.task.ID, a.task.Project, a.task.Inputs, a.evidence.Latest)
	var missing *workflows.MissingError
	if err != nil && !errors.As(err, &missing) {
		return 0, "", fmt.Errorf("step %s: %w", step.ID, err)
	}
	a.proposal = tasks.Action{Step: step.ID, Name: a.tool.Name, Kind: a.tool.Kind, About: a.tool.Description, Data: data, Done: a.done(), Next: a.next()}
	for _, field := range a.tool.Inputs {
		if !field.Optional {
			a.proposal.Required = append(a.proposal.Required, field.Name)
		}
	}
	builtin := a.tool.Kind == workflows.KindBuiltin
	cut := a.evidence.Started == step.ID
	interrupted := cut && !builtin
	if missing != nil && a.permit == nil && !interrupted {
		return a.ask(ctx, tasks.AskFailed, missing.Error())
	}
	job := actions.Job{Task: a.task, Tree: a.Tree, Name: a.tool.Name, Changed: len(a.diff) > 0,
		Retry: cut || a.permit != nil && a.permit.Retry, Pushed: a.evidence.Pushed, RecordPush: a.recordPush}
	// A built-in action goes on from what a person approved for the try that was cut.
	approved := a.permit
	if approved == nil && builtin && cut {
		approved = a.evidence.StartedWith
	}
	if builtin && missing == nil {
		plan, err := a.Runner.Actions.Plan(ctx, job, data)
		if err != nil {
			return a.failed(ctx, err)
		}
		a.proposal.Data, a.proposal.Target, a.proposal.Fixed = plan.Data, plan.Target, plan.Fixed
		if plan.Empty != "" {
			return a.finish(ctx, nil, errors.New(plan.Empty), true)
		}
		if plan.Result != nil {
			return a.finish(ctx, plan.Result, nil, false)
		}
		if plan.Problem != nil && approved == nil {
			return a.failed(ctx, plan.Problem)
		}
	}
	corrected := false
	if approved != nil {
		if !bytes.Equal(approved.SourceData, a.proposal.Data) || !a.proposal.Target.Same(approved.SourceTarget) {
			return a.ask(ctx, tasks.AskChanged, "")
		}
		a.proposal.Data = approved.Data()
		corrected = !bytes.Equal(approved.SourceData, a.proposal.Data)
		if builtin && missing == nil && !a.proposal.Fixed {
			// A person reads the target of the corrected data. What is wrong with that
			// data fails the try itself, which keeps it for the next one.
			if replanned, err := a.Runner.Actions.Plan(ctx, job, a.proposal.Data); err == nil {
				a.proposal.Target = replanned.Target
			}
		}
	}
	actor := tasks.ActorWorkflow
	switch {
	case a.permit != nil:
		actor = tasks.ActorOperator
	case interrupted:
		if started := a.evidence.StartedWith; started != nil {
			a.proposal.Data = started.Data()
		}
		return a.ask(ctx, tasks.AskUncertain, "the work stopped while it was in use")
	default:
		if why, detail := a.whyAsk(ctx); why != "" {
			return a.ask(ctx, why, detail)
		}
	}
	callCtx, destination := a.destination(ctx)
	if err := a.recordStart(ctx, a.index, evidence.ActionStart{Step: step.ID, Tool: a.tool.Name, Destination: destination, Corrected: corrected}, a.proposal.Data); err != nil {
		return 0, "", err
	}
	a.evidence.Started, a.evidence.StartedWith, a.evidence.Permit = step.ID, approved, nil
	var output json.RawMessage
	if builtin {
		confirmed := ""
		if a.permit != nil {
			confirmed = a.permit.Answer.ConfirmProtected
		}
		output, err = a.Runner.Actions.Do(ctx, job, a.proposal.Data, confirmed, actor)
	} else {
		output, err = a.useTool(callCtx)
	}
	switch {
	case ctx.Err() != nil:
		return 0, "", ctx.Err()
	case errors.Is(err, tools.ErrTimeout):
		return a.ask(ctx, tasks.AskUncertain, "it did not end in time")
	case errors.Is(err, tools.ErrUncertain):
		return a.ask(ctx, tasks.AskUncertain, err.Error())
	case errors.Is(err, actions.ErrBranchInDoubt):
		// A person decides even when the step goes on after a failure.
		return a.ask(ctx, tasks.AskFailed, err.Error())
	case err != nil:
		return a.failed(ctx, err)
	}
	return a.finish(ctx, output, nil, false)
}

// destination says where the action goes: the branch or the pull request of a
// built-in one, or what its tool says. The tool sends there with the returned
// context.
func (a *actionRun) destination(ctx context.Context) (context.Context, string) {
	if a.tool.Kind != workflows.KindBuiltin {
		return a.Runner.Sessions.Destination(ctx, a.task, a.tool.Name, a.proposal.Data)
	}
	var data struct {
		Into string `json:"into"`
	}
	if json.Unmarshal(a.proposal.Data, &data) == nil && data.Into != "" {
		return ctx, data.Into
	}
	if a.proposal.Target == nil {
		return ctx, ""
	}
	return ctx, a.proposal.Target.URL
}

// recordStart records that a step is about to act, with its destination and a
// preview of its data that fit the event.
func (r *TaskRun) recordStart(ctx context.Context, index int, start evidence.ActionStart, data json.RawMessage) error {
	start.Destination = risk.Clip(evidence.SafeActionText(start.Destination), maxActionDestination)
	start.Data, start.DataTruncated = evidence.ActionPreview(data, client.MaxReportExcerptBytes)
	payload, err := json.Marshal(start)
	if err != nil {
		return err
	}
	// The preview is JSON text inside a JSON string, so escaping can fill the event.
	if len(payload) > storage.MaxAgentEventBytes {
		start.Data, start.DataTruncated = evidence.ActionPreview(data, client.MaxReportExcerptBytes/2)
	}
	return r.record(ctx, tasks.ToolStarted, index, start)
}

// recordPush stores that a push made a branch, also when the daemon is stopping.
func (a *actionRun) recordPush(ctx context.Context, push tasks.BranchPush) error {
	if err := a.record(context.WithoutCancel(ctx), tasks.BranchPushed, a.index, push); err != nil {
		return err
	}
	a.evidence.Pushed = append(a.evidence.Pushed, push.Branch)
	return nil
}

func (a *actionRun) useTool(ctx context.Context) (json.RawMessage, error) {
	result, err := a.Runner.Sessions.UseTool(ctx, a.task, a.tool.Name, a.proposal.Data)
	if err == nil && (a.tool.Kind == "mail" || a.tool.Kind == "webhook") {
		err = refused(result.Output)
	}
	if err == nil && result.Truncated {
		return nil, fmt.Errorf("%w: it returned more than %d KiB", tools.ErrUncertain, workflows.MaxToolAnswer>>10)
	}
	if err != nil || len(a.tool.Outputs) == 0 {
		return json.RawMessage("{}"), err
	}
	return result.Output, nil
}

// failed goes on when the step says so, or asks a person what to do.
func (a *actionRun) failed(ctx context.Context, cause error) (int, tasks.Status, error) {
	if ctx.Err() != nil {
		return 0, "", ctx.Err()
	}
	if a.step.GoOn {
		return a.finish(ctx, nil, cause, false)
	}
	return a.ask(ctx, tasks.AskFailed, cause.Error())
}

// whyAsk says why a person has to approve the action, or nothing when it may run
// on its own.
func (a *actionRun) whyAsk(ctx context.Context) (why, detail string) {
	if a.step.Ask == workflows.AskAlways {
		return tasks.AskPolicy, ""
	}
	if target := a.proposal.Target; target != nil && target.Protected != "" {
		return tasks.AskProtected, ""
	}
	if a.step.TakesWork() {
		for _, fact := range a.assessRisk(ctx, a.index, a.diff, a.snapshot, 0).Facts {
			if fact.Level != workflows.RiskElevated {
				return tasks.AskRails, fact.String()
			}
		}
	}
	if a.Runner.Switch.AutonomyPaused(ctx) {
		return tasks.AskAutonomy, ""
	}
	if a.step.Ask != workflows.AskByRule {
		return "", ""
	}
	ruling, asks := a.step.AskedByRule(a.task.Inputs, a.evidence.Latest)
	if !asks {
		return "", ""
	}
	var read []string
	for _, reading := range ruling.Readings {
		switch reading.Met {
		case workflows.ReadingYes:
			read = append(read, fmt.Sprintf("%s is %s (%s %s)", reading.Field, *reading.Got, strings.ReplaceAll(reading.Is, "_", " "), reading.Value))
		case workflows.ReadingUnknown:
			read = append(read, reading.Field+" has no value")
		}
	}
	return tasks.AskRule, strings.Join(read, "; ")
}

// ask leaves the action to a person, with all that the decision needs.
func (a *actionRun) ask(ctx context.Context, why, detail string) (int, tasks.Status, error) {
	a.output.FlushUsage(ctx)
	if why == tasks.AskFailed || why == tasks.AskUncertain {
		detail = evidence.SafeActionText(detail)
	}
	a.proposal.Why, a.proposal.Detail = why, risk.Clip(detail, maxActionDetail)
	subject := tasks.Subject[workflows.StepEvidence]{Policy: a.policy, Snapshot: a.snapshot, Action: &a.proposal}
	proof, err := a.proof()
	if err != nil {
		return 0, "", err
	}
	subject.Evidence = proof
	if a.step.TakesWork() {
		// Without facts the risk says nothing that the action does not say better.
		if report := a.assessRisk(ctx, a.index, a.diff, a.snapshot, 0); len(report.Facts) > 0 {
			report.Outcome = workflows.GateHuman
			if subject.Risk, err = json.Marshal(report); err != nil {
				return 0, "", err
			}
		}
	}
	revisions := 0
	if _, ok := a.workflow.RevisedStep(a.index, a.evidence.Taken); ok && why != tasks.AskUncertain {
		revisions = a.step.RevisionLimit()
	}
	_, err = a.openGate(ctx, a.step, subject, revisions)
	return 0, tasks.AwaitingApproval, err
}

// proof returns the evidence of the last agent and check before the action, and
// of the step that ran last, which left the files as they are.
func (a *actionRun) proof() ([]workflows.StepEvidence, error) {
	last := evidence.LastStep(a.workflow, a.index, a.evidence)
	if last == "" {
		return nil, nil
	}
	if a.evidence.Latest[last].Snapshot != a.snapshot {
		return nil, errors.New("workspace changed after the last step; submit a new run")
	}
	names := []string{last}
	for _, kind := range []workflows.StepKind{workflows.StepCheck, workflows.StepAgent} {
		for i, step := range slices.Backward(a.workflow.Steps[:a.index]) {
			if _, ran := a.evidence.Latest[step.ID]; ran && step.Kind == kind && a.workflow.Route(i, a.evidence.Taken) == workflows.RouteRuns {
				if !slices.Contains(names, step.ID) {
					names = slices.Insert(names, 0, step.ID)
				}
				break
			}
		}
	}
	proof := make([]workflows.StepEvidence, 0, len(names))
	for _, name := range names {
		proof = append(proof, a.evidence.Latest[name])
	}
	return a.evidence.ForApproval(a.workflow, proof), nil
}

// acts reports whether a step of the workflow does something that a person may
// have to approve.
func (r *TaskRun) acts(step workflows.Step) bool {
	tool, _ := r.Cfg.ActionByName(step.Tool)
	return step.Kind == workflows.StepAction || step.Kind == workflows.StepTool && tool.Acts()
}

// done lists the actions that the task already carried out.
func (a *actionRun) done() []tasks.ActionDone {
	var done []tasks.ActionDone
	for i, step := range a.workflow.Steps[:a.index] {
		data, ran := a.evidence.Latest[step.ID]
		if ran && !data.Skipped && a.acts(step) && a.workflow.Route(i, a.evidence.Taken) == workflows.RouteRuns {
			done = append(done, tasks.ActionDone{Step: step.ID, Name: step.Tool, Result: json.RawMessage(data.Output)})
		}
	}
	return done
}

// next lists the actions that follow, with the data that is known by now.
func (a *actionRun) next() []tasks.ActionNext {
	var next []tasks.ActionNext
	for i, step := range a.workflow.Steps {
		if i <= a.index || !a.acts(step) || a.workflow.Route(i, a.evidence.Taken) == workflows.RouteSkips {
			continue
		}
		tool, _ := a.Cfg.ActionByName(step.Tool)
		action := tasks.ActionNext{Step: step.ID, Name: step.Tool, Asks: step.Ask}
		if step.Kind == workflows.StepTool {
			action.Asks = workflows.AskNever
		}
		for _, field := range tool.Inputs {
			one := tool
			one.Inputs = slices.DeleteFunc(slices.Clone(tool.Inputs), func(f functions.Field) bool { return f.Name != field.Name })
			data, err := step.ToolInput(one, a.task.ID, a.task.Project, a.task.Inputs, a.evidence.Latest)
			if missing := (*workflows.MissingError)(nil); errors.As(err, &missing) {
				if action.From == nil {
					action.From = make(map[string]string)
				}
				action.From[missing.Field] = missing.From
				continue
			}
			if err == nil {
				err = json.Unmarshal(data, &action.Data)
			}
			if err != nil {
				return next // The step itself reports it when it runs.
			}
		}
		next = append(next, action)
	}
	return next
}

// finish stores how the action ended and moves on to the next step. A cause says
// that it did not happen, and skipped that nobody wanted it or nothing was there.
func (a *actionRun) finish(ctx context.Context, output json.RawMessage, cause error, skipped bool) (int, tasks.Status, error) {
	step := a.step
	logs := a.Tree.Artifacts
	logPath := statedir.FreshLog(logs, step.ID)
	if err := writeToolLog(logPath, a.tool.Name, a.proposal.Data, output, cause); err != nil {
		return 0, "", fmt.Errorf("step %s: %w", step.ID, err)
	}
	data := workflows.StepEvidence{Step: step.ID, Handoff: true, Skipped: skipped}
	var err error
	if data.Log, err = a.Runner.Files.Relative(logPath); err != nil {
		return 0, "", fmt.Errorf("step %s: %w", step.ID, err)
	}
	if output == nil {
		output = json.RawMessage("{}")
	}
	if len(output) > 2 || step.GoOn {
		answer, err := step.ToolAnswer(output, cause)
		if err != nil {
			// It did happen, so only its answer is lost.
			return a.ask(ctx, tasks.AskUncertain, "its answer cannot be read: "+err.Error())
		}
		output = answer
	}
	data.Output = string(output)
	if err := a.capture(ctx, &data); err != nil {
		return 0, "", err
	}
	end := evidence.ActionEnd{Name: a.tool.Name, Result: "done"}
	switch {
	case skipped:
		end.Result = "skipped"
	case cause != nil:
		end.Result = "failed"
	case a.permit != nil && a.permit.Answer.Answer == tasks.AnswerDone:
		end.Result = "done_by_person"
	}
	// A step that goes on has the cause in its handoff, which can fill the event.
	if cause != nil && !step.GoOn {
		end.Reason = risk.Clip(evidence.SafeActionText(cause.Error()), client.MaxReportExcerptBytes)
	}
	next, err := a.complete(ctx, step, a.index, data, "", &end)
	return next, "", err
}
