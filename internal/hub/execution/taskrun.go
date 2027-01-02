package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/members"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

// TaskRun is one attempt to run a task: what it runs, and how far it got. One
// goroutine uses it.
type TaskRun struct {
	Runner   *Runner
	task     tasks.Task
	Cfg      workflows.Catalog
	project  workflows.Project
	branch   *origin // nil unless the task is a branch of another one
	workflow workflows.Workflow
	Tree     evidence.Worktree
	// policy is the authority of the workflow, which an approval binds.
	policy string
	output *output.Attempt

	evidence evidence.Results
	revision *evidence.Revision // what a reviewer asked for, if anything
	members  *members.Run
	models   models.Run
	// reviseTarget is the step that the next approval can send work back to.
	reviseTarget string
	// checkpoint follows the stored session of reviseTarget as this attempt
	// replaces it.
	checkpoint string
	// checked is the timing of the check that ran last, zero after any other
	// step.
	checked output.CheckTiming
	// toolOutcome is the outcome of the current step when it uses an external tool.
	toolOutcome *evidence.ActionEnd
	// isSetUp says that the setup command of the project ran in the workspace.
	isSetUp bool
}

// execute runs the steps that the task has left and returns how the attempt
// ends.
func (r *TaskRun) execute(ctx context.Context) (tasks.Status, error) {
	if err := r.prepare(ctx); err != nil {
		return FailureStatus(err), err
	}
	defer r.output.FlushUsage(ctx)
	defer r.members.Release()
	for index := r.task.Step; index < len(r.workflow.Steps); {
		next, status, err := r.advance(ctx, index)
		if err != nil {
			return FailureStatus(err), err
		}
		if status != "" {
			return status, nil
		}
		index = next
	}
	return tasks.Succeeded, nil
}

// prepare opens the workspace and restores what earlier attempts left.
func (r *TaskRun) prepare(ctx context.Context) error {
	if err := r.Runner.Guard.CheckCancellation(ctx, r.task.ID); err != nil {
		return err
	}
	var ok bool
	if r.policy, ok = authority.Of(r.Cfg, r.task.Project, r.task.Workflow); !ok {
		return errors.New("task authority is absent from its revision")
	}
	if err := r.loadBranch(ctx); err != nil {
		return err
	}
	created, err := r.openWorkspace(ctx)
	if err != nil {
		return err
	}
	past, err := r.Runner.restore(ctx, r.task.ID, r.workflow)
	if err != nil {
		return err
	}
	r.evidence, r.revision = past.evidence, past.revision
	if created && (r.task.Step > 0 || r.revision != nil) {
		return delivery.ErrWorkspaceGone
	}
	// An earlier attempt may have stopped during a read-only step.
	if err := r.checkReadOnly(ctx, r.task.Step); err != nil {
		return err
	}
	if past.approved != nil && (!r.Tree.Matches(ctx, past.approved.Snapshot) || past.approved.Policy != r.policy) {
		return errors.New("approved workspace or authority changed")
	}
	if r.task.Step < 0 || r.task.Step > len(r.workflow.Steps) {
		return errors.New("task step is outside its workflow")
	}
	r.reviseTarget = evidence.NextGateRevise(r.workflow, r.task.Step, r.evidence.Taken)
	r.checkpoint = r.task.ReviseSession
	if r.revision.OwnsCheckpoint() {
		// A named revision uses its own checkpoint. The gate's legacy session
		// belongs to the last agent that ran before approval.
		r.output.Resume = output.SessionRef{}
	}
	if err := r.models.Restore(ctx, r.Runner.Store, r.task); err != nil {
		return err
	}
	if r.members, err = r.Runner.Assigner.NewRun(ctx, r.task, r.Cfg, r.workflow, r.evidence.Taken, &r.models); err != nil {
		return err
	}
	if slices.ContainsFunc(r.workflow.Steps, func(step workflows.Step) bool { return step.Kind == workflows.StepParallel }) {
		// The daemon may have stopped right after a join.
		r.dropSnapshots(ctx)
	}
	return r.inherit(ctx)
}

