package hub

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

func triggerConfig(definition string) []byte {
	config := strings.Replace(runConfig, `"steps":[`, `"inputs":{"brief":{"type":"string","required":true,"max_bytes":64}},"steps":[`, 1)
	return []byte(`{"triggers":{"intake":` + definition + `},` + config[1:])
}

const minuteTrigger = `{"source":"schedule","project":"repo","cron":"* * * * *","catch_up":"all",
	"target":{"workflow":"demo","inputs":{"brief":"{{.slot}}"}}}`

const manualTrigger = `{"source":"fire","project":"repo","sample":{"title":"example"},
	"target":{"workflow":"demo","inputs":{"brief":"{{.data.title}}"}}}`

func newTriggerHub(t *testing.T, db *sqlite.Store, now *time.Time, config string) *Hub {
	t.Helper()
	h := New(Deps{Store: db, Specs: testAdapters(), Now: func() time.Time { return *now }})
	if config != "" {
		if _, err := h.Publish(t.Context(), triggerConfig(config), "none", true); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestScheduleSlotSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := newTriggerHub(t, db, &now, minuteTrigger)
	now = now.Add(time.Minute)
	if err := h.pollTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h = newTriggerHub(t, db, &now, "")
	if err := h.pollTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	for range 2 {
		if err := h.pollTriggers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	items, err := db.List(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("tasks = %+v, %v, want two slots", items, err)
	}
	for i, want := range []string{`{"brief":"2026-12-21T12:01:00Z"}`, `{"brief":"2026-12-21T12:02:00Z"}`} {
		if items[i].Source != "trigger/intake" || string(items[i].Inputs) != want {
			t.Errorf("task %d = %+v, want input %s", i, items[i], want)
		}
	}
	events, err := db.EventsAfter(ctx, 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events {
		if event.Kind == tasks.TriggerFired || event.Kind == tasks.TriggerAdmitted {
			count++
			if event.TaskID != nil {
				t.Errorf("trigger event has task ID: %+v", event)
			}
		}
	}
	if count != 4 {
		t.Fatalf("fired/admitted events = %d, want 4", count)
	}
}

func TestTriggersReportTheNextTimeOfASchedule(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 30, 0, time.UTC)
	for _, tt := range []struct {
		name, config string
		want         time.Time
	}{
		{"schedule", strings.Replace(minuteTrigger, "* * * * *", "0 9 * * *", 1), time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)},
		{"by hand", manualTrigger, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newTriggerHub(t, openTestStore(t), &now, tt.config)
			list, err := h.Triggers(t.Context())
			if err != nil || len(list) != 1 || !list[0].NextAt.Equal(tt.want) {
				t.Fatalf("triggers = %+v, %v, want next at %s", list, err, tt.want)
			}
		})
	}
}

