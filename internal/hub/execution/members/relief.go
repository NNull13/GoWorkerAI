package members

import (
	"context"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/slots"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Relief lists the members that can take the role step at index over from the
// one that ran it last, and who has no quota. It is empty while that one has
// quota, so the work never moves without a limit. The others need quota, a
// signed-in provider and a free place now. A coordinator is never relieved: what
// it launched is only in its own conversation.
func (r *Run) Relief(ctx context.Context, step workflows.Step, index int) (free []slots.Candidate, skipped []Skip) {
	last, ok := r.Assigned[index]
	if !ok || step.Wake != nil {
		return nil, nil
	}
	pool, excluded, err := r.pool(step, index)
	if err != nil || !slices.ContainsFunc(pool, func(candidate slots.Candidate) bool { return candidate.Name == last }) {
		return nil, nil
	}
	now := r.Assigner.Now()
	windows, err := r.Assigner.Monitor.QuotaWindows(ctx, now)
	if err != nil {
		return nil, nil
	}
	r.Models.MergeQuotas(windows, now)
	load := r.Assigner.load.Load()
	for _, candidate := range pool {
		window := r.exhaustion(windows, candidate.Name, excluded)
		switch {
		case !window.End.IsZero():
			skipped = append(skipped, Skip{Member: candidate.Name, Reason: window.Reason})
		case candidate.Name == last:
			return nil, nil
		case len(load[candidate.Name].Running) < max(1, candidate.Limit) && r.mayTakeOver(candidate.Name, last, step):
			free = append(free, candidate)
		}
	}
	free = slices.DeleteFunc(free, func(candidate slots.Candidate) bool {
		// Someone signed out would turn a wait that ends by itself into one for a person.
		return !slices.ContainsFunc(r.Cfg.Profiles[r.Cfg.Team[candidate.Name].Profile].Choices(), func(choice workflows.Choice) bool {
			return choice.Adapter != excluded && providers.QuotaFor(windows, choice.Adapter, choice.Model).End.IsZero() &&
				!r.Assigner.Monitor.IsSignedOut(ctx, choice.Adapter)
		})
	})
	return free, skipped
}

// CanRun reports whether some member of the role has quota, by the limits that
// the caller read. It is a cheap first look before Relief.
func CanRun(cfg workflows.Catalog, role string, windows map[providers.QuotaKey]providers.QuotaWindow) bool {
	run := Run{Cfg: cfg}
	for name, member := range cfg.Team {
		if member.Role == role && run.exhaustion(windows, name, "").End.IsZero() {
			return true
		}
	}
	return false
}

// mayTakeOver reports whether the member can go on with the step: it is not on
// the other side of a review in this task. Its permissions do not matter, as when
// a step is first given to any member of the role.
func (r *Run) mayTakeOver(name, last string, step workflows.Step) bool {
	reviewing := r.reviews(step, last)
	if r.reviews(step, name) != reviewing {
		return false
	}
	for run := r; run != nil; run = run.Parent {
		for _, turn := range run.turns {
			if turn.member == name && turn.step < len(run.Workflow.Steps) && run.reviews(run.Workflow.Steps[turn.step], name) != reviewing {
				return false
			}
		}
	}
	for _, parallel := range r.Workflow.Steps {
		for _, branch := range parallel.Parallel {
			// This task does not know who ran its branches, so anyone of the role may have.
			if slices.ContainsFunc(branch.Steps, func(other workflows.Step) bool {
				return other.Role == step.Role && r.reviews(other, name) != reviewing
			}) {
				return false
			}
		}
	}
	return true
}

// reviews reports whether the member judges the work of others in the step,
// instead of doing it.
func (r *Run) reviews(step workflows.Step, member string) bool {
	return step.Rework != nil || step.CrossProvider || !workflows.CanEdit(r.Cfg.Profiles[r.Cfg.Team[member].Profile].Access) ||
		slices.ContainsFunc(r.Workflow.Steps, func(gate workflows.Step) bool { return gate.Judge != "" && gate.Judge == step.ID })
}
