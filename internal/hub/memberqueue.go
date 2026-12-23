package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// memberQueue grants places on team members to tasks that reach a role step.
// A member runs at most its max_parallel tasks at once. Waiting tasks are
// served in admission order (task Seq), so a fresh queue that tasks rejoin in
// any order after a restart serves them in the same order as before. The
// queue lives in memory: a waiting task keeps its dispatch slot and project
// reservation, and the zero value is ready to use.
type memberQueue struct {
	mu      sync.Mutex
	running map[string][]string // member name -> task IDs holding a place, in grant order
	waiters []*memberWaiter     // sorted by seq
}

// memberCandidate is a member a waiter may run on, with that member's limit in
// the waiter's own configuration revision.
type memberCandidate struct {
	name  string
	limit int
}

type memberWaiter struct {
	seq        int64
	task       string
	role       string
	candidates []memberCandidate
	granted    chan string
}

// acquire blocks until one of candidates has a free place for the task, then
// returns that member. queued runs once, outside the lock, with the task's
// one-based position among waiters for the same role when the task has to
// wait; an error from it abandons the wait. Cancelling ctx removes the waiter.
func (q *memberQueue) acquire(ctx context.Context, seq int64, task, role string, candidates []memberCandidate, queued func(position int) error) (string, error) {
	if len(candidates) == 0 {
		return "", fmt.Errorf("no team member of role %q can run this step", role)
	}
	waiter := &memberWaiter{seq: seq, task: task, role: role, candidates: candidates, granted: make(chan string, 1)}
	q.mu.Lock()
	at := slices.IndexFunc(q.waiters, func(w *memberWaiter) bool { return w.seq > seq })
	if at < 0 {
		at = len(q.waiters)
	}
	q.waiters = slices.Insert(q.waiters, at, waiter)
	q.dispatchLocked()
	position := 0
	if len(waiter.granted) == 0 {
		for _, other := range q.waiters {
			if other.role == role {
				position++
			}
			if other == waiter {
				break
			}
		}
	}
	q.mu.Unlock()
	if position > 0 && queued != nil {
		if err := queued(position); err != nil {
			q.abandon(waiter)
			return "", err
		}
	}
	select {
	case member := <-waiter.granted:
		return member, nil
	case <-ctx.Done():
		q.abandon(waiter)
		return "", ctx.Err()
	}
}

// abandon removes a waiter, returning a place granted concurrently.
func (q *memberQueue) abandon(waiter *memberWaiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiters = slices.DeleteFunc(q.waiters, func(w *memberWaiter) bool { return w == waiter })
	select {
	case member := <-waiter.granted:
		q.releaseLocked(member, waiter.task)
	default:
	}
}

// release frees the task's place on member and serves the next waiters.
func (q *memberQueue) release(member, task string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.releaseLocked(member, task)
}

func (q *memberQueue) releaseLocked(member, task string) {
	held := q.running[member]
	if i := slices.Index(held, task); i >= 0 {
		q.running[member] = slices.Delete(held, i, i+1)
	}
	if len(q.running[member]) == 0 {
		delete(q.running, member)
	}
	q.dispatchLocked()
}

// dispatchLocked grants free places to waiters in Seq order. A waiter gets the
// free candidate with the lowest load, then the first name.
func (q *memberQueue) dispatchLocked() {
	for i := 0; i < len(q.waiters); {
		waiter := q.waiters[i]
		best := ""
		for _, candidate := range waiter.candidates {
			load := len(q.running[candidate.name])
			if load >= max(1, candidate.limit) {
				continue
			}
			if best == "" || load < len(q.running[best]) || (load == len(q.running[best]) && candidate.name < best) {
				best = candidate.name
			}
		}
		if best == "" {
			i++
			continue
		}
		if q.running == nil {
			q.running = make(map[string][]string)
		}
		q.running[best] = append(q.running[best], waiter.task)
		waiter.granted <- best
		q.waiters = slices.Delete(q.waiters, i, i+1)
	}
}

// MemberLoad lists the tasks that hold or wait for a place on one member.
type MemberLoad struct {
	Running []string
	// Queued lists waiting tasks in service order. A task that may run on any
	// member of its role is listed under each member it may run on.
	Queued []string
}

// MemberLoad returns the current load of every member with running or
// waiting tasks, keyed by member name.
func (h *Hub) MemberLoad() map[string]MemberLoad {
	return h.members.snapshot()
}