func TestTriggerPauseAndCatchUpOnce(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	db := openTestStore(t)
	config := strings.Replace(minuteTrigger, `"all"`, `"once"`, 1)
	h := newTriggerHub(t, db, &now, config)
	if err := h.PauseTrigger(ctx, "intake", true); err != nil {
		t.Fatal(err)
	}
	h = newTriggerHub(t, db, &now, "")
	now = now.Add(4 * time.Minute)
	if err := h.pollTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || !state.Paused || state.Cursor != "2026-12-21T12:00:00Z" {
		t.Fatalf("paused state = %+v, %v", state, err)
	}
	items, err := db.List(ctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("paused tasks = %+v, %v", items, err)
	}
	if err := h.PauseTrigger(ctx, "intake", false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.pollTriggers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	items, err = db.List(ctx)
	if err != nil || len(items) != 1 || string(items[0].Inputs) != `{"brief":"2026-12-21T12:04:00Z"}` {
		t.Fatalf("catch-up tasks = %+v, %v", items, err)
	}
	skips := triggerEvents(t, db, tasks.TriggerSkipped)
	if len(skips) != 1 || skips[0]["item"] != "2026-12-21T12:03:00Z" || skips[0]["reason"] != "catch_up: once" {
		t.Fatalf("older missed slots = %+v, want one skip for the latest passed over", skips)
	}
}

func TestTriggerRateLimitKeepsPendingSlotAndCursor(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	config := strings.Replace(minuteTrigger, `"catch_up":"all"`, `"catch_up":"skip","limits":{"max_open":1}`, 1)
	h := newTriggerHub(t, db, &now, config)
	for range 2 {
		now = now.Add(time.Minute)
		if err := h.pollTriggers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || state.Cursor != "2026-12-21T12:01:00Z" || state.Pending != "2026-12-21T12:02:00Z" {
		t.Fatalf("deferred state = %+v, %v", state, err)
	}
	items, err := db.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("limited tasks = %+v, %v", items, err)
	}
	if err := h.Cancel(ctx, items[0].ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	h = newTriggerHub(t, db, &now, "")
	if err := h.pollTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = db.List(ctx)
	if err != nil || len(items) != 2 || string(items[1].Inputs) != `{"brief":"2026-12-21T12:02:00Z"}` {
		t.Fatalf("retried tasks = %+v, %v", items, err)
	}
	state, err = db.TriggerState(ctx, "intake")
	if err != nil || state.Cursor != "2026-12-21T12:02:00Z" || state.Pending != "" {
		t.Fatalf("acknowledged state = %+v, %v", state, err)
	}
}

func TestFireTriggerDeduplicationAndRollingLimits(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	config := strings.Replace(manualTrigger, `"source":"fire"`, `"source":"fire","limits":{"max_per_hour":1,"max_per_day":2}`, 1)
	h := newTriggerHub(t, db, &now, config)
	const payload = `{"title":"hello"}`
	fire := func(id, data string) (tasks.Task, bool, error) {
		return h.FireTrigger(ctx, "intake", id, []byte(data))
	}

	var callers sync.WaitGroup
	for range 8 {
		callers.Go(func() {
			task, _, err := fire("first", payload)
			if err != nil || task.Seq != 1 || task.Source != "trigger/intake" {
				t.Errorf("fire = %+v, %v", task, err)
			}
		})
	}
	callers.Wait()
	if task, duplicate, err := fire("first", payload); err != nil || !duplicate || task.Seq != 1 {
		t.Fatalf("repeat = %+v, %t, %v", task, duplicate, err)
	}
	if _, _, err := fire("first", `{"title":"different"}`); err == nil {
		t.Fatal("accepted different inputs for the same request ID")
	}
	if _, _, err := fire("second", payload); !errors.Is(err, storage.ErrTriggerLimit) || !strings.Contains(err.Error(), "max_per_hour") {
		t.Fatalf("hourly limit = %v", err)
	}
	now = now.Add(time.Hour)
	if task, duplicate, err := fire("second", payload); err != nil || duplicate || task.Seq != 2 {
		t.Fatalf("retry = %+v, %t, %v", task, duplicate, err)
	}
	now = now.Add(time.Hour)
	if _, _, err := fire("third", payload); !errors.Is(err, storage.ErrTriggerLimit) || !strings.Contains(err.Error(), "max_per_day") {
		t.Fatalf("daily limit = %v", err)
	}
	now = now.Add(22 * time.Hour)
	if task, duplicate, err := fire("third", payload); err != nil || duplicate || task.Seq != 3 {
		t.Fatalf("daily retry = %+v, %t, %v", task, duplicate, err)
	}
}

func TestTriggerPublishValidatesMapping(t *testing.T) {
	h := New(Deps{Store: openTestStore(t), Specs: testAdapters()})
	for _, tt := range []struct {
		name, config, want string
	}{
		{"syntax", strings.Replace(minuteTrigger, "{{.slot}}", "{{", 1), "unclosed action"},
		{"field", strings.Replace(minuteTrigger, "{{.slot}}", "{{.unknown}}", 1), "map has no entry"},
		{"unknown input", strings.Replace(minuteTrigger, `"brief"`, `"extra"`, 1), "not declared"},
		{"required input", strings.Replace(minuteTrigger, `"brief":"{{.slot}}"`, "", 1), "required input is missing"},
		{"project", strings.Replace(minuteTrigger, `"repo"`, `"other"`, 1), "must be allowed"},
		{"sample", strings.Replace(manualTrigger, `"title":"example"`, `"other":"example"`, 1), "map has no entry"},
		{"no slot", strings.Replace(minuteTrigger, `"* * * * *"`, `"0 0 31 2 *"`, 1), "no slot in the next 5 years"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.Publish(t.Context(), triggerConfig(tt.config), "none", true)
			var failure *Error
			if !errors.As(err, &failure) || failure.Kind != ConfigInvalid || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Publish = %v, want CONFIG_INVALID containing %q", err, tt.want)
			}
		})
	}
	if _, err := h.Publish(t.Context(), triggerConfig(manualTrigger), "none", false); err == nil {
		t.Fatal("accepted a new trigger without confirmation")
	} else {
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != AuthorityConfirmation ||
			len(failure.Changes) != 1 || failure.Changes[0] != "trigger/intake" {
			t.Fatalf("Publish = %v, want confirmation for trigger/intake", err)
		}
	}
}

