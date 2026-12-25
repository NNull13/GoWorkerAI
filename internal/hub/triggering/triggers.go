// Package triggering starts tasks from what happens elsewhere: it polls the sources
// of the triggers and admits their items.
package triggering

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/catalogs"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/fire"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// Poller runs the triggers of the published configuration.
type Poller struct {
	Store      storage.Store
	Workspaces workspaces.Workspace
	Files      statedir.Dir
	Specs      manifest.Adapters
	Now        func() time.Time
	GitHubAPI  github.API  // Reads GitHub for github triggers.
	OpenMail   mail.Opener // Opens the folder of mail triggers.
	Catalogs   *catalogs.Catalogs
	Deliverer  *delivery.Deliverer
	Intake     *intake.Intake
	Switch     *autonomy.Switch
	PolicyLock *sync.Mutex
	polls      triggerPolls
}

const (
	triggerHistory = 20
	// maxTriggerTitle bounds the title of an item in trigger events.
	maxTriggerTitle = 120
	// scheduleHorizon is how far ahead a published cron must have a slot.
	scheduleHorizon = 5 * 365 * 24 * time.Hour
	// FailingAfter is how many failures in a row, about nine minutes of retries,
	// tell a trigger that needs a person from a network that comes back.
	FailingAfter = 10
)

var triggerRequestID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// TriggerStatus describes an active trigger and its recent audit events.
type TriggerStatus struct {
	Source, Project, Workflow string
	State                     storage.TriggerState
	// NextAt is the next time of a schedule, zero for the other sources.
	NextAt time.Time
	Events []tasks.Event
}

// Failing reports whether the trigger has stopped working and needs a person.
func (t TriggerStatus) Failing() bool { return failing(t.State) }

func failing(state storage.TriggerState) bool {
	return !state.Paused && state.Failures >= FailingAfter
}

