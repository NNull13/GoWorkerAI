// Package delivery takes the work of a finished task to its branch, and from there
// into the branch a person or the rails chose.
package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/retention"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Deliverer settles finished tasks and delivers their work.
type Deliverer struct {
	Store      storage.Store
	Workspaces workspaces.Workspace
	Files      statedir.Dir
	NewAgent   agents.Factory
	Catalogs   *catalogs.Catalogs
	Guard      *guard.Guard
	Switch     *autonomy.Switch
	CheckSlots *slots.Pool
	Caches     *retention.BuildCaches
	GitLock    *sync.Mutex
	// Stopping ends when the hub stops, and with it the deliveries of requests.
	Stopping context.Context
	// Admit queues the tasks that resolve conflicts.
	Admit func(context.Context, storage.Request) (tasks.Task, bool, error)
	// RetryEvery is the wait before an outcome that was not stored is written again.
	RetryEvery time.Duration
	// Background tracks automatic deliveries, which outlive their attempt.
	Background sync.WaitGroup
	// deliveries lets one delivery at a time into the branches of a repository.
	deliveries slots.Pool
	// pending holds the roots with an automatic delivery still ahead.
	pending pendingDeliveries
}

// Actors of a delivery.
const (
	DeliveredByOperator = tasks.ActorOperator
	DeliveredAuto       = tasks.ActorAuto
)

// deliveryAttempts is how often a delivery merges again because its target
// branch moved meanwhile.
const deliveryAttempts = 3

// MaxResumes is how often a start resumes the same automatic delivery
// that the daemon stopped. A check that kills the daemon would repeat forever.
const MaxResumes = 3

// BranchPrefix is the folder of the branches that hold the work of tasks.
const BranchPrefix = "goworker"

// integrator is the workspace support for delivering work into a branch. None
// of its methods pushes, resets or stashes anything.
type integrator interface {
	BranchTip(ctx context.Context, project, branch string) (string, error)
	Contains(ctx context.Context, project, branch, commit string) (bool, error)
	Undelivered(ctx context.Context, project, prefix, branch string) ([]string, error)
	Merge(ctx context.Context, project, branch, commit, message string, squash bool) (tip, merged string, err error)
	CheckTarget(ctx context.Context, project, branch, commit string) (string, error)
	Checkout(ctx context.Context, project, path, commit, branch string) error
	Land(ctx context.Context, project, branch, tip, commit string) error
	DeleteBranch(ctx context.Context, project, branch, commit string) error
	MergeConflict(ctx context.Context, project, branch, commit, message string) (tip, start string, files, choices []string, err error)
	Unresolved(ctx context.Context, project, commit, ours, theirs string) ([]string, error)
	CreateBranch(ctx context.Context, project, branch, commit string) error
}

// WorkspaceCreated is the data of a workspace_created event.
type WorkspaceCreated struct {
	Branch string `json:"branch"`
}

// delivery is one run of a task's work into a branch. Its Integration is the
// data of the events it records.
type delivery struct {
	client.Integration
	task    tasks.Task
	project workflows.Project
	Git     integrator
	// check says that the merged tree must pass the project check.
	check bool
}