func (q *memberQueue) snapshot() map[string]MemberLoad {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make(map[string]MemberLoad)
	for member, held := range q.running {
		load := out[member]
		load.Running = slices.Clone(held)
		out[member] = load
	}
	for _, waiter := range q.waiters {
		for _, candidate := range waiter.candidates {
			load := out[candidate.name]
			load.Queued = append(load.Queued, waiter.task)
			out[candidate.name] = load
		}
	}
	return out
}

// memberLease is the member place a task holds for one agent step, kept
// across the step's check and repairs.
type memberLease struct {
	member string
	index  int
}

// keeps reports whether the lease still covers the step at index: the leased
// agent step itself or the check step right after it.
func (l *memberLease) keeps(workflow workflows.Workflow, index int) bool {
	return l.index == index || (l.index == index-1 && workflow.Steps[index].Kind == workflows.StepCheck)
}

// memberRun is the execution state of role steps within one attempt.
type memberRun struct {
	hub      *Hub
	task     tasks.Task
	cfg      workflows.Catalog
	workflow workflows.Workflow
	// assigned maps a workflow step index to the member that last ran it in
	// this task, across attempts.
	assigned map[int]string
	// taken are the paths of the task, which the execution updates.
	taken workflows.Taken
	lease *memberLease
}

func (h *Hub) newMemberRun(ctx context.Context, task tasks.Task, cfg workflows.Catalog, workflow workflows.Workflow, taken workflows.Taken) (*memberRun, error) {
	run := &memberRun{hub: h, task: task, cfg: cfg, workflow: workflow, assigned: make(map[int]string), taken: taken}
	if !slices.ContainsFunc(workflow.Steps, func(step workflows.Step) bool { return step.Role != "" }) {
		return run, nil
	}
	events, err := h.db.Events(ctx, task.ID, tasks.MemberAssigned)
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		var data memberAssignment
		if err := json.Unmarshal(event.Data, &data); err != nil {
			return nil, err
		}
		run.assigned[event.Step] = data.Member
	}
	return run, nil
}

// JSON tags define the member_assigned event data.
type memberAssignment struct {
	Member   string `json:"member"`
	Profile  string `json:"profile"`
	Provider string `json:"provider"`
	WaitedMS int64  `json:"waited_ms"`
	// Skipped lists the eligible members passed over because their provider
	// or model was out of quota.
	Skipped []memberSkip `json:"skipped,omitempty"`
}

// memberSkip names an eligible member left out of an assignment and why: the
// reason of its quota window, provider_limit or retry_window.
type memberSkip struct {
	Member string `json:"member"`
	Reason string `json:"reason"`
}

// settle releases the held place unless it still covers the step at index.
func (r *memberRun) settle(index int) {
	if r.lease != nil && !r.lease.keeps(r.workflow, index) {
		r.release()
	}
}

func (r *memberRun) release() {
	if r.lease != nil {
		r.hub.members.release(r.lease.member, r.task.ID)
		r.lease = nil
	}
}

// hold returns the member that runs the role step at index, waiting for a
// free place when every eligible member is busy.
func (r *memberRun) hold(ctx context.Context, step workflows.Step, index int) (string, error) {
	if r.lease != nil {
		if r.lease.index == index {
			return r.lease.member, nil
		}
		r.release()
	}
	candidates, err := r.candidates(step, index)
	if err != nil {
		return "", err
	}
	candidates, skipped := r.skipExhausted(ctx, candidates)
	started := r.hub.now()
	member, err := r.hub.members.acquire(ctx, r.task.Seq, r.task.ID, step.Role, candidates, func(position int) error {
		return r.hub.recordStepObservation(ctx, r.task, tasks.MemberQueued, index, struct {
			Role     string `json:"role"`
			Position int    `json:"position"`
		}{step.Role, position})
	})
	if err != nil {
		return "", fmt.Errorf("step %s: wait for a %q member: %w", step.ID, step.Role, err)
	}
	r.lease = &memberLease{member: member, index: index}
	r.assigned[index] = member
	profile := r.cfg.Team[member].Profile
	assignment := memberAssignment{Member: member, Profile: profile, Provider: r.cfg.Profiles[profile].Adapter,
		WaitedMS: r.hub.now().Sub(started).Milliseconds(), Skipped: skipped}
	if err := r.hub.recordStepObservation(ctx, r.task, tasks.MemberAssigned, index, assignment); err != nil {
		return "", err
	}
	// Authority may have changed while the task waited.
	if err := r.hub.requireStep(ctx, r.task, r.cfg, step.ID); err != nil {
		return "", err
	}
	return member, nil
}