func TestFireTriggerRecordsFixedReasonForBadData(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{"duplicate field", `{"secret-key":1,"secret-key":2}`, "invalid trigger inputs: data has a duplicate field"},
		{"invalid JSON", `{"secret-key":tru}`, "invalid trigger inputs: data is not valid JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openTestStore(t)
			now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
			h := newTriggerHub(t, db, &now, manualTrigger)
			if _, _, err := h.FireTrigger(t.Context(), "intake", "bad", []byte(tt.data)); err == nil {
				t.Fatal("accepted bad data")
			}
			got := triggerEvents(t, db, tasks.TriggerError)
			if len(got) != 1 || got[0]["reason"] != tt.want {
				t.Fatalf("trigger_error events = %+v, want reason %q", got, tt.want)
			}
		})
	}
}

func TestTriggerUnreadablePendingSlotIsRecordedAndDropped(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, minuteTrigger)
	now = now.Add(time.Minute)
	pollTimes(t, h, 1)
	state, err := db.TriggerState(ctx, "intake")
	if err != nil {
		t.Fatal(err)
	}
	state.Pending, state.Failures = "not-a-slot", 3
	if err := db.SaveTrigger(ctx, &state); err != nil {
		t.Fatal(err)
	}
	pollTimes(t, h, 1)
	state, err = db.TriggerState(ctx, "intake")
	if err != nil || state.Pending != "" || state.Deferred != "" || state.NextPollAt != nil || state.Failures != 0 ||
		!strings.HasPrefix(state.LastError, "pending slot is unreadable: ") {
		t.Fatalf("state = %+v, %v", state, err)
	}
	got := triggerEvents(t, db, tasks.TriggerError)
	if len(got) != 1 || got[0]["item"] != "not-a-slot" || got[0]["reason"] != state.LastError {
		t.Fatalf("trigger_error events = %+v", got)
	}
}

func TestTriggerCronSpacingKeepsState(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, minuteTrigger)
	now = now.Add(time.Minute)
	pollTimes(t, h, 2)
	before, err := db.TriggerState(ctx, "intake")
	if err != nil || before.Cursor == "" {
		t.Fatalf("state = %+v, %v", before, err)
	}
	active, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	spaced := strings.Replace(minuteTrigger, `"* * * * *"`, `" *  * * *   * "`, 1)
	if _, err := h.Publish(ctx, triggerConfig(spaced), active.ID, true); err != nil {
		t.Fatal(err)
	}
	after, err := db.TriggerState(ctx, "intake")
	if err != nil || after.Cursor != before.Cursor {
		t.Fatalf("cursor after respacing = %+v, %v, want %q", after, err, before.Cursor)
	}
}

// triggerEvents returns the data of hub trigger events of kind in order.
func triggerEvents(t *testing.T, db *sqlite.Store, kind tasks.EventKind) []map[string]string {
	t.Helper()
	events, err := db.EventsAfter(t.Context(), 0, 1000, "")
	if err != nil {
		t.Fatal(err)
	}
	var result []map[string]string
	for _, event := range events {
		if event.Kind != kind {
			continue
		}
		var data map[string]string
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		result = append(result, data)
	}
	return result
}

