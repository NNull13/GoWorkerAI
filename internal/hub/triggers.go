package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	triggerHistory = 20
	// maxTriggerDiagnostic bounds last_error and the reason of trigger events.
	maxTriggerDiagnostic = 300
	// scheduleHorizon is how far ahead a published cron must have a slot.
	scheduleHorizon = 5 * 365 * 24 * time.Hour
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

// Triggers lists active triggers in ID order. It only reads, so it does not
// wait for a poll or publication in progress.
func (h *Hub) Triggers(ctx context.Context) ([]TriggerStatus, error) {
	result := make([]TriggerStatus, 0)
	cat, err := h.activeCatalog(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(cat.Triggers)) {
		trigger := cat.Triggers[id]
		state, err := h.db.TriggerState(ctx, id)
		if errors.Is(err, storage.ErrNotFound) {
			// A publication replaced the catalog after it was read.
			continue
		}
		if err != nil {
			return nil, err
		}
		events, err := h.db.TriggerEvents(ctx, id, triggerHistory)
		if err != nil {
			return nil, err
		}
		status := TriggerStatus{Source: trigger.Source, Project: trigger.Project, Workflow: trigger.Workflow, State: state, Events: events}
		if trigger.Schedule != nil {
			now := h.now()
			status.NextAt = trigger.Schedule.Next(now, now.Add(scheduleHorizon))
		}
		result = append(result, status)
	}
	return result, nil
}

// checkSchedules rejects a cron that has no slot within scheduleHorizon of now.
func checkSchedules(cat workflows.Catalog, now time.Time) error {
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
func (h *Hub) PauseTrigger(ctx context.Context, id string, paused bool) error {
	h.policy.Lock()
	defer h.policy.Unlock()
	return h.db.SetTriggerPaused(ctx, id, paused)
}

// FireTrigger admits a manual source event through the configured workflow.
func (h *Hub) FireTrigger(ctx context.Context, id, requestID string, data json.RawMessage) (tasks.Task, bool, error) {
	h.policy.Lock()
	defer h.policy.Unlock()
	cat, err := h.activeCatalog(ctx)
	if err != nil {
		return tasks.Task{}, false, err
	}
	trigger, ok := cat.Triggers[id]
	if !ok {
		return tasks.Task{}, false, storage.ErrNotFound
	}
	if trigger.Source != triggers.FireSource {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: errors.New("manual firing requires a fire trigger")}
	}
	if len(triggerKey(id, requestID)) > 128 || !triggerRequestID.MatchString(requestID) {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: fmt.Errorf("request_id must use letters, digits, dots, underscores, or hyphens and start with a letter or digit (at most %d bytes)", 122-len(id))}
	}
	state, err := h.db.TriggerState(ctx, id)
	if err != nil {
		return tasks.Task{}, false, err
	}
	if state.Paused {
		return tasks.Task{}, false, storage.ErrTriggerPaused
	}
	// Refused before anything is recorded, so the caller can send it again.
	if h.autonomyPaused(ctx) {
		return tasks.Task{}, false, storage.ErrAutonomyPaused
	}
	item := triggers.Item{Key: requestID}
	if err := h.db.SaveTrigger(ctx, nil, triggerEvent(id, item.Key, tasks.TriggerFired, "")); err != nil {
		return tasks.Task{}, false, err
	}
	item.Fields, err = triggers.FireFields(requestID, data)
	var value tasks.Task
	var duplicate bool
	if err != nil {
		err = &Error{Kind: InputInvalid, Err: err}
	} else {
		value, duplicate, err = h.admitTrigger(ctx, id, trigger, item)
	}
	if _, event := triggerOutcome(id, item.Key, duplicate, err); event.Kind != "" {
		if saveErr := h.db.SaveTrigger(ctx, nil, event); saveErr != nil {
			return tasks.Task{}, false, saveErr
		}
	}
	return value, duplicate, err
}

func triggerKey(id, item string) string { return "trig/" + id + "/" + item }

func (h *Hub) admitTrigger(ctx context.Context, id string, t workflows.Trigger, item triggers.Item) (tasks.Task, bool, error) {
	inputs, err := t.Mapping.Render(item.Fields)
	if err != nil {
		return tasks.Task{}, false, &Error{Kind: InputInvalid, Err: err}
	}
	return h.Submit(ctx, storage.Request{
		Workflow: t.Workflow, Project: t.Project, Inputs: inputs,
		Key: triggerKey(id, item.Key), Source: "trigger/" + id,
		Trigger: &storage.TriggerAdmission{ID: id, Item: item.Key,
			MaxPerHour: t.Limits.MaxPerHour, MaxPerDay: t.Limits.MaxPerDay, MaxOpen: t.Limits.MaxOpen},
	})
}

