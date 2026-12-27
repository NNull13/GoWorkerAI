package triggering

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// MaxSourceReads bounds the event sources that are read at the same time.
const MaxSourceReads = 8

// triggerPolls knows the triggers whose source is being read.
type triggerPolls struct {
	mu   sync.Mutex
	busy map[string]bool
	// reads holds a value per source that is being read.
	reads chan struct{}
}

func (p *triggerPolls) slots() chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reads == nil {
		p.reads = make(chan struct{}, MaxSourceReads)
	}
	return p.reads
}

// start claims a trigger, unless a pass before is still reading its source.
func (p *triggerPolls) start(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy[id] {
		return false
	}
	if p.busy == nil {
		p.busy = make(map[string]bool)
	}
	p.busy[id] = true
	return true
}

func (p *triggerPolls) end(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.busy, id)
}

// RunTriggers starts a pass each second. A pass that waits for a slow source
// does not keep the next one from serving the other triggers.
func (h *Poller) RunTriggers(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var passes sync.WaitGroup
	defer passes.Wait()
	for ctx.Err() == nil {
		passes.Go(func() {
			if err := h.PollTriggers(ctx); err != nil && ctx.Err() == nil {
				log.Printf("poll triggers: %v", err)
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// PollTriggers handles at most one slot per trigger per pass, allowing every
// schedule to make progress while a catch-up backlog is being replayed. It
// reads the sources at the same time and returns when all of them are done.
func (h *Poller) PollTriggers(ctx context.Context) error {
	// Cursors and pending slots stay put, so nothing is lost until resume.
	if h.Switch.AutonomyPaused(ctx) {
		return nil
	}
	revision, err := h.Store.Active(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	cat, err := h.Catalogs.Catalog(revision)
	if err != nil {
		return err
	}
	now := h.Now().UTC()
	ids := slices.Sorted(maps.Keys(cat.Triggers))
	failures := make([]error, len(ids))
	var polls sync.WaitGroup
	for i, id := range ids {
		if cat.Triggers[id].ByRequest() || !h.polls.start(id) {
			continue
		}
		polls.Go(func() {
			defer h.polls.end(id)
			if err := h.pollTrigger(ctx, revision.ID, cat, id, now); err != nil {
				failures[i] = fmt.Errorf("%s: %w", id, err)
			}
		})
	}
	polls.Wait()
	return errors.Join(failures...)
}

// triggerReading is what reading the source of a trigger gave: the item that
// was pending, or the next one.
type triggerReading struct {
	poll triggers.Poll
	err  error
}

// pollTrigger reads the source of a trigger without the policy lock, because a
// slow server must not hold up the approvals, publications and other triggers.
// It then takes the lock to act on what it read, unless the configuration or
// the state of the trigger changed meanwhile: the next pass reads again.
func (h *Poller) pollTrigger(ctx context.Context, revision string, cat workflows.Catalog, id string, now time.Time) error {
	trigger := cat.Triggers[id]
	stored, err := h.Store.TriggerState(ctx, id)
	if errors.Is(err, storage.ErrNotFound) {
		// A publication removed the trigger after the catalog was read.
		return nil
	}
	if err != nil || stored.Paused {
		return err
	}
	state := stored
	if state.LastPolledAt != nil && state.LastPolledAt.After(now.Add(time.Minute)) {
		// The clock was ahead at the last poll and is right again. What it left
		// in the future would keep the trigger quiet until then. A slot that was
		// admitted already is recognized by its key.
		state.NextPollAt = nil
		if minute := now.Truncate(time.Minute).Format(time.RFC3339); trigger.Schedule != nil && state.Cursor > minute {
			state.Cursor = minute
		}
	}
	early := state.NextPollAt != nil && now.Before(*state.NextPollAt)
	if early && (trigger.Finished == nil || state.Pending != "" || state.Failures > 0) {
		return nil
	}
	state.LastPolledAt = &now
	reading := h.readTrigger(ctx, cat, id, state, now)
	if early && reading.err == nil && reading.poll.Item.Key == "" {
		// The store is at hand, so a task that ends starts the next one at once.
		// The state is still written once a minute.
		return nil
	}

	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	active, err := h.Store.Active(ctx)
	if err != nil {
		return err
	}
	if active.ID != revision {
		return nil
	}
	current, err := h.Store.TriggerState(ctx, id)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, stored) {
		return nil
	}
	return h.handleReading(ctx, id, trigger, state, reading, now)
}

// readTrigger reads the pending item of a trigger, or else its next one.
func (h *Poller) readTrigger(ctx context.Context, cat workflows.Catalog, id string, state storage.TriggerState, now time.Time) (r triggerReading) {
	if t := cat.Triggers[id]; t.Schedule == nil && t.Finished == nil {
		reads := h.polls.slots()
		select {
		case reads <- struct{}{}:
			defer func() { <-reads }()
		case <-ctx.Done():
			return triggerReading{err: ctx.Err()}
		}
	}
	source := h.triggerSource(cat, id, cat.Triggers[id])
	if state.Pending != "" {
		r.poll.Item, r.err = source.Resolve(ctx, state.Pending, state.Cursor)
		return r
	}
	r.poll, r.err = source.Poll(ctx, state.Cursor, now)
	return r
}

// handleReading admits what a trigger read and moves its state on.
func (h *Poller) handleReading(ctx context.Context, id string, t workflows.Trigger, state storage.TriggerState, reading triggerReading, now time.Time) error {
	item, err := reading.poll.Item, reading.err
	recovered := recovery(state)
	if state.Pending != "" {
		if err != nil {
			// The cursor stays, so the next poll finds the item again if it is still there.
			event := triggerEvent(id, state.Pending, tasks.TriggerError, triggerDiagnostic("pending slot is unreadable", err))
			state.Pending, state.Deferred, state.NextPollAt = "", "", nil
			state.LastError, state.Failures = event.Reason, 0
			return h.Store.SaveTrigger(ctx, &state, event)
		}
	} else {
		if err != nil {
			return h.failTriggerPoll(ctx, state, now, triggerEvent(id, "", tasks.TriggerError, triggerDiagnostic("source polling failed", err)))
		}
		skip := item.Refused
		if skip == "" && item.Key != "" && !t.Conditions.Met(item.Fields) {
			skip = skipConditions
		}
		if skip != "" {
			// Nothing to retry: the next poll goes on from the item.
			state.Cursor, state.LastError, state.Failures = item.Key, "", 0
			return h.Store.SaveTrigger(ctx, &state, append(recovered, itemEvent(id, item, tasks.TriggerSkipped, skip))...)
		}
		var events []storage.TriggerEvent
		if reading.poll.Skipped != "" {
			events = append(events, triggerEvent(id, reading.poll.Skipped, tasks.TriggerSkipped, "catch_up: "+t.CatchUp))
		}
		if item.Key == "" {
			minute := now.Truncate(time.Minute)
			if reading.poll.Cursor != "" {
				state.Cursor = reading.poll.Cursor
			} else if t.Schedule != nil {
				state.Cursor = max(state.Cursor, minute.Format(time.RFC3339))
			}
			state.NextPollAt = new(minute.Add(time.Minute))
			// last_error stays visible until a slot is admitted.
			state.Failures = 0
			return h.Store.SaveTrigger(ctx, &state, append(recovered, events...)...)
		}
		state.Pending = item.Key
		events = append(events, itemEvent(id, item, tasks.TriggerFired, ""))
		if err := h.Store.SaveTrigger(ctx, &state, events...); err != nil {
			return err
		}
	}

	_, duplicate, err := h.admitTrigger(ctx, id, t, item, "")
	outcome, event := triggerOutcome(id, item, duplicate, err)
	var events []storage.TriggerEvent
	switch outcome {
	case failed:
		return h.failTriggerPoll(ctx, state, now, event)
	case held:
		return h.Store.SaveTrigger(ctx, &state)
	case deferred:
		// Only the start of a deferral is audited; retries update the state.
		if state.Deferred == "" {
			events = append(events, event)
		}
		state.Deferred = event.Reason
		state.NextPollAt = new(now.Add(time.Minute))
		state.LastError, state.Failures = "", 0
	case rejected:
		events = append(events, event)
		state.Cursor, state.Pending, state.Deferred, state.NextPollAt = item.Key, "", "", nil
		state.LastError, state.Failures = cmp.Or(event.Detail, event.Reason), 0
	default:
		if event.Kind != "" {
			events = append(events, event)
		}
		state.Cursor, state.Pending, state.Deferred, state.NextPollAt = item.Key, "", "", nil
		state.LastError, state.Failures = "", 0
	}
	return h.Store.SaveTrigger(ctx, &state, append(recovered, events...)...)
}

// failTriggerPoll keeps the pending slot and retries after an exponential
// backoff capped at 30 minutes.
func (h *Poller) failTriggerPoll(ctx context.Context, state storage.TriggerState, now time.Time, event storage.TriggerEvent) error {
	state.LastError = event.Reason
	state.Failures++
	delay := min(time.Second<<min(state.Failures-1, 11), 30*time.Minute)
	state.NextPollAt = new(now.Add(delay))
	return h.Store.SaveTrigger(ctx, &state, event)
}
