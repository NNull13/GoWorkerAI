// Package members gives the role steps of a task to the members of its team.
package members

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/guard"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Assigner knows how busy each member is.
type Assigner struct {
	Store    storage.Store
	Now      func() time.Time
	Guard    *guard.Guard
	Recorder *output.Recorder
	Monitor  *providers.Monitor
	load     slots.Members
}

// MemberLoad returns the current load of every member with running or
// waiting tasks, keyed by member name.
func (h *Assigner) MemberLoad() map[string]slots.Load {
	return h.load.Load()
}

// Run is the execution state of role steps within one attempt.
type Run struct {
	Assigner *Assigner
	task     tasks.Task
	Cfg      workflows.Catalog
	Workflow workflows.Workflow
	// Assigned maps a workflow step index to the member that last ran it in
	// this task, across attempts.
	Assigned map[int]string
	turns    []turn
	// Taken are the paths of the task, which the execution updates.
	Taken workflows.Taken
	// Models knows the adapter that ran each step, which the execution updates.
	Models *models.Run
	lease  *memberLease
	// Parent is the run of the task that opened this branch, which waits at
	// ParentStep. It is nil for a task that is not a branch.
	Parent     *Run
	ParentStep int
}

// turn is a member that a step was given to.
type turn struct {
	step   int
	member string
}

// give notes that the member has the step at index.
func (r *Run) give(index int, member string) {
	r.Assigned[index] = member
	r.turns = append(r.turns, turn{index, member})
}

// NewRun restores which member ran each step of the task.
func (h *Assigner) NewRun(ctx context.Context, task tasks.Task, cfg workflows.Catalog, workflow workflows.Workflow, taken workflows.Taken, chosen *models.Run) (*Run, error) {
	run := &Run{Assigner: h, task: task, Cfg: cfg, Workflow: workflow, Assigned: make(map[int]string), Taken: taken, Models: chosen}
	if !slices.ContainsFunc(workflow.Steps, func(step workflows.Step) bool { return step.Role != "" }) {
		return run, nil
	}
	events, err := h.Store.Events(ctx, task.ID, tasks.MemberAssigned)
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		var data Assignment
		if err := json.Unmarshal(event.Data, &data); err != nil {
			return nil, err
		}
		run.give(event.Step, data.Member)
	}
	return run, nil
}

// JSON tags define the member_assigned event data.
type Assignment struct {
	Member  string `json:"member"`
	Profile string `json:"profile"`
	// Provider is empty when the member can use several: a model_selected or
	// model_fallback event names the one that runs the step.
	Provider string `json:"provider"`
	WaitedMS int64  `json:"waited_ms"`
	// Skipped lists the eligible members passed over because their provider
	// or model was out of quota.
	Skipped []Skip `json:"skipped,omitempty"`
}

// Skip names an eligible member left out of an assignment and why: the
// reason of its quota window, provider_limit or retry_window.
type Skip struct {
	Member string `json:"member"`
	Reason string `json:"reason"`
}

// Settle releases the held place unless it still covers the step at index.
func (r *Run) Settle(index int) {
	if r.lease != nil && !r.lease.keeps(r.Workflow, index) {
		r.Release()
	}
}

// Release frees the place that the task holds.
func (r *Run) Release() {
	if r.lease != nil {
		r.Assigner.load.Release(r.lease.member, r.task.ID)
		r.lease = nil
	}
}

// errNoPlace abandons the wait for a member that would take over.
var errNoPlace = errors.New("no member has a free place")

// Hold returns the member that runs the role step at index, waiting for a
// free place when every eligible member is busy. A member without quota hands
// the step over only to one that is free at once.
func (r *Run) Hold(ctx context.Context, step workflows.Step, index int) (string, error) {
	if r.lease != nil {
		if r.lease.index == index {
			return r.lease.member, nil
		}
		r.Release()
	}
	started := r.Assigner.Now()
	candidates, skipped := r.Relief(ctx, step, index)
	member, err := "", errNoPlace
	if len(candidates) > 0 {
		member, err = r.Assigner.load.Acquire(ctx, r.task.Seq, r.task.ID, step.Role, candidates, func(int) error { return errNoPlace })
	}
	if errors.Is(err, errNoPlace) {
		if candidates, err = r.Candidates(step, index); err != nil {
			return "", err
		}
		candidates, skipped = r.SkipExhausted(ctx, candidates)
		member, err = r.Assigner.load.Acquire(ctx, r.task.Seq, r.task.ID, step.Role, candidates, func(position int) error {
			return r.Assigner.Recorder.RecordStep(ctx, r.task, tasks.MemberQueued, index, struct {
				Role     string `json:"role"`
				Position int    `json:"position"`
			}{step.Role, position})
		})
	}
	if err != nil {
		return "", fmt.Errorf("step %s: wait for a %q member: %w", step.ID, step.Role, err)
	}
	r.lease = &memberLease{member: member, index: index}
	r.give(index, member)
	profile := r.Cfg.Profiles[r.Cfg.Team[member].Profile]
	assignment := Assignment{Member: member, Profile: r.Cfg.Team[member].Profile, WaitedMS: r.Assigner.Now().Sub(started).Milliseconds(), Skipped: skipped}
	if len(profile.Alternates) == 0 {
		assignment.Provider = profile.Adapter
	}
	if err := r.Assigner.Recorder.RecordStep(ctx, r.task, tasks.MemberAssigned, index, assignment); err != nil {
		return "", err
	}
	// Authority may have changed while the task waited.
	if err := r.Assigner.Guard.ContinueStep(ctx, r.task, r.Cfg, step.ID); err != nil {
		return "", err
	}
	return member, nil
}

