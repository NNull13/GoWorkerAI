package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// MemberLoad returns the current load of every member with running or
// waiting tasks, keyed by member name.
func (h *Hub) MemberLoad() map[string]slots.Load {
	return h.members.Load()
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
	// models knows the adapter that ran each step, which the execution updates.
	models *modelRun
	lease  *memberLease
}

func (h *Hub) newMemberRun(ctx context.Context, task tasks.Task, cfg workflows.Catalog, workflow workflows.Workflow, taken workflows.Taken, models *modelRun) (*memberRun, error) {
	run := &memberRun{hub: h, task: task, cfg: cfg, workflow: workflow, assigned: make(map[int]string), taken: taken, models: models}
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
	Member  string `json:"member"`
	Profile string `json:"profile"`
	// Provider is empty when the member can use several: a model_selected or
	// model_fallback event names the one that runs the step.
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
		r.hub.members.Release(r.lease.member, r.task.ID)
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
	member, err := r.hub.members.Acquire(ctx, r.task.Seq, r.task.ID, step.Role, candidates, func(position int) error {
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
	profile := r.cfg.Profiles[r.cfg.Team[member].Profile]
	assignment := memberAssignment{Member: member, Profile: r.cfg.Team[member].Profile, WaitedMS: r.hub.now().Sub(started).Milliseconds(), Skipped: skipped}
	if len(profile.Alternates) == 0 {
		assignment.Provider = profile.Adapter
	}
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
func (r *memberRun) skipExhausted(ctx context.Context, candidates []slots.Candidate) ([]slots.Candidate, []memberSkip) {
	windows, err := r.hub.quotaWindows(ctx, r.hub.now())
	if err != nil {
		return candidates, nil
	}
	var open []slots.Candidate
	var skipped []memberSkip
	for _, candidate := range candidates {
		if window := r.exhaustion(windows, candidate.Name); !window.end.IsZero() {
			skipped = append(skipped, memberSkip{Member: candidate.Name, Reason: window.reason})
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
// window when one of its choices can still run. When every one is exhausted
// it returns the window that ends first.
func (r *memberRun) exhaustion(windows map[quotaKey]quotaWindow, name string) quotaWindow {
	var earliest quotaWindow
	for _, choice := range r.cfg.Profiles[r.cfg.Team[name].Profile].Choices() {
		window := quotaFor(windows, choice.Adapter, choice.Model)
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
func (r *memberRun) candidates(step workflows.Step, index int) ([]slots.Candidate, error) {
	excluded := ""
	if step.CrossProvider {
		adapter, err := r.editorAdapter(index)
		if err != nil {
			return nil, fmt.Errorf("step %s: %w", step.ID, err)
		}
		excluded = adapter
	}
	eligible := func(name string) (slots.Candidate, bool) {
		member, ok := r.cfg.Team[name]
		if !ok || member.Role != step.Role {
			return slots.Candidate{}, false
		}
		profile, ok := r.cfg.Profiles[member.Profile]
		if !ok || !slices.ContainsFunc(profile.Choices(), func(choice workflows.Choice) bool { return choice.Adapter != excluded }) {
			return slots.Candidate{}, false
		}
		return slots.Candidate{Name: name, Limit: member.MaxParallel}, true
	}
	if sticky, ok := eligible(r.assigned[index]); ok {
		return []slots.Candidate{sticky}, nil
	}
	names := make([]string, 0, len(r.cfg.Team))
	for name := range r.cfg.Team {
		names = append(names, name)
	}
	slices.Sort(names)
	var out []slots.Candidate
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
			if !workflows.CanEdit(profile.Access) {
				continue
			}
			return r.models.adapter(i, profile), nil
		}
		editors := false
		for _, member := range r.cfg.Team {
			if member.Role == step.Role && workflows.CanEdit(r.cfg.Profiles[member.Profile].Access) {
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
		return r.models.adapter(i, r.cfg.Profiles[r.cfg.Team[name].Profile]), nil
	}
	if r.workflow.Decides() {
		return "", nil
	}
	return "", errors.New("cross_provider found no earlier edit step")
}