// Deliver merges the approved commit of a succeeded task into a local branch
// for a person. It never pushes, and it writes to a protected branch only when
// req repeats the branch's name. A
// failure leaves the branch as it was and is recorded as delivery_failed;
// repeating a finished delivery returns it unchanged.
func (h *Deliverer) Deliver(ctx context.Context, id string, req client.DeliverTaskRequest) (client.Integration, error) {
	task, err := h.Store.Get(ctx, id)
	if err != nil {
		return client.Integration{}, err
	}
	if tasks.IsParallelWorkflow(task.Workflow) {
		return client.Integration{}, storage.Describe(storage.ErrConflict, "parallel branch work belongs to its parent")
	}
	if task.Status != tasks.Succeeded || task.Delivery == nil {
		return client.Integration{}, storage.Describe(storage.ErrConflict, "task %s is %s and has no work to deliver", id, task.Status)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(h.Stopping, cancel)()
	return h.DeliverInto(ctx, task, req, DeliveredByOperator)
}

// pendingRoot counts the open deliveries of a root; done closes with the last.
type pendingRoot struct {
	open int
	done chan struct{}
}

// DeliverInto merges the work of a task into a branch, for actor.
func (h *Deliverer) DeliverInto(ctx context.Context, task tasks.Task, req client.DeliverTaskRequest, actor string) (client.Integration, error) {
	d, err := h.PlanDelivery(ctx, task, req, actor)
	if err != nil {
		if actor == DeliveredAuto {
			return client.Integration{}, h.failAuto(ctx, d, err)
		}
		return client.Integration{}, err
	}
	release, err := h.deliveries.Acquire(ctx, d.project.Root, 1, func() error { return nil })
	if err != nil {
		if actor == DeliveredAuto {
			err = h.failAuto(ctx, d, err)
		}
		return client.Integration{}, err
	}
	defer release()
	last, err := h.LastDelivery(ctx, task.ID)
	if err != nil {
		return client.Integration{}, err
	}
	if last != nil && last.State == client.IntegrationRunning {
		// Nothing else delivers here now, so this one could not record its end.
		stopped := d
		stopped.Integration = *last
		landed, err := h.finishLanded(ctx, stopped)
		if err != nil {
			return client.Integration{}, err
		}
		if landed {
			stopped.State = client.IntegrationDelivered
			last = &stopped.Integration
		}
	}
	if last != nil && last.State == client.IntegrationDelivered {
		if req.Into != "" && req.Into != last.Into {
			return client.Integration{}, fmt.Errorf("%w: task %s was already delivered into %s", storage.ErrConflict, task.ID, last.Into)
		}
		return *last, nil
	}
	if req.DryRun {
		if _, _, err := h.MergeTask(ctx, d); err != nil {
			return client.Integration{}, &fault.Error{Kind: fault.DeliveryFailed, Err: explainConflict(d, err)}
		}
		d.State = client.IntegrationPending
		return d.Integration, nil
	}
	// The success of the task already announced its automatic delivery.
	if last == nil || last.State != client.IntegrationRunning || actor != DeliveredAuto {
		if err := h.RecordDelivery(ctx, d, tasks.DeliveryStarted); err != nil {
			return client.Integration{}, err
		}
	}
	if err := h.integrate(ctx, &d); err != nil {
		if actor == DeliveredAuto {
			return client.Integration{}, h.failAuto(ctx, d, err)
		}
		return client.Integration{}, h.failDelivery(ctx, d, err)
	}
	return h.finishDelivery(ctx, d)
}

// defaultTarget returns the first branch of the integrate rule, else the
// branch the task's workspace started from, else "".
func (h *Deliverer) defaultTarget(ctx context.Context, id string, rails workflows.Rails) (string, error) {
	// A resolution goes into the branch that it was made for.
	resolution, err := h.resolutionByID(ctx, id)
	if err != nil {
		return "", err
	}
	if resolution != nil {
		return resolution.Into, nil
	}
	if rule := rails.Git.Integrate; rule != nil {
		return rule.Into[0], nil
	}
	events, err := h.Store.Events(ctx, id, tasks.WorkspaceCreated)
	if err != nil || len(events) == 0 {
		return "", err
	}
	var created WorkspaceCreated
	err = json.Unmarshal(events[len(events)-1].Data, &created)
	return created.Branch, err
}

// protectedBranch ignores case, as some file systems do for branch names.
func protectedBranch(rails workflows.Rails, branch string) bool {
	return slices.ContainsFunc(rails.Git.ProtectedBranches, func(p string) bool { return strings.EqualFold(p, branch) })
}

// markProtected says in value whether its target is protected and, if so,
// whether project has no check to test the work with.
func markProtected(value *client.Integration, rails workflows.Rails, project workflows.Project) {
	value.Protected = protectedBranch(rails, value.Into)
	value.Untested = value.Protected && len(project.Check.Argv) == 0
}

// checkConfirmed refuses a protected target unless a person repeated its name.
// A dry run needs no confirmation because it moves nothing.
func checkConfirmed(d delivery, req client.DeliverTaskRequest) error {
	confirmed := req.ConfirmProtected == d.Into
	switch {
	case !d.Protected && (confirmed || req.ConfirmProtected == ""):
		return nil
	case !d.Protected:
		return &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("confirm_protected names %s, but the target is %s", req.ConfirmProtected, d.Into)}
	case d.Actor.Kind != DeliveredByOperator:
		return &fault.Error{Kind: fault.RailBlocked, Err: fmt.Errorf("branch %s is protected by rails.git.protected_branches", d.Into)}
	case confirmed || req.DryRun:
		return nil
	}
	untested := ""
	if d.Untested {
		untested = "; the project has no check, so nothing was tested"
	}
	return &fault.Error{Kind: fault.RailBlocked, Err: fmt.Errorf("branch %s is protected by rails.git.protected_branches; to deliver into it, a person repeats its name with --confirm-protected (confirm_protected in the API)%s", d.Into, untested)}
}

