package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// taskRun is one attempt to run a task: what it runs, and how far it got. One
// goroutine uses it.
type taskRun struct {
	hub      *Hub
	task     tasks.Task
	cfg      workflows.Catalog
	project  workflows.Project
	workflow workflows.Workflow
	tree     worktree
	// policy is the authority of the workflow, which an approval binds.
	policy string
	output *attemptOutput

	evidence executionEvidence
	revision *pendingRevision // what a reviewer asked for, if anything
	members  *memberRun
	models   modelRun
	// reviseTarget is the step that the next approval can send work back to.
	reviseTarget string
	// checkpoint follows the stored session of reviseTarget as this attempt
	// replaces it.
	checkpoint string
	// checked is the timing of the check that ran last, zero after any other
	// step.
	checked checkTiming
	// isSetUp says that the setup command of the project ran in the workspace.
	isSetUp bool
}

// execute runs the steps that the task has left and returns how the attempt
// ends.
func (r *taskRun) execute(ctx context.Context) (tasks.Status, error) {
	if err := r.prepare(ctx); err != nil {
		return executionFailure(err), err
	}
	defer r.output.flushUsage(ctx)
	defer r.members.release()
	for index := r.task.Step; index < len(r.workflow.Steps); {
		next, status, err := r.advance(ctx, index)
		if err != nil {
			return executionFailure(err), err
		}
		if status != "" {
			return status, nil
		}
		index = next
	}
	return tasks.Succeeded, nil
}

// prepare opens the workspace and restores what earlier attempts left.
func (r *taskRun) prepare(ctx context.Context) error {
	if err := r.hub.checkCancellation(ctx, r.task.ID); err != nil {
		return err
	}
	var ok bool
	if r.policy, ok = workflows.Authority(r.cfg, r.task.Project, r.task.Workflow); !ok {
		return errors.New("task authority is absent from its revision")
	}
	created, err := r.openWorkspace(ctx)
	if err != nil {
		return err
	}
	past, err := r.hub.restore(ctx, r.task.ID, r.workflow)
	if err != nil {
		return err
	}
	r.evidence, r.revision = past.evidence, past.revision
	if created && (r.task.Step > 0 || r.revision != nil) {
		return errWorkspaceGone
	}
	if past.approved != nil && (!r.tree.matches(ctx, past.approved.Snapshot) || past.approved.Policy != r.policy) {
		return errors.New("approved workspace or authority changed")
	}
	if r.task.Step < 0 || r.task.Step > len(r.workflow.Steps) {
		return errors.New("task step is outside its workflow")
	}
	r.reviseTarget = nextGateRevise(r.workflow, r.task.Step, r.evidence.taken)
	r.checkpoint = r.task.ReviseSession
	if r.revision.ownsCheckpoint() {
		// A named revision uses its own checkpoint. The gate's legacy session
		// belongs to the last agent that ran before approval.
		r.output.resume = sessionRef{}
	}
	if err := r.models.restore(ctx, r.hub.db, r.task); err != nil {
		return err
	}
	r.members, err = r.hub.newMemberRun(ctx, r.task, r.cfg, r.workflow, r.evidence.taken, &r.models)
	return err
}

// openWorkspace makes sure that the task has its workspace and reports whether
// it had to create it.
func (r *taskRun) openWorkspace(ctx context.Context) (created bool, err error) {
	h := r.hub
	if err := h.waitForDelivery(ctx, r.tree.path, r.project.Root); err != nil {
		return false, err
	}
	start, err := h.startCommit(ctx, r.task)
	if err != nil {
		return false, err
	}
	work, err := h.findWork(ctx, r)
	if err != nil {
		return false, err
	}
	h.gitMu.Lock()
	var branch string
	if ws, ok := h.ws.(workStarter); ok && work != (workspaces.Work{}) {
		branch, err = ws.EnsureWork(ctx, r.project.Root, r.tree.path, r.project.BaseBranch, work)
	} else {
		branch, err = h.ws.Ensure(ctx, r.project.Root, r.tree.path, r.project.BaseBranch, start)
	}
	h.gitMu.Unlock()
	if err != nil {
		return false, err
	}
	if branch != "" {
		if err := r.record(ctx, tasks.WorkspaceCreated, r.task.Step, workspaceCreated{Branch: branch}); err != nil {
			return false, err
		}
	}
	if err := os.MkdirAll(r.tree.artifacts, 0o700); err != nil {
		return false, err
	}
	r.tree.base, err = h.ws.Base(ctx, r.project.Root, r.tree.path, r.tree.artifacts)
	return branch != "", err
}

