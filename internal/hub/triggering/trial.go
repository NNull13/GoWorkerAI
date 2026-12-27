package triggering

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/approval/risk"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/finished"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/git"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	// UpcomingSlots is how many times of a schedule a trial shows.
	UpcomingSlots = 5
	// trialTimeout is shorter than what a client of the daemon waits.
	trialTimeout = 10 * time.Second
	// trialID names a definition without an ID in the messages of a trial.
	trialID = "new-trigger"

	skipConditions = "conditions"
	skipInputs     = "invalid_inputs"
)

// TriggerTrial is an item that a source has and what the trigger does with it.
type TriggerTrial struct {
	triggers.Item
	// Skip says why it starts no task. It is empty when it starts one.
	Skip string
	// Detail explains an invalid input or a rail.
	Detail string
	// Inputs are what the task gets.
	Inputs json.RawMessage
	// TaskID is the task that the trigger already started with this item.
	TaskID string
}

// TryTrigger shows what a trigger does with the last items of its source, or
// with the next times of its schedule. It starts no task, calls no agent and
// keeps nothing. Without a definition it tries the published trigger with the
// ID. A workflow is the definition of the one that the trigger starts, when it is
// not published as it is there. A password is used once, for a mailbox that has none kept yet.
func (h *Poller) TryTrigger(ctx context.Context, id string, definition, workflow json.RawMessage, password string) ([]TriggerTrial, error) {
	ctx, cancel := context.WithTimeout(ctx, trialTimeout)
	defer cancel()
	cat, id, err := h.trialCatalog(ctx, id, definition, workflow)
	if err != nil {
		return nil, err
	}
	trigger, ok := cat.Triggers[id]
	if !ok {
		return nil, storage.ErrNotFound
	}
	items, err := h.trialItems(ctx, cat, id, trigger, password)
	if err != nil {
		return nil, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	trials := make([]TriggerTrial, len(items))
	for i, item := range items {
		trials[i] = tryItem(cat, trigger, item)
	}
	if live, err := h.Catalogs.ActiveCatalog(ctx); err != nil || live.Triggers[id].SourceKey() != trigger.SourceKey() {
		// The items of another source may have the same keys.
		return trials, err
	}
	for i := range trials {
		task, err := h.startedTask(ctx, id, trials[i].Key)
		if err != nil {
			return nil, err
		}
		trials[i].TaskID = task.ID
	}
	return trials, nil
}

// trialCatalog returns the active configuration with a trigger defined anew,
// checked as a publication checks it.
func (h *Poller) trialCatalog(ctx context.Context, id string, definition, workflow json.RawMessage) (workflows.Catalog, string, error) {
	active, err := h.Store.Active(ctx)
	if err != nil {
		return workflows.Catalog{}, "", err
	}
	if len(definition) == 0 {
		cat, err := h.Catalogs.Catalog(active)
		return cat, id, err
	}
	if id == "" {
		id = trialID
	}
	data, err := manifest.WithTrigger(active.Data, id, definition, workflow)
	if err != nil {
		return workflows.Catalog{}, "", &fault.Error{Kind: fault.ConfigInvalid, Err: err}
	}
	cat, _, err := manifest.ParseSnapshot(data, h.Specs)
	if err == nil {
		err = CheckSchedules(cat, h.Now())
	}
	if err != nil {
		return workflows.Catalog{}, "", &fault.Error{Kind: fault.ConfigInvalid, Err: err}
	}
	return cat, id, nil
}

// recentCommitReader reads the last commits of a branch.
type recentCommitReader interface {
	RecentCommits(ctx context.Context, project, branch string, count int, files bool) ([]git.Commit, error)
}

func (h *Poller) trialItems(ctx context.Context, cat workflows.Catalog, id string, t workflows.Trigger, password string) ([]triggers.Item, error) {
	switch source := h.triggerSource(cat, id, t).(type) {
	case *git.Source:
		branch, ok := h.Workspaces.(recentCommitReader)
		if !ok {
			return nil, errors.New("workspace does not support git triggers")
		}
		commits, err := branch.RecentCommits(ctx, cat.Projects[t.Project].Root, t.Branch, triggers.MaxRecent, source.ReadsFiles())
		if err != nil {
			return nil, err
		}
		return h.markOwnDeliveries(ctx, source.Each(commits), commits)
	case *github.Issues:
		return source.Recent(ctx)
	case *github.Pulls:
		return source.Recent(ctx)
	case *mail.Mailbox:
		if password != "" {
			source = source.WithPassword(password)
		}
		return source.Recent(ctx)
	case *finished.Source:
		return (&finishedLog{h, id, t}).recent(ctx)
	}
	if t.Sample != nil {
		return []triggers.Item{*t.Sample}, nil
	}
	if t.Schedule == nil {
		return nil, errors.New("a trigger that starts by request has nothing to look at")
	}
	return t.Schedule.Upcoming(h.Now(), UpcomingSlots), nil
}

// markOwnDeliveries refuses the commits that commitLog leaves out.
func (h *Poller) markOwnDeliveries(ctx context.Context, items []triggers.Item, commits []git.Commit) ([]triggers.Item, error) {
	own, err := h.ownDeliveries(ctx, commits)
	if err != nil {
		return nil, err
	}
	for i, c := range commits {
		if slices.Contains(own, c.Hash) {
			items[i].Refused = triggers.RefusedOwnDelivery
		}
	}
	return items, nil
}

// tryItem decides as pollTrigger and Submit do, up to the limits: those depend
// on the tasks of that moment.
func tryItem(cat workflows.Catalog, t workflows.Trigger, item triggers.Item) TriggerTrial {
	trial := TriggerTrial{Item: item, Skip: item.Refused}
	if trial.Skip != "" {
		return trial
	}
	if !t.Conditions.Met(item.Fields) {
		trial.Skip = skipConditions
		return trial
	}
	inputs, err := t.Mapping.Render(item.Fields)
	if err == nil {
		inputs, err = cat.Workflows[t.Workflow].ValidateInputs(inputs)
	}
	if err != nil {
		trial.Skip, trial.Detail = skipInputs, triggerDiagnostic(err.Error(), nil)
		return trial
	}
	trial.Inputs = inputs
	if touch, pattern, denied := risk.DeniedTouch(cat, t.Workflow, t.Project, inputs); denied {
		trial.Skip, trial.Detail = intake.ReasonPathsDeny, fmt.Sprintf("declared path %q matches paths.deny %q", touch, pattern)
	}
	return trial
}
