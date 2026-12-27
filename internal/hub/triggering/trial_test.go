package triggering_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap/imaptest"
)

// try returns a line per item: what it is, and its input or why it is skipped.
func try(t *testing.T, h *hub.Hub, id, definition, password string) []string {
	t.Helper()
	before, err := h.Intake.Store.EventsAfter(t.Context(), 0, 1000, "")
	if err != nil {
		t.Fatal(err)
	}
	trials, err := h.TryTrigger(t.Context(), id, json.RawMessage(definition), nil, password)
	if err != nil {
		t.Fatal(err)
	}
	after, err := h.Intake.Store.EventsAfter(t.Context(), 0, 1000, "")
	if err != nil || len(after) != len(before) {
		t.Fatalf("a trial recorded %d events, %v", len(after)-len(before), err)
	}
	lines := make([]string, len(trials))
	for i, trial := range trials {
		var inputs struct {
			Brief string `json:"brief"`
		}
		if (trial.Skip == "") != (json.Unmarshal(trial.Inputs, &inputs) == nil) {
			t.Fatalf("trial = %+v, want inputs or a reason", trial)
		}
		lines[i] = trial.Title + "|" + trial.By + "|" + trial.Skip + inputs.Brief
	}
	return lines
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("trial = %q, want %q", got, want)
	}
}

func TestTryCommitTrigger(t *testing.T) {
	f := newCommitFixture(t, commitTrigger)
	f.commit("Fix login")
	f.commit("Release 2")
	wantLines(t, try(t, f.Hub, "intake", "", ""),
		"Release 2|test|1 on develop: Release 2 (test)", "Fix login|test|1 on develop: Fix login (test)", "first|test|1 on develop: first (test)")
	// A definition that nobody published yet.
	release := withConditions(commitTrigger, `{"rules":[{"field":"title","is":"starts_with","value":"release"}]}`)
	wantLines(t, try(t, f.Hub, "", release, ""),
		"Release 2|test|1 on develop: Release 2 (test)", "Fix login|test|conditions", "first|test|conditions")
	if state, err := f.db.TriggerStates(t.Context()); err != nil || len(state) != 1 || state[0].Pending != "" {
		t.Fatalf("states = %+v, %v, want only the published trigger, as it was", state, err)
	}

	f.nextPoll()
	f.commit("by a person")
	f.nextPoll()
	started, err := f.db.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	own := []byte(`{"commit":"` + f.commit("of the trigger") + `"}`)
	if err := f.db.RecordTaskEvent(t.Context(), started[0].ID, tasks.Event{Kind: tasks.DeliveryStarted, Data: own}); err != nil {
		t.Fatal(err)
	}
	if got := try(t, f.Hub, "intake", "", "")[0]; got != "of the trigger|test|own_delivery" {
		t.Fatalf("own delivery = %q", got)
	}
}

func TestTryMailTrigger(t *testing.T) {
	f := newMailFixture(t, hubtest.ManualTrigger)
	f.server.Deliver(exampleMail + "Subject: Invoice 7\nDate: Wed, 23 Dec 2026 09:00:00 -0300\n\nPlease pay.")
	f.server.Deliver("From: eve@example.com\nSubject: private\n\nsecret")
	f.server.Deliver("From: ana@example.com\nSubject: forged\n\nsecret")
	f.server.Deliver(exampleMail + "Subject: Lunch\n\nToday?")
	definition := withConditions(mailTrigger, `{"rules":[{"field":"subject","is":"contains","value":"invoice"}]}`)
	if _, err := f.TryTrigger(t.Context(), "", json.RawMessage(definition), nil, ""); err == nil || !strings.Contains(err.Error(), "has no password yet") {
		t.Fatalf("without a password: %v", err)
	}
	wantLines(t, try(t, f.Hub, "", definition, imaptest.Password),
		"Lunch|ana@example.com|conditions", "|ana@example.com|sender_not_verified", "|eve@example.com|sender_not_allowed",
		"Invoice 7|ana@example.com|ana@example.com: Invoice 7 / Please pay.")
	if files, err := os.ReadDir(filepath.Join(f.state, "mail")); err == nil && len(files) > 0 {
		t.Fatalf("the trial kept the password: %v", files)
	}
}