func pollTimes(t *testing.T, h *Hub, n int) {
	t.Helper()
	for range n {
		if err := h.pollTriggers(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func taskInputs(t *testing.T, db *sqlite.Store) []string {
	t.Helper()
	items, err := db.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	inputs := make([]string, len(items))
	for i, item := range items {
		inputs[i] = string(item.Inputs)
	}
	return inputs
}

func TestTriggerInvalidInputsAreRecordedAndSkipped(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, "")
	// The sample passes the enum check, while every live slot is rejected.
	config := strings.Replace(string(triggerConfig(minuteTrigger)), `"max_bytes":64`,
		`"max_bytes":64,"enum":["2026-01-01T00:00:00Z"]`, 1)
	if _, err := h.Publish(ctx, []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	pollTimes(t, h, 2)
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || state.Cursor != "2026-12-21T12:01:00Z" || state.Pending != "" || state.Failures != 0 ||
		!strings.HasPrefix(state.LastError, "invalid trigger inputs: ") {
		t.Fatalf("rejected slot state = %+v, %v", state, err)
	}
	errorsSeen := triggerEvents(t, db, tasks.TriggerError)
	if len(errorsSeen) != 1 || errorsSeen[0]["item"] != "2026-12-21T12:01:00Z" || errorsSeen[0]["reason"] != state.LastError {
		t.Fatalf("trigger_error events = %+v", errorsSeen)
	}
	if reason := errorsSeen[0]["reason"]; len(reason) > maxTriggerDiagnostic || strings.Contains(reason, "12:01") ||
		!strings.Contains(reason, "inputs.brief") {
		t.Fatalf("reason %q must name the input without its value", reason)
	}
	if inputs := taskInputs(t, db); len(inputs) != 0 {
		t.Fatalf("tasks = %v", inputs)
	}
	now = now.Add(time.Minute)
	pollTimes(t, h, 1)
	if state, err := db.TriggerState(ctx, "intake"); err != nil || state.Cursor != "2026-12-21T12:02:00Z" {
		t.Fatalf("next slot state = %+v, %v", state, err)
	}
}

type submitFailure struct {
	storage.Store
	err error
}

func (s submitFailure) Submit(context.Context, string, storage.Request) (tasks.Task, error) {
	return tasks.Task{}, s.err
}

func TestTriggerErrorBackoffRetainsScheduleSlot(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, minuteTrigger)
	h.db = submitFailure{db, errors.New("database is locked\n" + strings.Repeat("x", 400))}
	now = now.Add(time.Minute)
	for _, attempt := range []struct {
		advance, delay time.Duration
		failures       int
	}{
		{0, time.Second, 1},
		{0, time.Second, 1},
		{time.Second, 2 * time.Second, 2},
	} {
		now = now.Add(attempt.advance)
		if err := h.pollTriggers(ctx); err != nil {
			t.Fatal(err)
		}
		state, err := db.TriggerState(ctx, "intake")
		if err != nil || state.Pending != "2026-12-21T12:01:00Z" || state.Cursor != "2026-12-21T12:00:00Z" ||
			state.Failures != attempt.failures || state.NextPollAt == nil || !state.NextPollAt.Equal(now.Add(attempt.delay)) {
			t.Fatalf("error backoff state = %+v, %v, want %d failures and %v delay", state, err, attempt.failures, attempt.delay)
		}
		if !strings.HasPrefix(state.LastError, "trigger admission failed: database is locked x") ||
			len(state.LastError) > maxTriggerDiagnostic || strings.ContainsAny(state.LastError, "\n") {
			t.Fatalf("last_error = %q, want one bounded line", state.LastError)
		}
	}
	h.db = db
	now = now.Add(2 * time.Second)
	pollTimes(t, h, 1)
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || state.Cursor != "2026-12-21T12:01:00Z" || state.Pending != "" || state.Failures != 0 || state.LastError != "" {
		t.Fatalf("recovered state = %+v, %v", state, err)
	}
	if inputs := taskInputs(t, db); len(inputs) != 1 || inputs[0] != `{"brief":"2026-12-21T12:01:00Z"}` {
		t.Fatalf("tasks = %v", inputs)
	}
}

func TestScheduleRateLimitsDeferOnceAndRecover(t *testing.T) {
	for _, tt := range []struct {
		limit         string
		stillDeferred time.Duration
		recovered     time.Duration
	}{
		{"max_per_hour", 30 * time.Minute, time.Hour},
		{"max_per_day", 2 * time.Hour, 24 * time.Hour},
	} {
		t.Run(tt.limit, func(t *testing.T) {
			ctx := t.Context()
			db := openTestStore(t)
			start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
			now := start
			config := strings.Replace(minuteTrigger, `"catch_up":"all"`, `"catch_up":"all","limits":{"`+tt.limit+`":1}`, 1)
			h := newTriggerHub(t, db, &now, config)
			for range 4 {
				now = now.Add(time.Minute)
				pollTimes(t, h, 1)
			}
			now = start.Add(time.Minute + tt.stillDeferred)
			pollTimes(t, h, 1)
			state, err := db.TriggerState(ctx, "intake")
			if err != nil || state.Cursor != "2026-12-21T12:01:00Z" || state.Pending != "2026-12-21T12:02:00Z" || state.Deferred != tt.limit {
				t.Fatalf("deferred state = %+v, %v", state, err)
			}
			skips := triggerEvents(t, db, tasks.TriggerSkipped)
			if len(skips) != 1 || skips[0]["reason"] != tt.limit || skips[0]["item"] != "2026-12-21T12:02:00Z" {
				t.Fatalf("deferral must be audited once, got %+v", skips)
			}
			now = start.Add(time.Minute + tt.recovered)
			pollTimes(t, h, 1)
			state, err = db.TriggerState(ctx, "intake")
			if err != nil || state.Cursor != "2026-12-21T12:02:00Z" || state.Pending != "" || state.Deferred != "" {
				t.Fatalf("recovered state = %+v, %v", state, err)
			}
			if inputs := taskInputs(t, db); len(inputs) != 2 || inputs[1] != `{"brief":"2026-12-21T12:02:00Z"}` {
				t.Fatalf("tasks = %v", inputs)
			}
		})
	}
}

func TestScheduleCatchUpSkipAndAll(t *testing.T) {
	for _, tt := range []struct {
		mode    string
		want    []string
		skipped string
	}{
		{"skip", []string{"12:05"}, "2026-12-21T12:04:00Z"},
		{"all", []string{"12:01", "12:02", "12:03", "12:04", "12:05"}, ""},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			ctx := t.Context()
			db := openTestStore(t)
			now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
			h := newTriggerHub(t, db, &now, strings.Replace(minuteTrigger, `"all"`, `"`+tt.mode+`"`, 1))
			if err := h.PauseTrigger(ctx, "intake", true); err != nil {
				t.Fatal(err)
			}
			now = now.Add(5 * time.Minute)
			if err := h.PauseTrigger(ctx, "intake", false); err != nil {
				t.Fatal(err)
			}
			pollTimes(t, h, 7)
			var want []string
			for _, slot := range tt.want {
				want = append(want, `{"brief":"2026-12-21T`+slot+`:00Z"}`)
			}
			if got := taskInputs(t, db); !slices.Equal(got, want) {
				t.Fatalf("tasks = %v, want %v", got, want)
			}
			skips := triggerEvents(t, db, tasks.TriggerSkipped)
			if tt.skipped == "" && len(skips) != 0 ||
				tt.skipped != "" && (len(skips) != 1 || skips[0]["item"] != tt.skipped || skips[0]["reason"] != "catch_up: "+tt.mode) {
				t.Fatalf("skipped events = %+v", skips)
			}
		})
	}
}

