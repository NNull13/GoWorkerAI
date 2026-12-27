package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/control"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/providers"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

// Publish validates and activates an immutable revision after checking authority.
func (h *Hub) Publish(ctx context.Context, data []byte, expect string, confirm bool) (tasks.Revision, error) {
	return h.Apply(ctx, data, expect, confirm, false)
}

// Apply publishes a revision and optionally moves affected tasks with it.
func (h *Hub) Apply(ctx context.Context, data []byte, expect string, confirm, repin bool) (tasks.Revision, error) {
	if expect == "" {
		return tasks.Revision{}, &fault.Error{Kind: fault.ExpectRequired, Err: errors.New("provide the expected active revision or none")}
	}
	next, data, err := h.readConfig(data)
	if err != nil {
		return tasks.Revision{}, err
	}
	// This runs code, so it goes before the lock that others wait for.
	current, err := h.ActiveCatalog(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return tasks.Revision{}, err
	}
	if err := h.VerifyFunctions(ctx, current, next); err != nil {
		return tasks.Revision{}, err
	}
	h.policy.Lock()
	defer h.policy.Unlock()
	var prior workflows.Catalog
	first := false
	active, err := h.db.Active(ctx)
	switch {
	case err == nil:
		if expect == "none" {
			return tasks.Revision{}, &fault.Error{Kind: fault.RevisionConflict, Err: storage.Describe(storage.ErrConflict, "another configuration is published now: look at goworker config show, then apply without --expect to replace it")}
		}
		if active.ID != expect {
			return tasks.Revision{}, &fault.Error{Kind: fault.RevisionConflict, Err: storage.Describe(storage.ErrConflict, "the published configuration is not revision %s: look at goworker config show, then apply without --expect to replace it", expect)}
		}
		prior, err = h.Catalog(active)
		if err != nil {
			return tasks.Revision{}, err
		}
	case errors.Is(err, storage.ErrNotFound):
		if expect != "none" {
			return tasks.Revision{}, &fault.Error{Kind: fault.RevisionConflict, Err: storage.Describe(storage.ErrConflict, "no configuration is published yet, so revision %s does not exist: apply without --expect", expect)}
		}
		first = true
	default:
		return tasks.Revision{}, err
	}
	if !confirm {
		if changed := toConfirm(prior, next, first); len(changed) > 0 {
			stops, err := h.StoppedTasks(ctx, next)
			if err != nil {
				return tasks.Revision{}, err
			}
			message := "authority changed in " + strings.Join(changed, ", ")
			if len(stops) > 0 {
				message += "; tasks " + strings.Join(stops, ", ") + " stop before their changed steps unless moved with --repin or goworker repin TASK"
			}
			return tasks.Revision{}, &fault.Error{Kind: fault.AuthorityConfirmation, Err: fmt.Errorf("%s; review the manifest and apply with --yes", message), Changes: changed, Stops: stops}
		}
	}
	var revision tasks.Revision
	for {
		var moves []storage.Repin
		if repin {
			moves, err = h.planRepins(ctx, next)
			if err != nil {
				return tasks.Revision{}, err
			}
		}
		revision, err = h.PublishCatalog(ctx, expect, data, next, moves...)
		if !errors.Is(err, storage.ErrRepinStale) {
			break
		}
	}
	if errors.Is(err, storage.ErrConflict) {
		return tasks.Revision{}, &fault.Error{Kind: fault.RevisionConflict, Err: err}
	}
	if err == nil {
		h.PruneMailPasswords(next)
		h.KeepFunctions(prior, next)
		h.PruneSecrets(next, h.DraftSecrets()...)
		h.PruneWebhookKeys(next)
		h.notify.Signal()
	}
	return revision, err
}

// readConfig reads a configuration to publish, and returns its canonical bytes too.
func (h *Hub) readConfig(data []byte) (workflows.Catalog, []byte, error) {
	next, data, err := manifest.ParseSnapshot(data, h.specs)
	if err == nil {
		err = triggering.CheckSchedules(next, h.now())
	}
	if err != nil {
		return workflows.Catalog{}, nil, &fault.Error{Kind: fault.ConfigInvalid, Err: err}
	}
	return next, data, nil
}

// toConfirm lists the authority of next that a person has to confirm. The first
// configuration only confirms what starts work by itself.
func toConfirm(prior, next workflows.Catalog, first bool) []string {
	var changed []string
	if first {
		changed = authority.Changes(prior, workflows.Catalog{Triggers: next.Triggers, Webhooks: next.Webhooks})
	} else {
		changed = authority.Changes(prior, next)
	}
	// Rails stay out of workflow authority, so narrowing them never fails
	// admitted tasks; only widenings need confirmation.
	changed = slices.Concat(changed, dispatchIncreases(prior, next), workflows.RailsWidened(prior, next))
	slices.Sort(changed)
	return changed
}