func triggerEvent(id, item string, kind tasks.EventKind, reason string) storage.TriggerEvent {
	return storage.TriggerEvent{Kind: kind, ID: id, Item: item, Reason: reason}
}

// admission classifies the result of admitting a trigger item.
type admission int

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

// triggerOutcome classifies an admission and returns its audit event, if any.
// Reasons never carry input values: template and validation errors name the
// input and the problem only.
func triggerOutcome(id, item string, duplicate bool, err error) (admission, storage.TriggerEvent) {
	var failure *Error
	var limit *storage.TriggerLimitError
	var refusal *railError
	switch {
	case duplicate, errors.As(err, &failure) && failure.Kind == IdempotencyConflict:
		return admitted, triggerEvent(id, item, tasks.TriggerSkipped, "duplicate")
	case err == nil:
		return admitted, storage.TriggerEvent{}
	case errors.As(err, &limit):
		return deferred, triggerEvent(id, item, tasks.TriggerSkipped, limit.Limit)
	case errors.Is(err, storage.ErrTriggerPaused), errors.Is(err, storage.ErrAutonomyPaused):
		return held, storage.TriggerEvent{}
	case errors.As(err, &refusal):
		event := triggerEvent(id, item, tasks.RailBlockedAdmission, refusal.code)
		event.Detail, event.Facts = refusal.detail, refusal.facts
		return rejected, event
	case errors.As(err, &failure) && failure.Kind == InputInvalid:
		return rejected, triggerEvent(id, item, tasks.TriggerError, triggerDiagnostic("invalid trigger inputs", err))
	default:
		return failed, triggerEvent(id, item, tasks.TriggerError, triggerDiagnostic("trigger admission failed", err))
	}
}

// triggerDiagnostic joins a summary and an error on one line of at most
// maxTriggerDiagnostic bytes.
func triggerDiagnostic(summary string, err error) string {
	text := summary
	if err != nil {
		text += ": " + err.Error()
	}
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	return triggers.Trunc(maxTriggerDiagnostic, text)
}