// advance runs the step at position index. It returns the position of the next
// step, or the status that ends the attempt before the last one.
func (r *TaskRun) advance(ctx context.Context, index int) (int, tasks.Status, error) {
	step := r.workflow.Steps[index]
	// A member place lasts through the agent step's check and repairs.
	r.members.Settle(index)
	if step.Decision != nil || r.workflow.Route(index, r.evidence.Taken) != workflows.RouteRuns {
		next, err := r.pass(ctx, index)
		if err != nil {
			return 0, "", err
		}
		r.evidence.Cut = ""
		r.reviseTarget = evidence.NextGateRevise(r.workflow, next, r.evidence.Taken)
		return next, "", nil
	}
	if err := r.require(ctx, step.ID); err != nil {
		return 0, "", err
	}
	if step.Kind == workflows.StepApproval {
		r.output.FlushUsage(ctx)
		return 0, tasks.AwaitingApproval, r.gate(ctx, index)
	}
	if step.Kind == workflows.StepAction {
		return r.act(ctx, step, index)
	}
	if step.Send != nil {
		return r.sendWork(ctx, step, index)
	}
	r.toolOutcome = nil
	data, session, err := r.runStep(ctx, step, index, 0, nil)
	if err != nil && step.Kind == workflows.StepCheck {
		data, err = r.repair(ctx, step, index, err)
	}
	if err != nil {
		return 0, "", err
	}
	if step.Kind == workflows.StepCheck {
		passed := struct {
			Step string `json:"step"`
			output.CheckTiming
		}{step.ID, r.checked}
		if err := r.record(ctx, tasks.CheckPassed, index, passed); err != nil {
			return 0, "", err
		}
	}
	if step.Wake != nil {
		parked, err := r.Runner.Coordinator.ParkCoordinator(ctx, r.task, data, r.output.Pending...)
		if err != nil {
			return 0, "", err
		}
		if parked {
			r.output.Pending = nil
			return 0, tasks.Waiting, nil
		}
	}
	next, err := r.complete(ctx, step, index, data, session, r.toolOutcome)
	return next, "", err
}

// complete stores the evidence of a finished step and returns the position of
// the next one: an earlier one when a review sends the work back.
func (r *TaskRun) complete(ctx context.Context, step workflows.Step, index int, data workflows.StepEvidence, session string, action *evidence.ActionEnd) (int, error) {
	payload, err := json.Marshal(struct {
		workflows.StepEvidence
		Action *evidence.ActionEnd `json:"action,omitempty"`
	}{data, action})
	if err != nil {
		return 0, err
	}
	pending := r.output.TakePendingUsage()
	completion := storage.StepCompletion{Evidence: payload, Rework: evidence.ReworkRequest(r.workflow, step, data)}
	if step.ID == r.reviseTarget {
		completion.ReviseSession = &session
	}
	err = r.Runner.Store.Advance(ctx, r.task.ID, r.task.AttemptID, completion, pending...)
	if errors.Is(err, storage.ErrReworkLimit) {
		// The rounds are spent: the task moves on and the approval shows the verdict.
		completion.Rework = nil
		err = r.Runner.Store.Advance(ctx, r.task.ID, r.task.AttemptID, completion, pending...)
	}
	if err != nil {
		r.output.Pending = append(pending, r.output.Pending...)
		return 0, err
	}
	if completion.ReviseSession != nil {
		r.checkpoint = session
	}
	r.evidence.Add(data)
	if completion.Rework == nil {
		return index + 1, nil
	}
	r.revision = r.evidence.Rework(r.workflow, index)
	r.reviseTarget = evidence.NextGateRevise(r.workflow, completion.Rework.Target, r.evidence.Taken)
	return completion.Rework.Target, nil
}

// repair answers a failed check at position index: while the step before it has
// fix attempts left, that step repairs the work and the check runs again. It
// returns the evidence of the check that passed, or the failure that stays.
func (r *TaskRun) repair(ctx context.Context, step workflows.Step, index int, failure error) (workflows.StepEvidence, error) {
	var fixStep workflows.Step
	if index > 0 && r.workflow.Steps[index-1].In == step.In {
		// Under another path the previous step may not have run.
		fixStep = r.workflow.Steps[index-1]
	}
	for attempt := 1; ; attempt++ {
		var failed *CheckError
		if !errors.As(failure, &failed) {
			return workflows.StepEvidence{}, failure
		}
		failed.CheckTiming = r.checked
		retry := attempt <= fixStep.MaxFixAttempts
		if retry {
			// Keep the failed check's snapshot before the agent can change it.
			if err := r.capture(ctx, &failed.StepEvidence); err != nil {
				return workflows.StepEvidence{}, err
			}
		}
		if err := r.Runner.ClassifyCheck(ctx, failed, r.project.Check, fixStep.Context.ResolveTouches(r.task.Inputs), r.Tree, retry); err != nil {
			return workflows.StepEvidence{}, err
		}
		if err := r.record(ctx, tasks.CheckFailed, index, failed); err != nil {
			return workflows.StepEvidence{}, err
		}
		if failed.ScopeResult == checks.ScopeOut {
			return workflows.StepEvidence{}, fmt.Errorf("check_failed_out_of_scope: step %s; see %s", failed.Step, failed.Log)
		}
		if !retry {
			return workflows.StepEvidence{}, failure
		}
		r.evidence.Add(failed.StepEvidence)
		if err := r.fix(ctx, fixStep, index-1, attempt, failed); err != nil {
			return workflows.StepEvidence{}, err
		}
		if err := r.Runner.Guard.ContinueStep(ctx, r.task, r.Cfg, step.ID); err != nil {
			return workflows.StepEvidence{}, err
		}
		data, _, err := r.runStep(ctx, step, index, attempt, nil)
		if err == nil {
			return data, nil
		}
		failure = err
	}
}