func (h *Hub) planRepins(ctx context.Context, next workflows.Catalog) ([]storage.Repin, error) {
	if err := h.KeepQuotas(ctx); err != nil {
		return nil, err
	}
	var moves []storage.Repin
	var planErr error
	_, err := h.affected(ctx, next, func(task tasks.Task, pinned workflows.Catalog, taken workflows.Taken) {
		if planErr != nil {
			return
		}
		check := task
		if check.Status == tasks.Running {
			check.Step++
		}
		move := storage.Repin{Task: task}
		if why := control.Continues(pinned, next, check, taken); why != nil {
			move.Conflict = why.Error()
		} else if task.CanRepin() && task.Reason != tasks.PauseConfigChanged {
			planErr = h.PlanQuotaMove(ctx, &move, next, taken, func(windows map[providers.QuotaKey]providers.QuotaWindow, index int, member string) error {
				return h.addExhausted(ctx, windows, task, pinned, index, member)
			})
		}
		moves = append(moves, move)
	})
	return moves, errors.Join(err, planErr)
}

// addExhausted closes the choices that a pause found all spent. Stored quota
// windows leave such a pause out, so a restart forgets them.
func (h *Hub) addExhausted(ctx context.Context, windows map[providers.QuotaKey]providers.QuotaWindow, task tasks.Task, pinned workflows.Catalog, index int, member string) error {
	steps := pinned.TaskWorkflow(task.Project, task.Workflow).Steps
	if !task.ResumeAt.After(h.now()) || index >= len(steps) {
		return nil
	}
	events, err := h.db.Events(ctx, task.ID, tasks.EventKind(tasks.Paused))
	if err != nil || len(events) == 0 {
		return err
	}
	var pause struct{ Exhausted []string }
	if err := json.Unmarshal(events[len(events)-1].Data, &pause); err != nil {
		return err
	}
	execution.CloseChoices(windows, pinned, steps[index], member, pause.Exhausted, task.ResumeAt, task.Reason)
	return nil
}

// PublishFunction turns a draft on: it goes into the configuration, for the team
// and the workflows that a person gives it to.
func (h *Hub) PublishFunction(ctx context.Context, name string, confirm bool) (tasks.Revision, error) {
	e, err := h.Function(ctx, name)
	if err != nil {
		return tasks.Revision{}, err
	}
	active, err := h.db.Active(ctx)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return tasks.Revision{}, &fault.Error{Kind: fault.NoActiveConfig, Err: errors.New("set up a team first: a tool is part of its configuration")}
	case err != nil:
		return tasks.Revision{}, err
	case !e.Drafted:
		return active, nil
	case e.Unread:
		return tasks.Revision{}, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("read the code of %s and say so before it is on: it came from a file", name)}
	}
	data, err := manifest.WithTool(active.Data, manifest.CodeTool(name, e.Description, e.Function))
	if err != nil {
		return tasks.Revision{}, err
	}
	revision, err := h.Publish(ctx, data, active.ID, confirm)
	if err != nil {
		return tasks.Revision{}, err
	}
	return revision, h.DiscardFunction(ctx, name)
}

// DiscardFunction deletes the draft of a function, and the keys that nothing else uses.
func (h *Hub) DiscardFunction(ctx context.Context, name string) error {
	if err := h.Toolbox.DiscardFunction(ctx, name); err != nil {
		return err
	}
	cat, err := h.ActiveCatalog(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	h.PruneSecrets(cat, h.DraftSecrets()...)
	return nil
}

// StoppedTasks lists the unfinished tasks that next would hold for a repin:
// those with a step left to run whose authority differs in next. A step that
// waits on a decision may still run.
func (h *Hub) StoppedTasks(ctx context.Context, next workflows.Catalog) ([]string, error) {
	return h.affected(ctx, next, nil)
}

// affected also visits existing configuration holds when planning moves.
func (h *Hub) affected(ctx context.Context, next workflows.Catalog, visit func(tasks.Task, workflows.Catalog, workflows.Taken)) ([]string, error) {
	list, err := h.db.List(ctx)
	if err != nil {
		return nil, err
	}
	var stops []string
	for _, task := range list {
		if task.Status.Terminal() || task.Status == tasks.Cancelling || visit == nil && task.Reason == tasks.PauseConfigChanged {
			continue
		}
		revision, err := h.db.Revision(ctx, task.Revision)
		if err != nil {
			return nil, err
		}
		pinned, err := h.Catalog(revision)
		if err != nil {
			return nil, err
		}
		workflow := pinned.TaskWorkflow(task.Project, task.Workflow)
		taken, err := h.Taken(ctx, task.ID, workflow)
		if err != nil {
			return nil, err
		}
		if task.Reason == tasks.PauseConfigChanged {
			visit(task, pinned, taken)
			continue
		}
		for i := task.Step; i < len(workflow.Steps); i++ {
			step := workflow.Steps[i]
			if _, decided := taken[step.ID]; decided || workflow.Route(i, taken) == workflows.RouteSkips {
				continue
			}
			if !authority.SameStep(pinned, next, task.Project, task.Workflow, step.ID) {
				stops = append(stops, task.ID)
				if visit != nil {
					visit(task, pinned, taken)
				}
				break
			}
		}
	}
	return stops, nil
}

func dispatchIncreases(prior, next workflows.Catalog) []string {
	var changed []string
	if next.MaxSlots > max(1, prior.MaxSlots) {
		changed = append(changed, "dispatch/max_slots")
	}
	for id, project := range next.Projects {
		if project.MaxParallel > max(1, prior.Projects[id].MaxParallel) {
			changed = append(changed, "dispatch/project/"+id)
		}
	}
	slices.Sort(changed)
	return changed
}