// A clock that was ahead for a while must not silence a schedule until that
// time comes, nor run a slot twice when it does.
func TestScheduleGoesOnAfterTheClockWasAhead(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := newTriggerHub(t, db, &now, strings.Replace(minuteTrigger, `"all"`, `"skip"`, 1))
	for _, at := range []string{"12:01", "12:30", "12:31", "12:02", "12:03", "12:04", "12:30", "12:32"} {
		clock, err := time.Parse(time.RFC3339, "2026-12-21T"+at+":10Z")
		if err != nil {
			t.Fatal(err)
		}
		now = clock
		pollTimes(t, h, 2)
	}
	var want []string
	for _, slot := range []string{"12:01", "12:30", "12:31", "12:03", "12:04", "12:32"} {
		want = append(want, `{"brief":"2026-12-21T`+slot+`:00Z"}`)
	}
	if got := taskInputs(t, db); !slices.Equal(got, want) {
		t.Fatalf("tasks = %v, want %v", got, want)
	}
}

func TestTriggerPauseKeepsPendingSlot(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	config := strings.Replace(minuteTrigger, `"catch_up":"all"`, `"catch_up":"skip","limits":{"max_open":1}`, 1)
	h := newTriggerHub(t, db, &now, config)
	for range 2 {
		now = now.Add(time.Minute)
		pollTimes(t, h, 1)
	}
	items, err := db.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("tasks = %+v, %v", items, err)
	}
	if err := h.PauseTrigger(ctx, "intake", true); err != nil {
		t.Fatal(err)
	}
	if err := h.Cancel(ctx, items[0].ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Minute)
	pollTimes(t, h, 2)
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || !state.Paused || state.Pending != "2026-12-21T12:02:00Z" || state.Cursor != "2026-12-21T12:01:00Z" {
		t.Fatalf("paused state = %+v, %v", state, err)
	}
	if inputs := taskInputs(t, db); len(inputs) != 1 {
		t.Fatalf("paused trigger admitted tasks: %v", inputs)
	}
	if err := h.PauseTrigger(ctx, "intake", false); err != nil {
		t.Fatal(err)
	}
	pollTimes(t, h, 1)
	if inputs := taskInputs(t, db); len(inputs) != 2 || inputs[1] != `{"brief":"2026-12-21T12:02:00Z"}` {
		t.Fatalf("resumed tasks = %v, want the pending slot", inputs)
	}
	if paused, resumed := triggerEvents(t, db, tasks.TriggerPaused), triggerEvents(t, db, tasks.TriggerResumed); len(paused) != 1 || len(resumed) != 1 {
		t.Fatalf("pause audit = %+v, %+v", paused, resumed)
	}
}