// skipExhausted drops the candidates whose provider and model have an active
// quota window, and reports them. When every candidate is exhausted it keeps
// them all, so the task waits for the quota as before. Quota knowledge only
// refines the choice: when the store cannot tell, every candidate stays. The
// snapshot is taken before the member queue, so a long wait can leave the
// choice stale; the step then runs, or pauses, on the member it queued for.
func (r *memberRun) skipExhausted(ctx context.Context, candidates []memberCandidate) ([]memberCandidate, []memberSkip) {
	windows, err := r.hub.quotaWindows(ctx, r.hub.now())
	if err != nil {
		return candidates, nil
	}
	var open []memberCandidate
	var skipped []memberSkip
	for _, candidate := range candidates {
		if window := r.exhaustion(windows, candidate.name); !window.end.IsZero() {
			skipped = append(skipped, memberSkip{Member: candidate.name, Reason: window.reason})
			continue
		}
		open = append(open, candidate)
	}
	if len(open) == 0 {
		return candidates, nil
	}
	return open, skipped
}

// exhaustion returns the quota window that stops the member, or the zero
// window when one of its models can still run. When every model is exhausted
// it returns the window that ends first. A profile without a model list
// uses its single model, or the adapter default when that is empty.
func (r *memberRun) exhaustion(windows map[quotaKey]quotaWindow, name string) quotaWindow {
	profile := r.cfg.Profiles[r.cfg.Team[name].Profile]
	models := profile.Models
	if len(models) == 0 {
		models = []string{profile.Model}
	}
	var earliest quotaWindow
	for _, model := range models {
		window := quotaFor(windows, profile.Adapter, model)
		if window.end.IsZero() {
			return quotaWindow{}
		}
		if earliest.end.IsZero() || window.end.Before(earliest.end) {
			earliest = window
		}
	}
	return earliest
}

// candidates lists the members that may run the role step at index: the
// member that ran it before in this task, else every member of the role that
// passes the cross-provider rule.
func (r *memberRun) candidates(step workflows.Step, index int) ([]memberCandidate, error) {
	excluded := ""
	if step.CrossProvider {
		adapter, err := r.editorAdapter(index)
		if err != nil {
			return nil, fmt.Errorf("step %s: %w", step.ID, err)
		}
		excluded = adapter
	}
	eligible := func(name string) (memberCandidate, bool) {
		member, ok := r.cfg.Team[name]
		if !ok || member.Role != step.Role {
			return memberCandidate{}, false
		}
		profile, ok := r.cfg.Profiles[member.Profile]
		if !ok || (excluded != "" && profile.Adapter == excluded) {
			return memberCandidate{}, false
		}
		return memberCandidate{name: name, limit: member.MaxParallel}, true
	}
	if sticky, ok := eligible(r.assigned[index]); ok {
		return []memberCandidate{sticky}, nil
	}
	names := make([]string, 0, len(r.cfg.Team))
	for name := range r.cfg.Team {
		names = append(names, name)
	}
	slices.Sort(names)
	var out []memberCandidate
	for _, name := range names {
		if candidate, ok := eligible(name); ok {
			out = append(out, candidate)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("step %s: no member of role %q is eligible", step.ID, step.Role)
	}
	return out, nil
}

// editorAdapter returns the adapter that ran the nearest earlier agent step
// able to edit, the same step manifest validation checks cross_provider
// against. It returns "" when the paths of the task had no edit step.
func (r *memberRun) editorAdapter(index int) (string, error) {
	for i := index - 1; i >= 0; i-- {
		step := r.workflow.Steps[i]
		if step.Kind != workflows.StepAgent || r.workflow.Route(i, r.taken) != workflows.RouteRuns {
			continue
		}
		if step.Role == "" {
			profile := r.cfg.Profiles[step.Profile]
			if !canEdit(profile.Access) {
				continue
			}
			return profile.Adapter, nil
		}
		editors := false
		for _, member := range r.cfg.Team {
			if member.Role == step.Role && canEdit(r.cfg.Profiles[member.Profile].Access) {
				editors = true
				break
			}
		}
		if !editors {
			continue
		}
		name, ok := r.assigned[i]
		if !ok {
			return "", fmt.Errorf("cross_provider cannot tell which member ran step %s", step.ID)
		}
		return r.cfg.Profiles[r.cfg.Team[name].Profile].Adapter, nil
	}
	if r.workflow.Decides() {
		return "", nil
	}
	return "", errors.New("cross_provider found no earlier edit step")
}

func canEdit(access string) bool {
	return access == workflows.AccessEdit || access == workflows.AccessEditAndRun
}