// advance runs the step at position index. It returns the position of the next
// step, or the status that ends the attempt before the last one.
func (r *taskRun) advance(ctx context.Context, index int) (int, tasks.Status, error) {
	step := r.workflow.Steps[index]
	// A member place lasts through the agent step's check and repairs.
	r.members.settle(index)
	if step.Decision != nil || r.workflow.Route(index, r.evidence.taken) != workflows.RouteRuns {
		next, err := r.pass(ctx, index)
		if err != nil {
			return 0, "", err
		}
		r.evidence.cut = false
		r.reviseTarget = nextGateRevise(r.workflow, next, r.evidence.taken)
		return next, "", nil
	}
	if err := r.require(ctx, step.ID); err != nil {
		return 0, "", err
	}
	if step.Kind == workflows.StepApproval {
		r.output.flushUsage(ctx)
		return 0, tasks.AwaitingApproval, r.gate(ctx, index)
	}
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
			checkTiming
		}{step.ID, r.checked}
		if err := r.record(ctx, tasks.CheckPassed, index, passed); err != nil {
			return 0, "", err
		}
	}
	if step.Wake != nil {
		parked, err := r.hub.parkCoordinator(ctx, r.task, data, r.output)
		if err != nil {
			return 0, "", err
		}
		if parked {
			return 0, tasks.Waiting, nil
		}
	}
	next, err := r.complete(ctx, step, index, data, session)
	return next, "", err
}

// complete stores the evidence of a finished step and returns the position of
// the next one: an earlier one when a review sends the work back.
func (r *taskRun) complete(ctx context.Context, step workflows.Step, index int, data workflows.StepEvidence, session string) (int, error) {
	payload, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	pending := r.output.takePendingUsage()
	completion := storage.StepCompletion{Evidence: payload, Rework: reworkRequest(r.workflow, step, data)}
	if step.ID == r.reviseTarget {
		completion.ReviseSession = &session
	}
	err = r.hub.db.Advance(ctx, r.task.ID, r.task.AttemptID, completion, pending...)
	if errors.Is(err, storage.ErrReworkLimit) {
		// The rounds are spent: the task moves on and the approval shows the verdict.
		completion.Rework = nil
		err = r.hub.db.Advance(ctx, r.task.ID, r.task.AttemptID, completion, pending...)
	}
	if err != nil {
		r.output.pending = append(pending, r.output.pending...)
		return 0, err
	}
	if completion.ReviseSession != nil {
		r.checkpoint = session
	}
	r.evidence.add(data)
	if completion.Rework == nil {
		return index + 1, nil
	}
	r.revision = r.evidence.rework(r.workflow, index)
	r.reviseTarget = nextGateRevise(r.workflow, completion.Rework.Target, r.evidence.taken)
	return completion.Rework.Target, nil
}