// SkipExhausted drops the candidates whose provider and model have an active
// quota window, and reports them. When every candidate is exhausted it keeps
// them all, so the task waits for the quota as before. Quota knowledge only
// refines the choice: when the store cannot tell, every candidate stays. The
// snapshot is taken before the member queue, so a long wait can leave the
// choice stale; the step then runs, or pauses, on the member it queued for.
func (r *Run) SkipExhausted(ctx context.Context, candidates []slots.Candidate) ([]slots.Candidate, []Skip) {
	windows, err := r.Assigner.Monitor.QuotaWindows(ctx, r.Assigner.Now())
	if err != nil {
		return candidates, nil
	}
	r.Models.MergeQuotas(windows, r.Assigner.Now())
	var open []slots.Candidate
	var skipped []Skip
	for _, candidate := range candidates {
		if window := r.exhaustion(windows, candidate.Name, ""); !window.End.IsZero() {
			skipped = append(skipped, Skip{Member: candidate.Name, Reason: window.Reason})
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
// it returns the window that ends first. Choices on the excluded adapter do not
// count.
func (r *Run) exhaustion(windows map[providers.QuotaKey]providers.QuotaWindow, name, excluded string) providers.QuotaWindow {
	var earliest providers.QuotaWindow
	for _, choice := range r.Cfg.Profiles[r.Cfg.Team[name].Profile].Choices() {
		if choice.Adapter == excluded {
			continue
		}
		window := providers.QuotaFor(windows, choice.Adapter, choice.Model)
		if window.End.IsZero() {
			return providers.QuotaWindow{}
		}
		if earliest.End.IsZero() || window.End.Before(earliest.End) {
			earliest = window
		}
	}
	return earliest
}

// Candidates lists the members that may run the role step at index: the
// member that ran it before in this task, else every member of the role that
// passes the cross-provider rule.
func (r *Run) Candidates(step workflows.Step, index int) ([]slots.Candidate, error) {
	pool, _, err := r.pool(step, index)
	if err != nil {
		return nil, err
	}
	for _, candidate := range pool {
		if candidate.Name == r.Assigned[index] {
			return []slots.Candidate{candidate}, nil
		}
	}
	if len(pool) == 0 {
		return nil, fmt.Errorf("step %s: no member of role %q is eligible", step.ID, step.Role)
	}
	return pool, nil
}

// pool lists by name the members of the role that pass the cross-provider rule,
// and the adapter that the rule excludes, if any.
func (r *Run) pool(step workflows.Step, index int) (pool []slots.Candidate, excluded string, err error) {
	if step.CrossProvider {
		if excluded, err = r.EditorAdapter(index); err != nil {
			return nil, "", fmt.Errorf("step %s: %w", step.ID, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Cfg.Team)) {
		member := r.Cfg.Team[name]
		profile, ok := r.Cfg.Profiles[member.Profile]
		if ok && member.Role == step.Role && slices.ContainsFunc(profile.Choices(), func(choice workflows.Choice) bool { return choice.Adapter != excluded }) {
			pool = append(pool, slots.Candidate{Name: name, Limit: member.MaxParallel})
		}
	}
	return pool, excluded, nil
}

// EditorAdapter returns the adapter that ran the nearest earlier agent step
// able to edit, the same step manifest validation checks cross_provider
// against. In a branch without one it is that of its parent. It returns "" when the paths of the task had no edit step.
func (r *Run) EditorAdapter(index int) (string, error) {
	for i := index - 1; i >= 0; i-- {
		step := r.Workflow.Steps[i]
		if step.Kind != workflows.StepAgent || r.Workflow.Route(i, r.Taken) != workflows.RouteRuns {
			continue
		}
		if step.Role == "" {
			profile := r.Cfg.Profiles[step.Profile]
			if !workflows.CanEdit(profile.Access) {
				continue
			}
			return r.Models.Adapter(i, profile), nil
		}
		editors := false
		for _, member := range r.Cfg.Team {
			if member.Role == step.Role && workflows.CanEdit(r.Cfg.Profiles[member.Profile].Access) {
				editors = true
				break
			}
		}
		if !editors {
			continue
		}
		name, ok := r.Assigned[i]
		if !ok {
			return "", fmt.Errorf("cross_provider cannot tell which member ran step %s", step.ID)
		}
		return r.Models.Adapter(i, r.Cfg.Profiles[r.Cfg.Team[name].Profile]), nil
	}
	if r.Parent != nil {
		return r.Parent.EditorAdapter(r.ParentStep)
	}
	if r.Workflow.Decides() {
		return "", nil
	}
	return "", errors.New("cross_provider found no earlier edit step")
}