// PlanDelivery resolves where and how task is delivered for actor. It changes
// nothing. With an error, the returned delivery holds what was already resolved.
func (h *Deliverer) PlanDelivery(ctx context.Context, task tasks.Task, req client.DeliverTaskRequest, actor string) (delivery, error) {
	d := delivery{task: task}
	if tasks.IsParallelWorkflow(task.Workflow) {
		return d, storage.Describe(storage.ErrConflict, "parallel branch work belongs to its parent")
	}
	d.Actor.Kind = actor
	d.Into, d.Method, d.KeepBranch = req.Into, req.Method, req.KeepBranch
	git, ok := h.Workspaces.(integrator)
	if !ok {
		return d, errors.New("workspace does not support delivery into a branch")
	}
	d.Git = git
	pinned, rails, err := h.Catalogs.TaskRails(ctx, task)
	if err != nil {
		return d, err
	}
	d.project = pinned.Projects[task.Project]
	// Without a rule the check runs when the project has one.
	d.check = len(d.project.Check.Argv) > 0
	if rule := rails.Git.Integrate; rule != nil {
		if rule.RequireCheck && !d.check {
			return d, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("rails.git.integrate requires a check and project %s has none", task.Project)}
		}
		d.check = rule.RequireCheck
		if d.Method == "" {
			d.Method = rule.Method
		}
	}
	switch d.Method {
	case "":
		d.Method = workflows.IntegrateMerge
	case workflows.IntegrateMerge, workflows.IntegrateSquash:
	default:
		return d, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("unknown method %q; use %s or %s", d.Method, workflows.IntegrateMerge, workflows.IntegrateSquash)}
	}
	if d.Into == "" {
		if d.Into, err = h.defaultTarget(ctx, task.ID, rails); err != nil {
			return d, err
		}
	}
	if d.Into == "" {
		return d, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("task %s records no base branch; name the target branch", task.ID)}
	}
	markProtected(&d.Integration, rails, d.project)
	if err := checkConfirmed(d, req); err != nil {
		return d, err
	}
	if d.Into == task.Delivery.Branch {
		return d, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("branch %s is the task's own branch", d.Into)}
	}
	if d.Protected {
		// The rails cannot turn the check off here.
		d.check = !d.Untested
	}
	if _, err := git.BranchTip(ctx, d.project.Root, d.Into); err != nil {
		return d, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	return d, nil
}

// integrate merges the work and moves the target branch to it. It starts over
// when the branch moved meanwhile, so a checked tree is what lands.
func (h *Deliverer) integrate(ctx context.Context, d *delivery) error {
	for range deliveryAttempts {
		tip, merged, err := h.MergeTask(ctx, *d)
		if err != nil {
			return err
		}
		if merged != tip && d.check {
			if err := h.checkMerged(ctx, d, merged); err != nil {
				return err
			}
		}
		d.Commit = merged
		if merged == tip {
			return nil
		}
		err = h.land(ctx, *d, tip)
		if !errors.Is(err, workspaces.ErrMoved) {
			return err
		}
		d.Commit = ""
	}
	return fmt.Errorf("branch %s moved %d times during the delivery; deliver again", d.Into, deliveryAttempts)
}