func TestTriggerStateResetsOnCronChangeAndIsDeletedOnRemoval(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	config := strings.Replace(minuteTrigger, `"catch_up":"all"`, `"catch_up":"skip","limits":{"max_open":1}`, 1)
	h := newTriggerHub(t, db, &now, config)
	for range 2 {
		now = now.Add(time.Minute)
		pollTimes(t, h, 1)
	}
	if err := h.PauseTrigger(ctx, "intake", true); err != nil {
		t.Fatal(err)
	}
	publish := func(data []byte) {
		t.Helper()
		active, err := db.Active(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Publish(ctx, data, active.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(30 * time.Second)
	publish(triggerConfig(strings.Replace(config, `"* * * * *"`, `"*/5 * * * *"`, 1)))
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || !state.Paused || state.Pending != "" || state.Deferred != "" || state.Cursor != "2026-12-21T12:02:00Z" {
		t.Fatalf("state after cron change = %+v, %v", state, err)
	}
	skips := triggerEvents(t, db, tasks.TriggerSkipped)
	if last := skips[len(skips)-1]; last["item"] != "2026-12-21T12:02:00Z" || last["reason"] != "schedule changed" {
		t.Fatalf("dropped pending slot = %+v", skips)
	}
	withoutTriggers := strings.Replace(string(triggerConfig(config)), `"triggers":{"intake":`+config+`},`, "", 1)
	publish([]byte(withoutTriggers))
	if _, err := db.TriggerState(ctx, "intake"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("removed trigger state = %v, want not found", err)
	}
}

const githubTrigger = `{"source":"github","project":"repo","repository":"owner/repo","label":"goworker",
	"target":{"workflow":"demo","inputs":{"brief":"#{{.number}} {{.title}} ({{.actor}})"}}}`

func TestGitHubTriggerAdmitsLabeledIssueOnce(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var events string
	api := func(_ context.Context, path string) ([]byte, error) {
		switch {
		case strings.Contains(path, "/permission"):
			return []byte(`{"permission":"write"}`), nil
		case strings.Contains(path, "/issues/events?"):
			return []byte(events), nil
		}
		return nil, errors.New("unexpected " + path)
	}
	h := New(Deps{Store: db, Specs: testAdapters(), Now: func() time.Time { return now }, GitHubAPI: api})
	if _, err := h.Publish(ctx, triggerConfig(githubTrigger), "none", true); err != nil {
		t.Fatal(err)
	}
	labeled := func(id int, label, created string) string {
		return `{"id":` + strconv.Itoa(id) + `,"event":"labeled","created_at":"` + created + `","actor":{"login":"dev"},"label":{"name":"` + label + `"},` +
			`"issue":{"number":8,"state":"open","title":"Fix it","body":"b","html_url":"u","user":{"login":"r"}}}`
	}
	events = "[" + labeled(40, "goworker", "2026-12-21T11:59:00Z") + "]"
	now = now.Add(time.Minute)
	pollTimes(t, h, 1)
	if inputs := taskInputs(t, db); len(inputs) != 0 {
		t.Fatalf("an event before publication started %v", inputs)
	}
	events = "[" + labeled(42, "goworker", "2026-12-21T12:01:10Z") + "," + labeled(41, "bug", "2026-12-21T12:01:05Z") + "]"
	now = now.Add(time.Minute)
	pollTimes(t, h, 1)
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || state.Cursor != "42" || state.Pending != "" {
		t.Fatalf("state = %+v, %v, want cursor at the admitted event", state, err)
	}
	now = now.Add(time.Minute)
	pollTimes(t, h, 2)
	if inputs := taskInputs(t, db); len(inputs) != 1 || inputs[0] != `{"brief":"#8 Fix it (dev)"}` {
		t.Fatalf("tasks = %v, want one task for the labeled issue", inputs)
	}
}

func TestGitHubTriggerConfigurationErrors(t *testing.T) {
	for name, definition := range map[string]string{
		"bad repository": strings.Replace(githubTrigger, "owner/repo", "owner", 1),
		"missing label":  strings.Replace(githubTrigger, `"label":"goworker",`, "", 1),
		"cron":           strings.Replace(githubTrigger, `"label"`, `"cron":"* * * * *","label"`, 1),
		"sample":         strings.Replace(githubTrigger, `"label"`, `"sample":{},"label"`, 1),
		"unknown field":  strings.Replace(githubTrigger, "{{.number}}", "{{.nope}}", 1),
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
			h := New(Deps{Store: openTestStore(t), Specs: testAdapters(), Now: func() time.Time { return now }})
			if _, err := h.Publish(t.Context(), triggerConfig(definition), "none", true); err == nil {
				t.Fatal("want a publication error")
			}
		})
	}
}

const pullRequestTrigger = `{"source":"pull_request","project":"repo","repository":"owner/repo","branch":"develop",
	"target":{"workflow":"demo","inputs":{"brief":"#{{.number}} {{.branch}} into {{.base}}"}}}`

func TestPullRequestTriggerStartsOneTask(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	api := func(_ context.Context, path string) ([]byte, error) {
		switch {
		case strings.Contains(path, "/permission"):
			return []byte(`{"permission":"write"}`), nil
		case strings.Contains(path, "/pulls?"):
			return []byte(`[{"number":8,"state":"open","created_at":"2026-12-21T12:01:10Z","updated_at":"2026-12-21T12:01:10Z",
				"user":{"login":"dev"},"head":{"ref":"feature"},"base":{"ref":"develop"}}]`), nil
		}
		return []byte("[]"), nil
	}
	h := New(Deps{Store: db, Specs: testAdapters(), Now: func() time.Time { return now }, GitHubAPI: api})
	if _, err := h.Publish(t.Context(), triggerConfig(pullRequestTrigger), "none", true); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	pollTimes(t, h, 2)
	now = now.Add(time.Minute)
	pollTimes(t, h, 2)
	if inputs := taskInputs(t, db); len(inputs) != 1 || inputs[0] != `{"brief":"#8 feature into develop"}` {
		t.Fatalf("tasks = %v, want one for the pull request", inputs)
	}
}

func TestPullRequestTriggerConfigurationErrors(t *testing.T) {
	for name, definition := range map[string]string{
		"bad repository": strings.Replace(pullRequestTrigger, "owner/repo", "owner", 1),
		"no branch":      strings.Replace(pullRequestTrigger, `"branch":"develop",`, "", 1),
		"label":          strings.Replace(pullRequestTrigger, `"branch"`, `"label":"x","branch"`, 1),
		"drafts of git":  strings.Replace(strings.Replace(pullRequestTrigger, `"repository":"owner/repo"`, `"drafts":true`, 1), "pull_request", "git", 1),
	} {
		t.Run(name, func(t *testing.T) {
			h := New(Deps{Store: openTestStore(t), Specs: testAdapters(), Now: time.Now})
			if _, err := h.Publish(t.Context(), triggerConfig(definition), "none", true); err == nil {
				t.Fatal("want a publication error")
			}
		})
	}
}

func TestTriggerThatKeepsFailingNeedsAPerson(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	down := true
	api := func(context.Context, string) ([]byte, error) {
		if down {
			return nil, errors.New("gh api failed")
		}
		return []byte("[]"), nil
	}
	h := New(Deps{Store: db, Specs: testAdapters(), Now: func() time.Time { return now }, GitHubAPI: api})
	if _, err := h.Publish(t.Context(), triggerConfig(githubTrigger), "none", true); err != nil {
		t.Fatal(err)
	}
	poll := func() {
		now = now.Add(time.Hour)
		// A failed poll returns no error: it is recorded and tried again.
		pollTimes(t, h, 1)
	}
	failing := func() int {
		t.Helper()
		list, err := h.FailingTriggers(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	for range failingAfter - 1 {
		poll()
	}
	if got := failing(); got != 0 {
		t.Fatalf("failing after %d failures = %d, want none yet", failingAfter-1, got)
	}
	poll()
	if got := failing(); got != 1 {
		t.Fatalf("failing after %d failures = %d, want 1", failingAfter, got)
	}
	if err := h.PauseTrigger(t.Context(), "intake", true); err != nil {
		t.Fatal(err)
	}
	if got := failing(); got != 0 {
		t.Fatalf("a paused trigger is failing")
	}
	if err := h.PauseTrigger(t.Context(), "intake", false); err != nil {
		t.Fatal(err)
	}

	down = false
	poll()
	poll()
	if got := failing(); got != 0 {
		t.Fatalf("a trigger that works again is failing")
	}
	var reasons []string
	for _, event := range triggerEvents(t, db, tasks.TriggerResumed) {
		reasons = append(reasons, event["reason"])
	}
	if want := []string{"", "recovered"}; !slices.Equal(reasons, want) {
		t.Fatalf("reasons of trigger_resumed = %q, want %q", reasons, want)
	}
}

// The title of an item comes from outside and shows in terminals and lists.
func TestItemTitleIsOneShortSafeLine(t *testing.T) {
	for _, tt := range []struct {
		item triggers.Item
		want string
	}{
		{triggers.Item{Key: "k"}, ""},
		{triggers.Item{Title: "an  invoice\r\n\x1b[31mred", By: "ana@example.com"}, "an invoice [31mred"},
		{triggers.Item{Title: "exe.\u202egpj"}, "exe. gpj"},
		{triggers.Item{By: "ana@example.com"}, "ana@example.com"},
	} {
		if got := itemTitle(tt.item); got != tt.want {
			t.Errorf("itemTitle(%+v) = %q, want %q", tt.item, got, tt.want)
		}
	}
	if got := itemTitle(triggers.Item{Title: strings.Repeat("ñ", 500)}); len(got) > maxTriggerTitle || !utf8.ValidString(got) {
		t.Errorf("a long title has %d bytes", len(got))
	}
}