// fix runs the agent step at position index again to repair a failed check.
func (r *TaskRun) fix(ctx context.Context, step workflows.Step, index, attempt int, failed *CheckError) error {
	// The repair is part of the check step, which a move lets finish.
	if err := r.Runner.Guard.ContinueStep(ctx, r.task, r.Cfg, step.ID); err != nil {
		return err
	}
	started := struct {
		Step    string `json:"step"`
		Attempt int    `json:"attempt"`
	}{step.ID, attempt}
	if err := r.record(ctx, tasks.FixAttemptStarted, index, started); err != nil {
		return err
	}
	data, _, err := r.runStep(ctx, step, index, attempt, failed)
	if err != nil {
		return err
	}
	r.Runner.recordPendingUsage(r.task, &r.output.Ledger)
	if err := r.record(ctx, tasks.FixAttemptCompleted, index, data); err != nil {
		return err
	}
	r.evidence.Add(data)
	return nil
}

// runStep runs an agent or check step and returns its evidence and the session
// that a later revision can continue. FixAttempt is zero for the original run,
// and failure is the check that a fix attempt repairs.
func (r *TaskRun) runStep(ctx context.Context, step workflows.Step, index, fixAttempt int, failure *CheckError) (workflows.StepEvidence, string, error) {
	r.checked = output.CheckTiming{}
	member := step.Profile
	if step.Kind == workflows.StepAgent && step.Role != "" {
		last := r.members.Assigned[index]
		held, err := r.members.Hold(ctx, step, index)
		if err != nil {
			return workflows.StepEvidence{}, "", err
		}
		if last != "" && held != last && r.evidence.Cut == "" {
			r.evidence.Cut = prompts.HandoverPreamble
		}
		member, step.Profile = held, r.Cfg.Team[held].Profile
		step.CompletionStatus = r.Cfg.Profiles[step.Profile].MaxContinues > 0
	}
	if step.Kind == workflows.StepCheck || r.Cfg.Profiles[step.Profile].Access == workflows.AccessEditAndRun {
		if err := r.setUp(ctx, index); err != nil {
			return workflows.StepEvidence{}, "", err
		}
	}
	if step.From == nil {
		var before []string
		if r.branch != nil {
			before = r.branch.latest
		}
		step.From = latestSteps(r.workflow.Steps[:index], r.evidence.Latest, before)
	}
	run := StepRun{TaskRun: r, Step: step, fixAttempt: fixAttempt, failure: failure}
	if step.Wake != nil && r.evidence.Round.Wake > 0 {
		var err error
		if run.digest, err = r.Runner.Coordinator.RenderDigest(ctx, r.task, *step.Wake, r.evidence.Round); err != nil {
			return workflows.StepEvidence{}, "", err
		}
	}
	checkpoint := ""
	if r.revision != nil && r.revision.Step == step.ID {
		run.feedback = r.revision.Feedback
		// The checkpoint is the original run's session, so only the first run of
		// the step resumes it; a fix attempt starts its own conversation.
		if r.revision.OwnsCheckpoint() && fixAttempt == 0 {
			checkpoint = r.checkpoint
		}
	}
	profile := r.Cfg.Profiles[step.Profile]
	newStream := func() *output.Step {
		return &output.Step{Attempt: r.output, ID: step.ID, Index: index, Member: member, MaxOutputBytes: profile.MaxOutputBytes, Cut: r.evidence.Cut}
	}
	if step.Kind == workflows.StepAgent && len(profile.Choices()) > 1 {
		return r.runWithFallback(ctx, run, profile, checkpoint, newStream)
	}
	if step.Kind == workflows.StepAgent {
		if limit := r.models.SavedLimit(profile, r.Runner.Now()); !limit.End.IsZero() {
			r.output.Quota = storage.QuotaNotice{Provider: profile.Adapter, Model: profile.Model, Reason: limit.Reason}
			return workflows.StepEvidence{}, "", &agents.QuotaError{ResumeAt: limit.End, Message: "provider quota is exhausted"}
		}
	}
	run.Stream = newStream()
	run.Stream.ResumeRevision = output.RevisionSession(checkpoint, step.Profile, run.Stream.Seat())
	data, err := run.Run(ctx)
	r.checked = run.Stream.Check
	if step.Kind == workflows.StepAgent && errors.Is(err, agents.ErrQuota) && !errors.Is(err, agents.ErrUncertain) {
		var quota *agents.QuotaError
		if profile.Model != "" || (errors.As(err, &quota) && quota.Scope == agents.QuotaProvider) {
			r.Runner.Monitor.MarkQuota(profile.Adapter, profile.Model, err)
		}
	}
	return data, run.Stream.ReviseSession, err
}

