package triggering

import (
	"context"
	"errors"
	"slices"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// chosenKey ends the key of an item that does not meet the conditions. The
// last commit of an arrival can be such an item, and its plain key is the one of
// the whole arrival, which may have another commit that does meet them.
const chosenKey = "/by-hand"

// StartTrigger starts a task of a published trigger because a person asks for
// it: a schedule at this minute, and any other source with one of the items that
// TryTrigger lists. The person chose the item, so its conditions do not count.
// Its pause, limits and rails do, and what the source may not start, such as a
// mail from a sender that nobody verified, stays out.
//
// An item that meets the conditions has the key that the trigger itself gives
// it. So an item starts one task, whoever starts it and however often: then it returns that task and
// true.
func (h *Poller) StartTrigger(ctx context.Context, id, itemKey string) (tasks.Task, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, trialTimeout)
	defer cancel()
	active, err := h.Store.Active(ctx)
	if err != nil {
		return tasks.Task{}, false, err
	}
	cat, err := h.Catalogs.Catalog(active)
	if err != nil {
		return tasks.Task{}, false, err
	}
	trigger, ok := cat.Triggers[id]
	if !ok {
		return tasks.Task{}, false, storage.ErrNotFound
	}
	if itemKey != "" {
		// Known without its source, which may be down or have moved on.
		if task, err := h.startedTask(ctx, id, itemKey); err != nil || task.ID != "" {
			return task, task.ID != "", err
		}
	}
	item, err := h.itemToStart(ctx, cat, id, trigger, itemKey)
	if err != nil {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}

	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	if now, err := h.Store.Active(ctx); err != nil {
		return tasks.Task{}, false, err
	} else if now.ID != active.ID {
		return tasks.Task{}, false, storage.Describe(storage.ErrConflict, "the configuration changed meanwhile: try again")
	}
	// The trigger may have started it while its source was read.
	if task, err := h.startedTask(ctx, id, item.Key); err != nil || task.ID != "" {
		return task, task.ID != "", err
	}
	if !trigger.Conditions.Met(item.Fields) {
		item.Key += chosenKey
	}
	return h.admitAnswered(ctx, id, trigger, item, intake.StartedByHand)
}

// admitAnswered admits an item for someone who waits for the answer.
func (h *Poller) admitAnswered(ctx context.Context, id string, t workflows.Trigger, item triggers.Item, reason string) (tasks.Task, bool, error) {
	task, duplicate, err := h.admitTrigger(ctx, id, t, item, reason)
	// A limit or a pause is only told to who asks: no item is left waiting.
	if outcome, event := triggerOutcome(id, item, duplicate, err); outcome == rejected || outcome == failed {
		if saveErr := h.Store.SaveTrigger(ctx, nil, event); saveErr != nil {
			return tasks.Task{}, false, saveErr
		}
	}
	return task, duplicate, err
}

// itemToStart reads the item from the source of the trigger.
func (h *Poller) itemToStart(ctx context.Context, cat workflows.Catalog, id string, t workflows.Trigger, key string) (triggers.Item, error) {
	switch {
	case t.Source == triggers.FireSource:
		return triggers.Item{}, errors.New("this trigger starts with data: use goworker triggers fire")
	case t.Source == triggers.WebhookSource:
		return triggers.Item{}, errors.New("this trigger starts when another program sends it a request")
	case t.Schedule != nil && key != "":
		return triggers.Item{}, errors.New("a schedule starts at this minute: leave out the item")
	case t.Schedule != nil:
		return t.Schedule.Now(h.Now()), nil
	case key == "":
		return triggers.Item{}, errors.New("choose an item: goworker triggers try lists them")
	}
	items, err := h.trialItems(ctx, cat, id, t, "")
	if err != nil {
		return triggers.Item{}, err
	}
	i := slices.IndexFunc(items, func(item triggers.Item) bool { return item.Key == key })
	if i < 0 {
		return triggers.Item{}, errors.New("the item is not among the last ones of the source: goworker triggers try lists them")
	}
	if items[i].Refused != "" {
		return triggers.Item{}, errors.New("the trigger may not start with this item: " + items[i].Refused)
	}
	return items[i], nil
}

// startedTask returns the task that a trigger started with an item, or none.
func (h *Poller) startedTask(ctx context.Context, id, itemKey string) (tasks.Task, error) {
	for _, key := range []string{itemKey + chosenKey, itemKey} {
		// The inputs of the item may read otherwise now, so a conflict is also it.
		task, err := h.Store.Existing(ctx, triggerKey(id, key), "")
		if err == nil || errors.Is(err, storage.ErrConflict) {
			return task, nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return tasks.Task{}, err
		}
	}
	return tasks.Task{}, nil
}