// Triggers lists active triggers in ID order. It only reads, so it does not
// wait for a poll or publication in progress.
func (h *Poller) Triggers(ctx context.Context) ([]TriggerStatus, error) {
	states, err := h.Store.TriggerStates(ctx)
	if err != nil {
		return nil, err
	}
	result, err := h.describeTriggers(ctx, states)
	if err != nil {
		return nil, err
	}
	for i, status := range result {
		if result[i].Events, err = h.Store.TriggerEvents(ctx, status.State.ID, triggerHistory); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// FailingTriggers lists the active triggers that stopped working, without
// their events.
func (h *Poller) FailingTriggers(ctx context.Context) ([]TriggerStatus, error) {
	states, err := h.Store.TriggerStates(ctx)
	if err != nil {
		return nil, err
	}
	return h.describeTriggers(ctx, slices.DeleteFunc(states, func(state storage.TriggerState) bool { return !failing(state) }))
}

// describeTriggers adds what the configuration says about each trigger.
func (h *Poller) describeTriggers(ctx context.Context, states []storage.TriggerState) ([]TriggerStatus, error) {
	result := make([]TriggerStatus, 0, len(states))
	if len(states) == 0 {
		return result, nil
	}
	cat, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return nil, err
	}
	now := h.Now()
	for _, state := range states {
		trigger, ok := cat.Triggers[state.ID]
		if !ok {
			// A publication removed it after the states were read.
			continue
		}
		status := TriggerStatus{Source: trigger.Source, Project: trigger.Project, Workflow: trigger.Workflow, State: state}
		if trigger.Schedule != nil {
			status.NextAt = trigger.Schedule.Next(now, now.Add(scheduleHorizon))
		}
		result = append(result, status)
	}
	return result, nil
}

// CheckSchedules rejects a cron that has no slot within scheduleHorizon of now.
func CheckSchedules(cat workflows.Catalog, now time.Time) error {
	var errs manifest.Errors
	for _, id := range slices.Sorted(maps.Keys(cat.Triggers)) {
		schedule := cat.Triggers[id].Schedule
		if schedule != nil && schedule.Next(now, now.Add(scheduleHorizon)).IsZero() {
			errs = append(errs, &manifest.Error{Code: manifest.CodeInvalidValue, Path: "triggers." + id + ".cron",
				Message: "cron has no slot in the next 5 years"})
		}
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// PauseTrigger sets the durable runtime pause without changing the manifest.
func (h *Poller) PauseTrigger(ctx context.Context, id string, paused bool) error {
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	return h.Store.SetTriggerPaused(ctx, id, paused)
}

// FireTrigger admits a manual source event through the configured workflow.
func (h *Poller) FireTrigger(ctx context.Context, id, requestID string, data json.RawMessage) (tasks.Task, bool, error) {
	h.PolicyLock.Lock()
	defer h.PolicyLock.Unlock()
	cat, err := h.Catalogs.ActiveCatalog(ctx)
	if err != nil {
		return tasks.Task{}, false, err
	}
	trigger, ok := cat.Triggers[id]
	if !ok {
		return tasks.Task{}, false, storage.ErrNotFound
	}
	if trigger.Source != triggers.FireSource {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: errors.New("manual firing requires a fire trigger")}
	}
	if len(triggerKey(id, requestID)) > 128 || !triggerRequestID.MatchString(requestID) {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: fmt.Errorf("request_id must use letters, digits, dots, underscores, or hyphens and start with a letter or digit (at most %d bytes)", 122-len(id))}
	}
	state, err := h.Store.TriggerState(ctx, id)
	if err != nil {
		return tasks.Task{}, false, err
	}
	if state.Paused {
		return tasks.Task{}, false, storage.ErrTriggerPaused
	}
	// Refused before anything is recorded, so the caller can send it again.
	if h.Switch.AutonomyPaused(ctx) {
		return tasks.Task{}, false, storage.ErrAutonomyPaused
	}
	item := triggers.Item{Key: requestID}
	if err := h.Store.SaveTrigger(ctx, nil, itemEvent(id, item, tasks.TriggerFired, "")); err != nil {
		return tasks.Task{}, false, err
	}
	item.Fields, err = fire.Fields(requestID, data)
	var value tasks.Task
	var duplicate bool
	if err != nil {
		err = &fault.Error{Kind: fault.InputInvalid, Err: err}
	} else {
		value, duplicate, err = h.admitTrigger(ctx, id, trigger, item, "")
	}
	if _, event := triggerOutcome(id, item, duplicate, err); event.Kind != "" {
		if saveErr := h.Store.SaveTrigger(ctx, nil, event); saveErr != nil {
			return tasks.Task{}, false, saveErr
		}
	}
	return value, duplicate, err
}

func triggerKey(id, item string) string { return "trig/" + id + "/" + item }

func (h *Poller) admitTrigger(ctx context.Context, id string, t workflows.Trigger, item triggers.Item, reason string) (tasks.Task, bool, error) {
	inputs, err := t.Mapping.Render(item.Fields)
	if err != nil {
		return tasks.Task{}, false, &fault.Error{Kind: fault.InputInvalid, Err: err}
	}
	return h.Intake.Submit(ctx, storage.Request{
		Workflow: t.Workflow, Project: t.Project, Inputs: inputs,
		Key: triggerKey(id, item.Key), Source: "trigger/" + id,
		Trigger: &storage.TriggerAdmission{ID: id, Item: item.Key, Title: itemTitle(item), Reason: reason,
			MaxPerHour: t.Limits.MaxPerHour, MaxPerDay: t.Limits.MaxPerDay, MaxOpen: t.Limits.MaxOpen},
	})
}

const (
	// admitted covers a new task and a duplicate; the item is done.
	admitted admission = iota
	// deferred keeps the item until a rate limit allows it.
	deferred
	// rejected items can never be admitted, so they are recorded and dropped.
	rejected
	// failed items hit a transient error and are retried with backoff.
	failed
	// held items wait for the trigger or autonomy to be resumed.
	held
)