func TestTryScheduleShowsItsNextTimes(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 30, 0, time.UTC) // a Friday
	h := hubtest.NewTriggerHub(t, hubtest.OpenStore(t), &now, hubtest.ManualTrigger)
	weekdays := strings.Replace(hubtest.MinuteTrigger, "* * * * *", "0 9 * * 1-5", 1)
	wantLines(t, try(t, h, "", weekdays, ""), "||2026-12-28T09:00:00Z", "||2026-12-29T09:00:00Z", "||2026-12-30T09:00:00Z", "||2026-12-31T09:00:00Z", "||2027-01-01T09:00:00Z")
}

func TestTrySaysWhyATaskCannotStart(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name         string
		changes      []string
		skip, detail string
	}{
		// The sample passes the check of a publication, and no other slot does.
		{"input", []string{`"max_bytes":64`, `"max_bytes":64,"enum":["2026-01-01T00:00:00Z"]`}, "invalid_inputs", "inputs.brief"},
		{"rails", []string{
			`"profile":"agent"}`, `"profile":"agent","context":{"touches_input":"brief"}}`,
			`"adapter":"fake"`, `"adapter":"fake","access":"edit"`,
			`"apiVersion"`, `"rails":{"paths":{"deny":["2026-12*"]}},"apiVersion"`,
		}, "paths_deny", `declared path "2026-12-21T12:01:00Z" matches paths.deny "2026-12*"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := strings.NewReplacer(tt.changes...).Replace(string(hubtest.TriggerConfig(hubtest.MinuteTrigger)))
			h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Specs: hubtest.Adapters(), Now: func() time.Time { return now }})
			if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
				t.Fatal(err)
			}
			trials, err := h.TryTrigger(t.Context(), "intake", nil, nil, "")
			if err != nil || len(trials) != triggering.UpcomingSlots || trials[0].Skip != tt.skip || !strings.Contains(trials[0].Detail, tt.detail) {
				t.Fatalf("trials = %+v, %v, want %s: %s", trials, err, tt.skip, tt.detail)
			}
		})
	}
}

// The window tries a trigger of a workflow that nobody published yet.
func TestTryTriggerOfANewWorkflow(t *testing.T) {
	f := newCommitFixture(t, commitTrigger)
	f.commit("Fix login")
	trigger := strings.Replace(commitTrigger, `"workflow":"demo"`, `"workflow":"fresh"`, 1)
	if trigger == commitTrigger {
		t.Fatalf("the fixture changed: %s", commitTrigger)
	}
	if _, err := f.TryTrigger(t.Context(), "", json.RawMessage(trigger), nil, ""); err == nil {
		t.Error("a trigger starts a workflow that is not there")
	}
	active, err := f.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Workflows map[string]json.RawMessage `json:"workflows"`
	}
	if err := json.Unmarshal(active.Data, &config); err != nil {
		t.Fatal(err)
	}
	trials, err := f.TryTrigger(t.Context(), "", json.RawMessage(trigger), config.Workflows["demo"], "")
	if err != nil || len(trials) == 0 || trials[0].Skip != "" {
		t.Errorf("trials = %+v, %v", trials, err)
	}
}

func TestTryTriggerErrors(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := hubtest.NewTriggerHub(t, hubtest.OpenStore(t), &now, hubtest.ManualTrigger)
	for _, tt := range []struct{ name, id, definition, want string }{
		{"unknown", "nope", "", storage.ErrNotFound.Error()},
		{"by request", "intake", "", "starts by request"},
		{"not valid", "", strings.Replace(hubtest.MinuteTrigger, "* * * * *", "* * *", 1), "cron requires five fields"},
		{"never", "", strings.Replace(hubtest.MinuteTrigger, "* * * * *", "0 0 31 2 *", 1), "no slot"},
		{"not JSON", "", "{", "not valid JSON"},
		{"unknown field", "", `{"source":"fire","surprise":1}`, "surprise"},
	} {
		_, err := h.TryTrigger(t.Context(), tt.id, json.RawMessage(tt.definition), nil, "")
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
		var known *fault.Error
		if !errors.As(err, &known) && !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("%s: %v is an internal error", tt.name, err)
		}
	}
}