func (h *Hub) runTriggers(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := h.pollTriggers(ctx); err != nil && ctx.Err() == nil {
			log.Printf("poll triggers: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// pollTriggers handles at most one slot per trigger per pass, allowing every
// schedule to make progress while a catch-up backlog is being replayed.
func (h *Hub) pollTriggers(ctx context.Context) error {
	// Cursors and pending slots stay put, so nothing is lost until resume.
	if h.autonomyPaused(ctx) {
		return nil
	}
	h.policy.Lock()
	defer h.policy.Unlock()
	cat, err := h.activeCatalog(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures []error
	now := h.now().UTC()
	for _, id := range slices.Sorted(maps.Keys(cat.Triggers)) {
		trigger := cat.Triggers[id]
		if trigger.Source == triggers.FireSource {
			continue
		}
		if err := h.pollTrigger(ctx, cat, id, trigger, now); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func (h *Hub) pollTrigger(ctx context.Context, cat workflows.Catalog, id string, t workflows.Trigger, now time.Time) error {
	state, err := h.db.TriggerState(ctx, id)
	if err != nil || state.Paused {
		return err
	}
	if state.LastPolledAt != nil && state.LastPolledAt.After(now.Add(time.Minute)) {
		// The clock was ahead at the last poll and is right again. What it left
		// in the future would keep the trigger quiet until then. A slot that was
		// admitted already is recognized by its key.
		state.NextPollAt = nil
		if minute := now.Truncate(time.Minute).Format(time.RFC3339); t.Schedule != nil && state.Cursor > minute {
			state.Cursor = minute
		}
	}
	if state.NextPollAt != nil && now.Before(*state.NextPollAt) {
		return nil
	}
	state.LastPolledAt = &now
	source := h.triggerSource(cat, t)
	var item triggers.Item
	if state.Pending != "" {
		item, err = source.Resolve(ctx, state.Pending, state.Cursor)
		if err != nil {
			// The cursor stays, so the next poll finds the item again if it is still there.
			event := triggerEvent(id, state.Pending, tasks.TriggerError, triggerDiagnostic("pending slot is unreadable", err))
			state.Pending, state.Deferred, state.NextPollAt = "", "", nil
			state.LastError, state.Failures = event.Reason, 0
			return h.db.SaveTrigger(ctx, &state, event)
		}
	} else {
		result, err := source.Poll(ctx, state.Cursor, now)
		if err != nil {
			return h.failTriggerPoll(ctx, state, now, triggerEvent(id, "", tasks.TriggerError, triggerDiagnostic("source polling failed", err)))
		}
		item = result.Item
		skip := item.Refused
		if skip == "" && item.Key != "" && !t.Conditions.Met(item.Fields) {
			skip = "conditions"
		}
		if skip != "" {
			// Nothing to retry: the next poll goes on from the item.
			state.Cursor, state.LastError, state.Failures = item.Key, "", 0
			return h.db.SaveTrigger(ctx, &state, triggerEvent(id, item.Key, tasks.TriggerSkipped, skip))
		}
		var events []storage.TriggerEvent
		if result.Skipped != "" {
			events = append(events, triggerEvent(id, result.Skipped, tasks.TriggerSkipped, "catch_up: "+t.CatchUp))
		}
		if item.Key == "" {
			minute := now.Truncate(time.Minute)
			if result.Cursor != "" {
				state.Cursor = result.Cursor
			} else if t.Schedule != nil {
				state.Cursor = max(state.Cursor, minute.Format(time.RFC3339))
			}
			state.NextPollAt = new(minute.Add(time.Minute))
			// last_error stays visible until a slot is admitted.
			state.Failures = 0
			return h.db.SaveTrigger(ctx, &state, events...)
		}
		state.Pending = item.Key
		events = append(events, triggerEvent(id, item.Key, tasks.TriggerFired, ""))
		if err := h.db.SaveTrigger(ctx, &state, events...); err != nil {
			return err
		}
	}

	_, duplicate, err := h.admitTrigger(ctx, id, t, item)
	outcome, event := triggerOutcome(id, item.Key, duplicate, err)
	var events []storage.TriggerEvent
	switch outcome {
	case failed:
		return h.failTriggerPoll(ctx, state, now, event)
	case held:
		return h.db.SaveTrigger(ctx, &state)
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
	return h.db.SaveTrigger(ctx, &state, events...)
}

// triggerSource returns what polls t, reading GitHub through the hub's
// configured reader when one is set.
func (h *Hub) triggerSource(cat workflows.Catalog, t workflows.Trigger) triggers.Source {
	if t.Git != nil {
		return t.Git.WithLog(h.commitLog(cat.Projects[t.Project].Root, t.Branch, t.Git.ReadsFiles()))
	}
	if t.Mail != nil {
		return h.mailbox(t.Mail)
	}
	if t.GitHub != nil {
		if h.githubAPI != nil {
			return t.GitHub.WithAPI(h.githubAPI)
		}
		return t.GitHub
	}
	return t.Schedule
}

// commitReader reads the commits that reach a branch.
type commitReader interface {
	NewCommits(ctx context.Context, project, branch, after, until string, files bool) (end string, commits []triggers.Commit, err error)
}

// commitLog reads a branch of the project at root. It leaves out what the hub
// delivered there for a task that a trigger started: otherwise a trigger on the
// branch that receives its own work would start tasks without end.
func (h *Hub) commitLog(root, branch string, files bool) triggers.CommitLog {
	return func(ctx context.Context, after, until string) (string, []triggers.Commit, error) {
		git, ok := h.ws.(commitReader)
		if !ok {
			return "", nil, errors.New("workspace does not support git triggers")
		}
		end, commits, err := git.NewCommits(ctx, root, branch, after, until, files)
		if err != nil || len(commits) == 0 {
			return end, nil, err
		}
		hashes := make([]string, len(commits))
		for i, c := range commits {
			hashes[i] = c.Hash
		}
		own, err := h.db.TriggeredDeliveries(ctx, hashes)
		if err != nil {
			return "", nil, err
		}
		return end, slices.DeleteFunc(commits, func(c triggers.Commit) bool { return slices.Contains(own, c.Hash) }), nil
	}
}

// failTriggerPoll keeps the pending slot and retries after an exponential
// backoff capped at 30 minutes.
func (h *Hub) failTriggerPoll(ctx context.Context, state storage.TriggerState, now time.Time, event storage.TriggerEvent) error {
	state.LastError = event.Reason
	state.Failures++
	delay := min(time.Second<<min(state.Failures-1, 11), 30*time.Minute)
	state.NextPollAt = new(now.Add(delay))
	return h.db.SaveTrigger(ctx, &state, event)
}
