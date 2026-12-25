package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Actors of a delivery.
const (
	deliveredByOperator = tasks.ActorOperator
	deliveredAuto       = tasks.ActorAuto
)

// deliveryAttempts is how often a delivery merges again because its target
// branch moved meanwhile.
const deliveryAttempts = 3

// deliveryResumes is how often a start resumes the same automatic delivery
// that the daemon stopped. A check that kills the daemon would repeat forever.
const deliveryResumes = 3

// deliveryBranchPrefix is the folder of the branches that hold the work of tasks.
const deliveryBranchPrefix = "goworker"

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
}

// workspaceCreated is the data of a workspace_created event.
type workspaceCreated struct {
	Branch string `json:"branch"`
}

// delivery is one run of a task's work into a branch. Its Integration is the
// data of the events it records.
type delivery struct {
	client.Integration
	task    tasks.Task
	project workflows.Project
	git     integrator
	// check says that the merged tree must pass the project check.
	check bool
}

// Deliver merges the approved commit of a succeeded task into a local branch
// for a person. It never pushes, and it writes to a protected branch only when
// req repeats the branch's name. A
// failure leaves the branch as it was and is recorded as delivery_failed;
// repeating a finished delivery returns it unchanged.
func (h *Hub) Deliver(ctx context.Context, id string, req client.DeliverTaskRequest) (client.Integration, error) {
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return client.Integration{}, err
	}
	if task.Status != tasks.Succeeded || task.Delivery == nil {
		return client.Integration{}, storage.Describe(storage.ErrConflict, "task %s is %s and has no work to deliver", id, task.Status)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(h.stopping, cancel)()
	return h.deliverInto(ctx, task, req, deliveredByOperator)
}

// pendingDeliveries holds the project roots whose succeeded tasks still have an
// automatic delivery ahead, so the next workspace of a root starts from the
// branch tip that delivery leaves. The zero value is ready to use.
type pendingDeliveries struct {
	mu    sync.Mutex
	roots map[string]*pendingRoot
	// roots of the tasks that hold one, by task.
	tasks map[string]string
}

// pendingRoot counts the open deliveries of a root; done closes with the last.
type pendingRoot struct {
	open int
	done chan struct{}
}

// begin marks the delivery of task, a task of the project at root, as pending.
func (p *pendingDeliveries) begin(id, root string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.tasks[id]; ok {
		return
	}
	if p.tasks == nil {
		p.tasks, p.roots = make(map[string]string), make(map[string]*pendingRoot)
	}
	if p.roots[root] == nil {
		p.roots[root] = &pendingRoot{done: make(chan struct{})}
	}
	p.tasks[id] = root
	p.roots[root].open++
}

// end marks the delivery of a task as ended, delivered, failed or never started.
func (p *pendingDeliveries) end(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	root, ok := p.tasks[id]
	if !ok {
		return
	}
	delete(p.tasks, id)
	p.roots[root].open--
	if p.roots[root].open == 0 {
		close(p.roots[root].done)
		delete(p.roots, root)
	}
}