// MergeTask builds the merge commit. The commit equals tip when the target
// already has the work; otherwise the target is free to move.
func (h *Deliverer) MergeTask(ctx context.Context, d delivery) (tip, merged string, err error) {
	message := deliverySubject(d.task)
	if d.Method == workflows.IntegrateMerge {
		message = `Merge "` + message + `"`
	}
	h.GitLock.Lock()
	defer h.GitLock.Unlock()
	if err := h.checkResolved(ctx, d); err != nil {
		return "", "", err
	}
	tip, merged, err = d.Git.Merge(ctx, d.project.Root, d.Into, d.task.Delivery.Commit, message, d.Method == workflows.IntegrateSquash)
	if err == nil && merged != tip {
		_, err = d.Git.CheckTarget(ctx, d.project.Root, d.Into, merged)
	}
	return tip, merged, err
}

// checkMerged runs the project check and lint on the merged commit in a
// temporary workspace.
func (h *Deliverer) checkMerged(ctx context.Context, d *delivery, commit string) error {
	release, err := h.CheckSlots.Acquire(ctx, d.task.Project, d.project.Check.MaxParallel, func() error { return nil })
	if err != nil {
		return err
	}
	defer release()
	path := h.Files.Delivery(d.task.ID)
	h.GitLock.Lock()
	err = d.Git.Checkout(ctx, d.project.Root, path, commit, d.Into)
	h.GitLock.Unlock()
	defer func() {
		if err := h.RemoveWorkspace(context.WithoutCancel(ctx), d.project.Root, path); err != nil {
			log.Printf("task %s: remove the delivery workspace: %v", d.task.ID, err)
		}
	}()
	if err != nil {
		return err
	}
	artifacts := h.Files.TaskArtifacts(d.task.ID)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return err
	}
	cache, unuse, err := h.Caches.UseForChecks(ctx, d.task.Project)
	if err != nil {
		return err
	}
	defer unuse()
	for _, command := range []workflows.Command{d.project.Setup, d.project.Check, d.project.Lint} {
		if len(command.Argv) == 0 {
			continue
		}
		agent, err := h.NewAgent(checks.Adapter, agents.Options{Argv: command.Argv})
		if err != nil {
			return err
		}
		logPath := statedir.FreshLog(artifacts, "deliver")
		if d.Log, err = h.Files.Relative(logPath); err != nil {
			return err
		}
		result, err := agent.Run(ctx, agents.Step{Workspace: path, LogPath: logPath, Timeout: command.Timeout, BuildCache: cache}, nil)
		if err != nil {
			return fmt.Errorf("check the merged work: %w", err)
		}
		if result.ExitCode != 0 {
			return fmt.Errorf("%s failed on the merged work with exit status %d; see %s", command.Argv[0], result.ExitCode, d.Log)
		}
	}
	return nil
}

// land moves the target branch from tip to the merged commit. The commit is
// recorded first, so a restart can tell whether the branch moved.
func (h *Deliverer) land(ctx context.Context, d delivery, tip string) error {
	if d.Actor.Kind == DeliveredAuto {
		// No automatic delivery moves a branch once PauseAutonomy returned.
		h.Switch.Lock.RLock()
		defer h.Switch.Lock.RUnlock()
		if h.Switch.AutonomyPaused(ctx) {
			return errors.New("autonomy was paused before the branch moved")
		}
	}
	if err := h.stillAllowed(ctx, d); err != nil {
		return err
	}
	h.GitLock.Lock()
	defer h.GitLock.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.RecordDelivery(ctx, d, tasks.DeliveryStarted); err != nil {
		return err
	}
	// Stopping halfway could leave a user's checkout half updated.
	return d.Git.Land(context.WithoutCancel(ctx), d.project.Root, d.Into, tip, d.Commit)
}