// latestSteps names the evidence that the step after steps reads when it
// declares none: the latest one, and for a check or a tool also the step before.
// before is what comes ahead of the first of steps.
func latestSteps(steps []workflows.Step, latest map[string]workflows.StepEvidence, before []string) []string {
	var from []string
	for _, prior := range slices.Backward(steps) {
		if _, ok := latest[prior.ID]; !ok {
			continue
		}
		from = slices.Insert(from, 0, prior.ID)
		if prior.Kind != workflows.StepCheck && prior.Kind != workflows.StepTool && prior.Kind != workflows.StepAction && prior.Send == nil {
			return from
		}
	}
	return slices.Concat(before, from)
}

// runWithFallback runs an agent step of a profile with several models or
// adapters, and runs it again with the next one while one stops at its usage limit or is
// signed out.
func (r *TaskRun) runWithFallback(ctx context.Context, run StepRun, profile workflows.Profile, checkpoint string, newStream func() *output.Step) (workflows.StepEvidence, string, error) {
	excluded := ""
	if run.Step.CrossProvider {
		var err error
		if excluded, err = r.members.EditorAdapter(newStream().Index); err != nil {
			return workflows.StepEvidence{}, "", fmt.Errorf("step %s: %w", run.Step.ID, err)
		}
	}
	var refused map[providers.QuotaKey]providers.QuotaWindow
	for {
		run.Stream = newStream()
		if err := r.Runner.Chooser.ChooseModel(ctx, r.task, profile, excluded, checkpoint, run.Stream, &r.models, refused); err != nil {
			return workflows.StepEvidence{}, "", err
		}
		data, err := run.Run(ctx)
		signedOut := errors.Is(err, agents.ErrLoginRequired) && len(profile.Alternates) > 0
		if !errors.Is(err, agents.ErrQuota) && !signedOut || errors.Is(err, agents.ErrUncertain) {
			return data, run.Stream.ReviseSession, err
		}
		if refused == nil {
			refused = make(map[providers.QuotaKey]providers.QuotaWindow)
		}
		var key providers.QuotaKey
		var window providers.QuotaWindow
		if signedOut {
			// Only this step skips it: a person can sign in at any moment.
			key, window = r.Runner.Monitor.SignedOut(run.Stream.Choice.Adapter, err)
		} else {
			key, window = r.Runner.Monitor.MarkQuota(run.Stream.Choice.Adapter, run.Stream.Choice.Model, err)
		}
		refused[key] = window
		for len(r.output.Pending) > 0 {
			if err := r.Runner.Store.RecordStepUsage(ctx, r.task.ID, r.task.AttemptID, r.output.Pending[0]); err != nil {
				return workflows.StepEvidence{}, "", err
			}
			r.output.Pending = r.output.Pending[1:]
		}
		if err := r.Runner.Guard.ContinueStep(ctx, r.task, r.Cfg, run.Step.ID); err != nil {
			return workflows.StepEvidence{}, "", err
		}
	}
}

// require refuses to run a step whose authority changed since the task started.
func (r *TaskRun) require(ctx context.Context, step string) error {
	return r.Runner.Guard.RequireStep(ctx, r.task, r.Cfg, step)
}

// record adds an event of the step at position index.
func (r *TaskRun) record(ctx context.Context, kind tasks.EventKind, index int, data any) error {
	return r.Runner.Recorder.RecordStep(ctx, r.task, kind, index, data)
}