// wait blocks until no automatic delivery of the root is pending. Cancelling
// ctx stops the wait.
func (p *pendingDeliveries) wait(ctx context.Context, root string) error {
	for {
		p.mu.Lock()
		pending := p.roots[root]
		p.mu.Unlock()
		if pending == nil {
			return nil
		}
		select {
		case <-pending.done:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// holdDelivery marks the automatic delivery of a task that is about to succeed
// as pending, before the task frees its slot. autoDeliver ends the mark. It
// returns work with the target of that delivery, which the store records with
// the success: a daemon that dies before the delivery starts finds it again.
func (h *Hub) holdDelivery(task tasks.Task, root string, work tasks.Delivery) tasks.Delivery {
	ctx := context.Background()
	_, rails, err := h.taskRails(ctx, task)
	if err != nil || rails.Git.Integrate == nil {
		return work
	}
	h.pending.begin(task.ID, root)
	if work.Branch != "" && !h.autonomyPaused(ctx) {
		work.Into = rails.Git.Integrate.Into[0]
		work.Method = cmp.Or(rails.Git.Integrate.Method, workflows.IntegrateMerge)
	}
	return work
}

// waitForDelivery holds the creation of a task's workspace until the automatic
// deliveries of its project root ended, so it starts from the branch they
// moved. It waits before any lock or slot is taken, which the deliveries need.
// An existing workspace is resumed without waiting.
func (h *Hub) waitForDelivery(ctx context.Context, workspace, root string) error {
	if _, err := os.Stat(workspace); err == nil {
		return nil
	}
	if err := h.pending.wait(ctx, root); err != nil {
		return fmt.Errorf("wait for the automatic delivery of the previous task: %w", err)
	}
	return nil
}

// autoDeliver starts the delivery that rails.git.integrate asks for once a
// task succeeded, unless autonomy is paused. ctx ends it with the daemon.
func (h *Hub) autoDeliver(ctx context.Context, id string) {
	if !h.startAutoDelivery(ctx, id) {
		h.pending.end(id)
	}
}

// startAutoDelivery reports whether it started a delivery in the background,
// which then ends the task's pending mark itself.
func (h *Hub) startAutoDelivery(ctx context.Context, id string) bool {
	// The daemon may already be stopping, and these reads must still work.
	readCtx := context.WithoutCancel(ctx)
	task, err := h.db.Get(readCtx, id)
	if err != nil || task.Status != tasks.Succeeded || task.Delivery == nil {
		return false
	}
	_, rails, err := h.taskRails(readCtx, task)
	switch {
	case err != nil:
	case rails.Git.Integrate == nil:
		err = errors.New("rails.git.integrate was removed before the delivery started")
	case h.autonomyPaused(readCtx):
		err = errors.New("autonomy was paused before the delivery started")
	}
	if err != nil {
		h.dropAutoDelivery(readCtx, task, err)
		return false
	}
	h.background.Go(func() {
		defer h.pending.end(id)
		if _, err := h.deliverInto(ctx, task, client.DeliverTaskRequest{}, deliveredAuto); err != nil {
			log.Printf("task %s: automatic delivery: %v", id, err)
		}
	})
	return true
}

// dropAutoDelivery fails on record the delivery that was announced when task
// succeeded and that cause now prevents. Without one there is nothing to say.
func (h *Hub) dropAutoDelivery(ctx context.Context, task tasks.Task, cause error) {
	last, err := h.lastDelivery(ctx, task.ID)
	if err == nil && (last == nil || last.State != client.IntegrationRunning) {
		return
	}
	if err == nil {
		err = h.failDelivery(ctx, delivery{Integration: *last, task: task}, cause)
	}
	log.Printf("task %s: automatic delivery: %v", task.ID, err)
}

func (h *Hub) deliverInto(ctx context.Context, task tasks.Task, req client.DeliverTaskRequest, actor string) (client.Integration, error) {
	d, err := h.planDelivery(ctx, task, req, actor)
	if err != nil {
		if actor == deliveredAuto {
			return client.Integration{}, h.failAuto(ctx, d, err)
		}
		return client.Integration{}, err
	}
	release, err := h.deliveries.Acquire(ctx, d.project.Root, 1, func() error { return nil })
	if err != nil {
		if actor == deliveredAuto {
			err = h.failAuto(ctx, d, err)
		}
		return client.Integration{}, err
	}
	defer release()
	last, err := h.lastDelivery(ctx, task.ID)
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
		if _, _, err := h.mergeTask(ctx, d); err != nil {
			return client.Integration{}, &Error{Kind: DeliveryFailed, Err: explainConflict(d, err)}
		}
		d.State = client.IntegrationPending
		return d.Integration, nil
	}
	// The success of the task already announced its automatic delivery.
	if last == nil || last.State != client.IntegrationRunning || actor != deliveredAuto {
		if err := h.recordDelivery(ctx, d, tasks.DeliveryStarted); err != nil {
			return client.Integration{}, err
		}
	}
	if err := h.integrate(ctx, &d); err != nil {
		if actor == deliveredAuto {
			return client.Integration{}, h.failAuto(ctx, d, err)
		}
		return client.Integration{}, h.failDelivery(ctx, d, err)
	}
	return h.finishDelivery(ctx, d)
}

// failAuto ends an automatic delivery with cause. While the daemon stops, ctx
// is done and cause may be only the stop, such as a check that was killed: the
// delivery then stays started, and the next start resumes it.
func (h *Hub) failAuto(ctx context.Context, d delivery, cause error) error {
	if ctx.Err() != nil {
		return &Error{Kind: DeliveryFailed, Err: cause}
	}
	return h.failDelivery(ctx, d, cause)
}

// taskRails returns the task's pinned catalog and the stricter of its
// pinned and the active rails.
func (h *Hub) taskRails(ctx context.Context, task tasks.Task) (workflows.Catalog, workflows.Rails, error) {
	revision, err := h.db.Revision(ctx, task.Revision)
	if err != nil {
		return workflows.Catalog{}, workflows.Rails{}, err
	}
	pinned, err := h.catalog(revision)
	if err != nil {
		return workflows.Catalog{}, workflows.Rails{}, err
	}
	active, err := h.activeCatalog(ctx)
	if err != nil {
		return workflows.Catalog{}, workflows.Rails{}, err
	}
	return pinned, workflows.StricterRails(workflows.EffectiveRails(pinned, task.Project, task.Workflow),
		workflows.EffectiveRails(active, task.Project, task.Workflow)), nil
}

// defaultTarget returns the first branch of the integrate rule, else the
// branch the task's workspace started from, else "".
func (h *Hub) defaultTarget(ctx context.Context, id string, rails workflows.Rails) (string, error) {
	if rule := rails.Git.Integrate; rule != nil {
		return rule.Into[0], nil
	}
	events, err := h.db.Events(ctx, id, tasks.WorkspaceCreated)
	if err != nil || len(events) == 0 {
		return "", err
	}
	var created workspaceCreated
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
		return &Error{Kind: InputInvalid, Err: fmt.Errorf("confirm_protected names %s, but the target is %s", req.ConfirmProtected, d.Into)}
	case d.Actor.Kind != deliveredByOperator:
		return &Error{Kind: RailBlocked, Err: fmt.Errorf("branch %s is protected by rails.git.protected_branches", d.Into)}
	case confirmed || req.DryRun:
		return nil
	}
	untested := ""
	if d.Untested {
		untested = "; the project has no check, so nothing was tested"
	}
	return &Error{Kind: RailBlocked, Err: fmt.Errorf("branch %s is protected by rails.git.protected_branches; to deliver into it, a person repeats its name with --confirm-protected (confirm_protected in the API)%s", d.Into, untested)}
}

// planDelivery resolves where and how task is delivered for actor. It changes
// nothing. With an error, the returned delivery holds what was already resolved.
func (h *Hub) planDelivery(ctx context.Context, task tasks.Task, req client.DeliverTaskRequest, actor string) (delivery, error) {
	d := delivery{task: task}
	d.Actor.Kind = actor
	d.Into, d.Method, d.KeepBranch = req.Into, req.Method, req.KeepBranch
	git, ok := h.ws.(integrator)
	if !ok {
		return d, errors.New("workspace does not support delivery into a branch")
	}
	d.git = git
	pinned, rails, err := h.taskRails(ctx, task)
	if err != nil {
		return d, err
	}
	d.project = pinned.Projects[task.Project]
	// Without a rule the check runs when the project has one.
	d.check = len(d.project.Check.Argv) > 0
	if rule := rails.Git.Integrate; rule != nil {
		if rule.RequireCheck && !d.check {
			return d, &Error{Kind: InputInvalid, Err: fmt.Errorf("rails.git.integrate requires a check and project %s has none", task.Project)}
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
		return d, &Error{Kind: InputInvalid, Err: fmt.Errorf("unknown method %q; use %s or %s", d.Method, workflows.IntegrateMerge, workflows.IntegrateSquash)}
	}
	if d.Into == "" {
		if d.Into, err = h.defaultTarget(ctx, task.ID, rails); err != nil {
			return d, err
		}
	}
	if d.Into == "" {
		return d, &Error{Kind: InputInvalid, Err: fmt.Errorf("task %s records no base branch; name the target branch", task.ID)}
	}
	markProtected(&d.Integration, rails, d.project)
	if err := checkConfirmed(d, req); err != nil {
		return d, err
	}
	if d.Into == task.Delivery.Branch {
		return d, &Error{Kind: InputInvalid, Err: fmt.Errorf("branch %s is the task's own branch", d.Into)}
	}
	if d.Protected {
		// The rails cannot turn the check off here.
		d.check = !d.Untested
	}
	if _, err := git.BranchTip(ctx, d.project.Root, d.Into); err != nil {
		return d, &Error{Kind: InputInvalid, Err: err}
	}
	return d, nil
}

// integrate merges the work and moves the target branch to it. It starts over
// when the branch moved meanwhile, so a checked tree is what lands.
func (h *Hub) integrate(ctx context.Context, d *delivery) error {
	for range deliveryAttempts {
		tip, merged, err := h.mergeTask(ctx, *d)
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

// mergeTask builds the merge commit. The commit equals tip when the target
// already has the work; otherwise the target is free to move.
func (h *Hub) mergeTask(ctx context.Context, d delivery) (tip, merged string, err error) {
	message := deliverySubject(d.task)
	if d.Method == workflows.IntegrateMerge {
		message = `Merge "` + message + `"`
	}
	h.gitMu.Lock()
	defer h.gitMu.Unlock()
	tip, merged, err = d.git.Merge(ctx, d.project.Root, d.Into, d.task.Delivery.Commit, message, d.Method == workflows.IntegrateSquash)
	if err == nil && merged != tip {
		_, err = d.git.CheckTarget(ctx, d.project.Root, d.Into, merged)
	}
	return tip, merged, err
}

// checkMerged runs the project check and lint on the merged commit in a
// temporary workspace.
func (h *Hub) checkMerged(ctx context.Context, d *delivery, commit string) error {
	release, err := h.checkSlots.Acquire(ctx, d.task.Project, d.project.Check.MaxParallel, func() error { return nil })
	if err != nil {
		return err
	}
	defer release()
	path := h.files.Delivery(d.task.ID)
	h.gitMu.Lock()
	err = d.git.Checkout(ctx, d.project.Root, path, commit, d.Into)
	h.gitMu.Unlock()
	defer func() {
		if err := h.removeWorkspace(context.WithoutCancel(ctx), d.project.Root, path); err != nil {
			log.Printf("task %s: remove the delivery workspace: %v", d.task.ID, err)
		}
	}()
	if err != nil {
		return err
	}
	artifacts := h.files.TaskArtifacts(d.task.ID)
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		return err
	}
	for _, command := range []workflows.Command{d.project.Setup, d.project.Check, d.project.Lint} {
		if len(command.Argv) == 0 {
			continue
		}
		agent, err := h.newAgent(checkAdapter, agents.Options{Argv: command.Argv})
		if err != nil {
			return err
		}
		logPath := statedir.FreshLog(artifacts, "deliver")
		if d.Log, err = h.files.Relative(logPath); err != nil {
			return err
		}
		result, err := agent.Run(ctx, agents.Step{Workspace: path, LogPath: logPath, Timeout: command.Timeout}, nil)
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
func (h *Hub) land(ctx context.Context, d delivery, tip string) error {
	if d.Actor.Kind == deliveredAuto {
		// No automatic delivery moves a branch once PauseAutonomy returned.
		h.autonomy.RLock()
		defer h.autonomy.RUnlock()
		if h.autonomyPaused(ctx) {
			return errors.New("autonomy was paused before the branch moved")
		}
	}
	if err := h.stillAllowed(ctx, d); err != nil {
		return err
	}
	h.gitMu.Lock()
	defer h.gitMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.recordDelivery(ctx, d, tasks.DeliveryStarted); err != nil {
		return err
	}
	// Stopping halfway could leave a user's checkout half updated.
	return d.git.Land(context.WithoutCancel(ctx), d.project.Root, d.Into, tip, d.Commit)
}

// stillAllowed reads the rails again before the branch moves, because they can
// narrow while the check runs.
func (h *Hub) stillAllowed(ctx context.Context, d delivery) error {
	_, rails, err := h.taskRails(ctx, d.task)
	if err != nil {
		return err
	}
	switch {
	case !d.Protected && protectedBranch(rails, d.Into):
		return &Error{Kind: RailBlocked, Err: fmt.Errorf("branch %s became protected during the delivery", d.Into)}
	case d.Actor.Kind == deliveredAuto && rails.Git.Integrate == nil:
		return &Error{Kind: RailBlocked, Err: errors.New("rails.git.integrate was removed during the delivery")}
	case d.Actor.Kind == deliveredAuto && !slices.Contains(rails.Git.Integrate.Into, d.Into):
		return &Error{Kind: RailBlocked, Err: fmt.Errorf("rails.git.integrate no longer names branch %s", d.Into)}
	}
	return nil
}

// finishDelivery deletes the task branch of a delivery whose target has the
// work, unless it is kept, and records the delivery. The record comes last, so
// a daemon that dies in between finishes both when it starts again.
func (h *Hub) finishDelivery(ctx context.Context, d delivery) (client.Integration, error) {
	if !d.KeepBranch {
		h.gitMu.Lock()
		err := d.git.DeleteBranch(context.WithoutCancel(ctx), d.project.Root, d.task.Delivery.Branch, d.task.Delivery.Commit)
		h.gitMu.Unlock()
		if err != nil {
			log.Printf("task %s: the delivered task branch stays: %v", d.task.ID, err)
		}
	}
	if err := h.recordDelivery(ctx, d, tasks.Delivered); err != nil {
		return client.Integration{}, err
	}
	d.State = client.IntegrationDelivered
	return d.Integration, nil
}

// finishLanded finishes a delivery that stopped after its branch moved. It
// reports false if the branch does not have the recorded commit.
func (h *Hub) finishLanded(ctx context.Context, d delivery) (bool, error) {
	if d.Commit == "" {
		return false, nil
	}
	landed, err := d.git.Contains(ctx, d.project.Root, d.Into, d.Commit)
	if err != nil || !landed {
		return false, err
	}
	_, err = h.finishDelivery(ctx, d)
	return err == nil, err
}

// failDelivery records why a delivery failed and returns the failure.
func (h *Hub) failDelivery(ctx context.Context, d delivery, cause error) error {
	d.Commit, d.Reason = "", risk.Clip(cause.Error(), 500)
	if conflict, ok := errors.AsType[*workspaces.ConflictError](cause); ok {
		d.Reason, d.Conflicts = "the merge into "+d.Into+" has conflicts", conflict.Files
	}
	return &Error{Kind: DeliveryFailed, Err: errors.Join(explainConflict(d, cause), h.recordDelivery(ctx, d, tasks.DeliveryFailed))}
}

// explainConflict adds to a conflict what the person can do about it.
func explainConflict(d delivery, err error) error {
	if _, ok := errors.AsType[*workspaces.ConflictError](err); !ok {
		return err
	}
	return fmt.Errorf("%w; to resolve them, merge %s into %s in your checkout with git, then deliver again", err, d.task.Delivery.Branch, d.Into)
}

// recordDelivery records a delivery event, dropping conflicts from the end to
// fit. The event is written even when ctx ended the delivery.
func (h *Hub) recordDelivery(ctx context.Context, d delivery, kind tasks.EventKind) error {
	// The event's kind and time say these.
	d.State, d.At = "", nil
	for {
		data, err := json.Marshal(d.Integration)
		if err != nil {
			return err
		}
		if len(data) <= storage.MaxAgentEventBytes || len(d.Conflicts) == 0 {
			return h.db.RecordTaskEvent(context.WithoutCancel(ctx), d.task.ID, tasks.Event{Kind: kind, Step: d.task.Step, Data: data})
		}
		d.Conflicts = d.Conflicts[:len(d.Conflicts)-1]
	}
}

// lastDelivery returns the recorded state of a task's delivery, or nil.
func (h *Hub) lastDelivery(ctx context.Context, id string) (*client.Integration, error) {
	events, err := h.db.Events(ctx, id, tasks.DeliveryStarted, tasks.Delivered, tasks.DeliveryFailed)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	return ReadIntegration(events[len(events)-1])
}

// ReadIntegration decodes a delivery event.
func ReadIntegration(event tasks.Event) (*client.Integration, error) {
	var value client.Integration
	if err := json.Unmarshal(event.Data, &value); err != nil {
		return nil, fmt.Errorf("decode %s event: %w", event.Kind, err)
	}
	switch event.Kind {
	case tasks.Delivered:
		value.State = client.IntegrationDelivered
	case tasks.DeliveryFailed:
		value.State = client.IntegrationFailed
	default:
		value.State = client.IntegrationRunning
	}
	value.At = &event.At
	return &value, nil
}

// Integration returns where a task's work stands on its way into a branch,
// or nil if the task left no work.
func (h *Hub) Integration(ctx context.Context, task tasks.Task) (*client.Integration, error) {
	if task.Status != tasks.Succeeded || task.Delivery == nil {
		return nil, nil
	}
	value, err := h.lastDelivery(ctx, task.ID)
	if err != nil || value != nil && value.State != client.IntegrationFailed {
		return value, err
	}
	pinned, rails, err := h.taskRails(ctx, task)
	if err != nil {
		return nil, err
	}
	if value == nil {
		value = &client.Integration{State: client.IntegrationPending}
		if value.Into, err = h.defaultTarget(ctx, task.ID, rails); err != nil {
			return nil, err
		}
	}
	// A failed delivery can be repeated, under the rails of today.
	markProtected(value, rails, pinned.Projects[task.Project])
	return value, nil
}

// ReadyWork is finished work that waits on its own branch.
type ReadyWork struct {
	Task tasks.Task
	// Into is the branch that a delivery uses by default, empty if there is none.
	Into string
}

// ReadyToDeliver picks from list, newest first, the succeeded tasks whose work a
// person can still deliver. last holds the last delivery event of each task. It
// leaves out the work that a later task built on, which comes with that task,
// and the work whose branch a person deleted or merged with git.
func (h *Hub) ReadyToDeliver(ctx context.Context, list []tasks.Task, last map[string]tasks.Event) []ReadyWork {
	base := make(map[string]string, len(list))
	carried := map[string]bool{}
	for _, task := range list {
		base[task.ID] = task.BaseTaskID
		if task.Status != tasks.Succeeded || task.Delivery == nil {
			continue
		}
		for id := task.BaseTaskID; id != "" && !carried[id]; id = base[id] {
			carried[id] = true
		}
	}
	var ready []ReadyWork
	waits := map[target]func(branch string) bool{}
	for _, task := range slices.Backward(list) {
		_, touched := last[task.ID]
		if task.Status != tasks.Succeeded || task.Delivery == nil || touched || carried[task.ID] {
			continue
		}
		work, root := h.readyWork(ctx, task)
		to := target{root: root, branch: work.Into}
		if waits[to] == nil {
			waits[to] = h.undelivered(ctx, to)
		}
		if waits[to](task.Delivery.Branch) {
			ready = append(ready, work)
		}
	}
	return ready
}

// target is a branch of a project that work can go into.
type target struct{ root, branch string }

// undelivered asks git once which task branches are not in a target. Without
// an answer it says that every branch waits, so no work gets lost from sight.
func (h *Hub) undelivered(ctx context.Context, to target) func(branch string) bool {
	all := func(string) bool { return true }
	git, ok := h.ws.(integrator)
	if !ok || to.root == "" {
		return all
	}
	open, err := git.Undelivered(ctx, to.root, deliveryBranchPrefix, to.branch)
	if err != nil {
		return all
	}
	return func(branch string) bool { return slices.Contains(open, branch) }
}

// readyWork finds the default target of a task and the root of its project.
// Both are empty when its configuration cannot be read.
func (h *Hub) readyWork(ctx context.Context, task tasks.Task) (work ReadyWork, root string) {
	work.Task = task
	pinned, rails, err := h.taskRails(ctx, task)
	if err != nil {
		return work, ""
	}
	if into, err := h.defaultTarget(ctx, task.ID, rails); err == nil {
		work.Into = into
	}
	return work, pinned.Projects[task.Project].Root
}

// recoverDeliveries settles the deliveries that a stopped daemon left
// halfway: the ones whose branch moved are finished, the automatic ones that
// did not land are marked to resume, and the others fail. It returns the tasks
// to resume, which hold their project until autoDeliver ends the mark.
func (h *Hub) recoverDeliveries(ctx context.Context) (resume []string) {
	last, err := h.db.Deliveries(ctx)
	if err != nil {
		log.Printf("recover deliveries: %v", err)
		return nil
	}
	for id, event := range last {
		if event.Kind != tasks.DeliveryStarted {
			continue
		}
		again, err := h.recoverDelivery(ctx, id, event)
		if err != nil {
			log.Printf("task %s: recover its delivery: %v", id, err)
		}
		if again {
			resume = append(resume, id)
		}
	}
	return resume
}

func (h *Hub) recoverDelivery(ctx context.Context, id string, event tasks.Event) (resume bool, err error) {
	stopped, err := ReadIntegration(event)
	if err != nil {
		return false, err
	}
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return false, err
	}
	pinned, _, err := h.taskRails(ctx, task)
	if err != nil {
		return false, err
	}
	d := delivery{Integration: *stopped, task: task, project: pinned.Projects[task.Project]}
	git, ok := h.ws.(integrator)
	if !ok {
		return false, errors.New("workspace does not support delivery into a branch")
	}
	d.git = git
	removeErr := h.removeWorkspace(ctx, d.project.Root, h.files.Delivery(id))
	landed, err := h.finishLanded(ctx, d)
	if landed {
		return false, removeErr
	}
	cause := errors.New("the daemon stopped before the delivery finished")
	if err == nil && removeErr == nil && d.Actor.Kind == deliveredAuto {
		if cause = h.resumeDelivery(ctx, d); cause == nil {
			return true, nil
		}
	}
	_ = h.failDelivery(ctx, d, errors.Join(cause, err))
	return false, removeErr
}

// resumeDelivery records that the automatic delivery of d starts again and
// holds its project. The commit of the cut attempt is not kept: integrate
// builds the merge again from the tip of the target.
func (h *Hub) resumeDelivery(ctx context.Context, d delivery) error {
	events, err := h.db.Events(ctx, d.task.ID, tasks.DeliveryStarted, tasks.DeliveryFailed)
	if err != nil {
		return fmt.Errorf("read the delivery events: %w", err)
	}
	// The announcement and each resume start without a commit.
	stops := 0
	for _, event := range events {
		value, err := ReadIntegration(event)
		switch {
		case err != nil:
			return fmt.Errorf("read the delivery events: %w", err)
		case event.Kind == tasks.DeliveryFailed:
			stops = 0
		case value.Commit == "":
			stops++
		}
	}
	if stops > deliveryResumes {
		return fmt.Errorf("the daemon stopped %d times during this delivery", stops)
	}
	d.Commit, d.Log = "", ""
	if err := h.recordDelivery(ctx, d, tasks.DeliveryStarted); err != nil {
		return fmt.Errorf("record the new start: %w", err)
	}
	h.pending.begin(d.task.ID, d.project.Root)
	return nil
}