// stillAllowed reads the rails again before the branch moves, because they can
// narrow while the check runs.
func (h *Deliverer) stillAllowed(ctx context.Context, d delivery) error {
	_, rails, err := h.Catalogs.TaskRails(ctx, d.task)
	if err != nil {
		return err
	}
	switch {
	case !d.Protected && protectedBranch(rails, d.Into):
		return &fault.Error{Kind: fault.RailBlocked, Err: fmt.Errorf("branch %s became protected during the delivery", d.Into)}
	case d.Actor.Kind == DeliveredAuto && rails.Git.Integrate == nil:
		return &fault.Error{Kind: fault.RailBlocked, Err: errors.New("rails.git.integrate was removed during the delivery")}
	case d.Actor.Kind == DeliveredAuto && !slices.Contains(rails.Git.Integrate.Into, d.Into):
		return &fault.Error{Kind: fault.RailBlocked, Err: fmt.Errorf("rails.git.integrate no longer names branch %s", d.Into)}
	}
	return nil
}

// finishDelivery deletes the task branch of a delivery whose target has the
// work, unless it is kept, and records the delivery. The record comes last, so
// a daemon that dies in between finishes both when it starts again.
func (h *Deliverer) finishDelivery(ctx context.Context, d delivery) (client.Integration, error) {
	if !d.KeepBranch {
		h.GitLock.Lock()
		err := d.Git.DeleteBranch(context.WithoutCancel(ctx), d.project.Root, d.task.Delivery.Branch, d.task.Delivery.Commit)
		h.GitLock.Unlock()
		if err != nil {
			log.Printf("task %s: the delivered task branch stays: %v", d.task.ID, err)
		}
	}
	if err := h.RecordDelivery(ctx, d, tasks.Delivered); err != nil {
		return client.Integration{}, err
	}
	d.State = client.IntegrationDelivered
	return d.Integration, nil
}

// finishLanded finishes a delivery that stopped after its branch moved. It
// reports false if the branch does not have the recorded commit.
func (h *Deliverer) finishLanded(ctx context.Context, d delivery) (bool, error) {
	if d.Commit == "" {
		return false, nil
	}
	landed, err := d.Git.Contains(ctx, d.project.Root, d.Into, d.Commit)
	if err != nil || !landed {
		return false, err
	}
	_, err = h.finishDelivery(ctx, d)
	return err == nil, err
}

// failDelivery records why a delivery failed and returns the failure.
func (h *Deliverer) failDelivery(ctx context.Context, d delivery, cause error) error {
	d.Commit, d.Reason = "", risk.Clip(cause.Error(), 500)
	if conflict, ok := errors.AsType[*workspaces.ConflictError](cause); ok {
		d.Reason, d.Conflicts = "the merge into "+d.Into+" has conflicts", conflict.Files
	}
	return &fault.Error{Kind: fault.DeliveryFailed, Err: errors.Join(explainConflict(d, cause), h.RecordDelivery(ctx, d, tasks.DeliveryFailed))}
}

// explainConflict adds to a conflict what the person can do about it.
func explainConflict(d delivery, err error) error {
	if _, ok := errors.AsType[*workspaces.ConflictError](err); !ok {
		return err
	}
	return fmt.Errorf("%w; to resolve them, merge %s into %s in your checkout with git, then deliver again, or return them to the team with goworker resolve %s --into %s", err, d.task.Delivery.Branch, d.Into, d.task.ID, d.Into)
}

// RecordDelivery records a delivery event, dropping conflicts from the end to
// fit. The event is written even when ctx ended the delivery.
func (h *Deliverer) RecordDelivery(ctx context.Context, d delivery, kind tasks.EventKind) error {
	// The event's kind and time say these.
	d.State, d.At = "", nil
	for {
		data, err := json.Marshal(d.Integration)
		if err != nil {
			return err
		}
		if len(data) <= storage.MaxAgentEventBytes || len(d.Conflicts) == 0 {
			return h.Store.RecordTaskEvent(context.WithoutCancel(ctx), d.task.ID, tasks.Event{Kind: kind, Step: d.task.Step, Data: data})
		}
		d.Conflicts = d.Conflicts[:len(d.Conflicts)-1]
	}
}

// target is a branch of a project that work can go into.
type target struct{ root, branch string }