// repair answers a failed check at position index: while the step before it has
// fix attempts left, that step repairs the work and the check runs again. It
// returns the evidence of the check that passed, or the failure that stays.
func (r *taskRun) repair(ctx context.Context, step workflows.Step, index int, failure error) (workflows.StepEvidence, error) {
	var fixStep workflows.Step
	if index > 0 && r.workflow.Steps[index-1].In == step.In {
		// Under another path the previous step may not have run.
		fixStep = r.workflow.Steps[index-1]
	}
	for attempt := 1; ; attempt++ {
		var failed *checkError
		if !errors.As(failure, &failed) {
			return workflows.StepEvidence{}, failure
		}
		failed.checkTiming = r.checked
		retry := attempt <= fixStep.MaxFixAttempts
		if retry {
			// Keep the failed check's snapshot before the agent can change it.
			if err := r.capture(ctx, &failed.StepEvidence); err != nil {
				return workflows.StepEvidence{}, err
			}
		}
		if err := r.hub.classifyCheck(ctx, failed, r.project.Check, fixStep.Context.ResolveTouches(r.task.Inputs), r.tree, retry); err != nil {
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
		r.evidence.add(failed.StepEvidence)
		if err := r.fix(ctx, fixStep, index-1, attempt, failed); err != nil {
			return workflows.StepEvidence{}, err
		}
		if err := r.require(ctx, step.ID); err != nil {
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
func (r *taskRun) fix(ctx context.Context, step workflows.Step, index, attempt int, failed *checkError) error {
	if err := r.require(ctx, step.ID); err != nil {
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
	r.hub.recordPendingUsage(r.task, &r.output.attemptLedger)
	if err := r.record(ctx, tasks.FixAttemptCompleted, index, data); err != nil {
		return err
	}
	r.evidence.add(data)
	return nil
}

// runStep runs an agent or check step and returns its evidence and the session
// that a later revision can continue. fixAttempt is zero for the original run,
// and failure is the check that a fix attempt repairs.
func (r *taskRun) runStep(ctx context.Context, step workflows.Step, index, fixAttempt int, failure *checkError) (workflows.StepEvidence, string, error) {
	r.checked = checkTiming{}
	member := step.Profile
	if step.Kind == workflows.StepAgent && step.Role != "" {
		held, err := r.members.hold(ctx, step, index)
		if err != nil {
			return workflows.StepEvidence{}, "", err
		}
		member, step.Profile = held, r.cfg.Team[held].Profile
		step.CompletionStatus = r.cfg.Profiles[step.Profile].MaxContinues > 0
	}
	if step.Kind == workflows.StepCheck || r.cfg.Profiles[step.Profile].Access == workflows.AccessEditAndRun {
		if err := r.setUp(ctx, index); err != nil {
			return workflows.StepEvidence{}, "", err
		}
	}
	if step.From == nil {
		step.From = r.latestSteps(index)
	}
	run := stepRun{taskRun: r, step: step, fixAttempt: fixAttempt, failure: failure}
	if step.Wake != nil && r.evidence.round.wake > 0 {
		var err error
		if run.digest, err = r.hub.renderDigest(ctx, r.task, *step.Wake, r.evidence.round); err != nil {
			return workflows.StepEvidence{}, "", err
		}
	}
	checkpoint := ""
	if r.revision != nil && r.revision.step == step.ID {
		run.feedback = r.revision.feedback
		// The checkpoint is the original run's session, so only the first run of
		// the step resumes it; a fix attempt starts its own conversation.
		if r.revision.ownsCheckpoint() && fixAttempt == 0 {
			checkpoint = r.checkpoint
		}
	}
	profile := r.cfg.Profiles[step.Profile]
	newStream := func() *stepOutput {
		return &stepOutput{attempt: r.output, id: step.ID, index: index, member: member, maxOutputBytes: profile.MaxOutputBytes, cut: r.evidence.cut}
	}
	if step.Kind == workflows.StepAgent && len(profile.Choices()) > 1 {
		return r.runWithFallback(ctx, run, profile, checkpoint, newStream)
	}
	run.stream = newStream()
	run.stream.resumeRevision = revisionSessionID(checkpoint, step.Profile, run.stream.seat())
	data, err := run.run(ctx)
	r.checked = run.stream.check
	if step.Kind == workflows.StepAgent && errors.Is(err, agents.ErrQuota) && !errors.Is(err, agents.ErrUncertain) {
		var quota *agents.QuotaError
		if profile.Model != "" || (errors.As(err, &quota) && quota.Scope == agents.QuotaProvider) {
			r.hub.markModelQuota(profile.Adapter, profile.Model, err)
		}
	}
	return data, run.stream.reviseSession, err
}

// latestSteps names the evidence that the step at position index reads when it
// declares none: the latest one, and for a check also the step it verified.
func (r *taskRun) latestSteps(index int) []string {
	var from []string
	for _, prior := range slices.Backward(r.workflow.Steps[:index]) {
		if _, ok := r.evidence.latest[prior.ID]; !ok {
			continue
		}
		from = slices.Insert(from, 0, prior.ID)
		if prior.Kind != workflows.StepCheck {
			break
		}
	}
	return from
}

// runWithFallback runs an agent step of a profile with several models or
// adapters, and runs it again with the next one while one stops at its usage limit.
func (r *taskRun) runWithFallback(ctx context.Context, run stepRun, profile workflows.Profile, checkpoint string, newStream func() *stepOutput) (workflows.StepEvidence, string, error) {
	excluded := ""
	if run.step.CrossProvider {
		var err error
		if excluded, err = r.members.editorAdapter(newStream().index); err != nil {
			return workflows.StepEvidence{}, "", fmt.Errorf("step %s: %w", run.step.ID, err)
		}
	}
	var refused map[quotaKey]quotaWindow
	for {
		run.stream = newStream()
		if err := r.hub.chooseModel(ctx, r.task, profile, excluded, checkpoint, run.stream, &r.models, refused); err != nil {
			return workflows.StepEvidence{}, "", err
		}
		data, err := run.run(ctx)
		if !errors.Is(err, agents.ErrQuota) || errors.Is(err, agents.ErrUncertain) {
			return data, run.stream.reviseSession, err
		}
		key, window := r.hub.markModelQuota(run.stream.choice.Adapter, run.stream.choice.Model, err)
		if refused == nil {
			refused = make(map[quotaKey]quotaWindow)
		}
		refused[key] = window
		for len(r.output.pending) > 0 {
			if err := r.hub.db.RecordStepUsage(ctx, r.task.ID, r.task.AttemptID, r.output.pending[0]); err != nil {
				return workflows.StepEvidence{}, "", err
			}
			r.output.pending = r.output.pending[1:]
		}
		if err := r.require(ctx, run.step.ID); err != nil {
			return workflows.StepEvidence{}, "", err
		}
	}
}

// require refuses to run a step whose authority changed since the task started.
func (r *taskRun) require(ctx context.Context, step string) error {
	return r.hub.requireStep(ctx, r.task, r.cfg, step)
}

// record adds an event of the step at position index.
func (r *taskRun) record(ctx context.Context, kind tasks.EventKind, index int, data any) error {
	return r.hub.recordStepObservation(ctx, r.task, kind, index, data)
}
