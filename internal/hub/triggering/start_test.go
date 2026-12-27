package triggering_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap/imaptest"
)

// wantStart starts a trigger by hand and checks the task that comes back.
func wantStart(t *testing.T, h *hub.Hub, item, id string, repeated bool) {
	t.Helper()
	task, duplicate, err := h.StartTrigger(t.Context(), "intake", item)
	if err != nil || task.ID != id || duplicate != repeated {
		t.Fatalf("start = %s, repeated %t, %v, want %s, repeated %t", task.ID, duplicate, err, id, repeated)
	}
	if task.Source != "trigger/intake" {
		t.Fatalf("source = %s", task.Source)
	}
}

// trialKeys returns the key of each item that a trigger can be started with, by title.
func trialKeys(t *testing.T, h *hub.Hub) map[string]string {
	t.Helper()
	trials, err := h.TryTrigger(t.Context(), "intake", nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, trial := range trials {
		keys[trial.Title] = trial.Key
	}
	return keys
}

func TestStartScheduleByHand(t *testing.T) {
	now := time.Date(2026, 12, 21, 8, 59, 40, 0, time.UTC)
	db := hubtest.OpenStore(t)
	h := hubtest.NewTriggerHub(t, db, &now, strings.Replace(hubtest.MinuteTrigger, "* * * * *", "0 9 * * *", 1))
	wantStart(t, h, "", "t_0001", false)
	wantStart(t, h, "", "t_0001", true)
	events, err := db.TriggerEvents(t.Context(), "intake", 5)
	if err != nil || len(events) != 1 || events[0].Kind != tasks.TriggerAdmitted || !strings.Contains(string(events[0].Data), `"reason":"by_hand"`) {
		t.Fatalf("events = %+v, %v, want one start by hand", events, err)
	}

	// In the minute of the schedule, both are the same start.
	now = now.Add(time.Minute)
	wantStart(t, h, "", "t_0002", false)
	hubtest.PollTimes(t, h, 2)
	now = now.Add(time.Minute)
	hubtest.PollTimes(t, h, 2)
	if got, want := hubtest.TaskInputs(t, db), []string{`{"brief":"2026-12-21T08:59:00Z"}`, `{"brief":"2026-12-21T09:00:00Z"}`}; !slices.Equal(got, want) {
		t.Fatalf("tasks = %q, want %q", got, want)
	}

	// Other inputs do not make it another start.
	wantStart(t, h, "", "t_0003", false)
	active, err := db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Publish(t.Context(), hubtest.TriggerConfig(strings.NewReplacer("* * * * *", "0 9 * * *", "{{.slot}}", "at {{.slot}}").Replace(hubtest.MinuteTrigger)), active.ID, true); err != nil {
		t.Fatal(err)
	}
	wantStart(t, h, "", "t_0003", true)
}

func TestStartCommitByHand(t *testing.T) {
	f := newCommitFixture(t, withConditions(commitTrigger, `{"rules":[{"field":"title","is":"starts_with","value":"release"}]}`))
	f.nextPoll()
	f.commit("typo")
	keys := trialKeys(t, f.Hub)
	// The person chose it, whatever the conditions say. The trigger goes on as before.
	wantStart(t, f.Hub, keys["typo"], "t_0001", false)
	wantStart(t, f.Hub, keys["typo"], "t_0001", true)
	f.want(f.nextPoll(), "1 on develop: typo (test)")

	// It takes nothing from the trigger when both arrive together.
	f.commit("release 0")
	wantStart(t, f.Hub, f.commit("typo 2"), "t_0002", false)
	f.want(f.nextPoll(), "1 on develop: typo (test)", "1 on develop: typo 2 (test)", "2 on develop: release 0 (test)")

	// Before the trigger sees it: it does not start another.
	wantStart(t, f.Hub, f.commit("release 1"), "t_0004", false)
	if got := f.nextPoll(); len(got) != 4 {
		t.Fatalf("tasks = %q, want no other", got)
	}

	// After it did, and with what else had arrived with it.
	f.commit("release 2")
	newest := f.commit("release 3")
	f.nextPoll()
	wantStart(t, f.Hub, newest, "t_0005", true)
	trials, err := f.TryTrigger(t.Context(), "intake", nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	var started []string
	for _, trial := range trials {
		started = append(started, trial.Title+" "+trial.TaskID)
	}
	if want := []string{"release 3 t_0005", "release 2 ", "release 1 t_0004", "typo 2 t_0002", "release 0 ", "typo t_0001", "first "}; !slices.Equal(started, want) {
		t.Fatalf("started = %q, want %q", started, want)
	}
	// Another branch has other items, even when they look the same.
	hubtest.FailureGit(t, f.repo, "branch", "other")
	trials, err = f.TryTrigger(t.Context(), "intake", []byte(strings.Replace(commitTrigger, `"branch":"develop"`, `"branch":"other"`, 1)), nil, "")
	if err != nil || len(trials) == 0 || trials[0].TaskID != "" {
		t.Fatalf("trials of another branch = %+v, %v, want no task", trials, err)
	}
}

func TestStartMailByHand(t *testing.T) {
	f := newMailFixture(t, mailTrigger)
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
		t.Fatal(err)
	}
	// It arrived before the trigger, which does not start it by itself.
	f.server.Deliver(exampleMail + "Subject: Invoice\n\nPay.")
	f.server.Deliver("From: ana@example.com\nSubject: forged\n\nPay.")
	f.nextPoll()
	keys := trialKeys(t, f.Hub)
	if _, _, err := f.StartTrigger(t.Context(), "intake", keys[""]); err == nil || !strings.Contains(err.Error(), "sender_not_verified") {
		t.Fatalf("a mail whose sender nobody verified = %v", err)
	}
	wantStart(t, f.Hub, keys["Invoice"], "t_0001", false)

	f.server.SetDown(true)
	wantStart(t, f.Hub, keys["Invoice"], "t_0001", true)
	if got := hubtest.TaskInputs(t, f.db); len(got) != 1 {
		t.Fatalf("tasks = %q, want one", got)
	}
}

func TestStartByHandRespectsPausesAndLimits(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	db := hubtest.OpenStore(t)
	h := hubtest.NewTriggerHub(t, db, &now, strings.Replace(strings.Replace(hubtest.MinuteTrigger, "* * * * *", "0 9 * * *", 1), `"catch_up"`, `"limits":{"max_open":1},"catch_up"`, 1))
	refused := func(want error) {
		t.Helper()
		if _, _, err := h.StartTrigger(t.Context(), "intake", ""); !errors.Is(err, want) {
			t.Fatalf("start = %v, want %v", err, want)
		}
	}
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	do(h.PauseTrigger(t.Context(), "intake", true))
	refused(storage.ErrTriggerPaused)
	do(h.PauseTrigger(t.Context(), "intake", false))
	do(h.PauseAutonomy(t.Context(), ""))
	refused(storage.ErrAutonomyPaused)
	do(h.ResumeAutonomy(t.Context()))
	do(h.SetStartApproval(t.Context(), true))
	wantStart(t, h, "", "t_0001", false)
	if task, err := db.Get(t.Context(), "t_0001"); err != nil || task.Status != tasks.Queued {
		t.Fatalf("what a person starts = %s, %v; want queued", task.Status, err)
	}
	now = now.Add(time.Minute)
	refused(storage.ErrTriggerLimit)

	events, err := db.TriggerEvents(t.Context(), "intake", 10)
	do(err)
	for _, e := range events {
		if e.Kind == tasks.TriggerSkipped || e.Kind == tasks.TriggerError {
			t.Errorf("a refused start says that an item waits: %s", e.Data)
		}
	}
}

// What the trigger may not have by the time that its source answers starts nothing.
func TestStartOfATriggerThatChangedIsRefused(t *testing.T) {
	f := newMailFixture(t, mailTrigger)
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
		t.Fatal(err)
	}
	f.server.Deliver(exampleMail + "Subject: Invoice\n\nPay.")
	key := trialKeys(t, f.Hub)["Invoice"]
	slow := newSlowMailbox(f.server)
	f.OpenMail = imap.Opener(slow.Dial)
	failed := make(chan error, 1)
	go func() {
		_, _, err := f.StartTrigger(t.Context(), "intake", key)
		failed <- err
	}()
	<-slow.asked
	active, err := f.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Publish(t.Context(), hubtest.TriggerConfig(strings.Replace(mailTrigger, "{{.from}}: ", "", 1)), active.ID, true); err != nil {
		t.Fatal(err)
	}
	close(slow.release)
	if err := <-failed; !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "configuration changed") {
		t.Fatalf("start = %v, want a conflict", err)
	}
	if got := hubtest.TaskInputs(t, f.db); len(got) != 0 {
		t.Fatalf("tasks = %q, want none", got)
	}
}

func TestStartTriggerErrors(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct{ name, definition, id, item, want string }{
		{"unknown", hubtest.ManualTrigger, "nope", "", storage.ErrNotFound.Error()},
		{"by request", hubtest.ManualTrigger, "intake", "", "triggers fire"},
		{"schedule with an item", hubtest.MinuteTrigger, "intake", "2026-12-21T09:00:00Z", "leave out the item"},
		{"mail without an item", mailTrigger, "intake", "", "choose an item"},
	} {
		h := hubtest.NewTriggerHub(t, hubtest.OpenStore(t), &now, tt.definition)
		_, _, err := h.StartTrigger(t.Context(), tt.id, tt.item)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
	f := newCommitFixture(t, commitTrigger)
	if _, _, err := f.StartTrigger(t.Context(), "intake", strings.Repeat("0", 40)); err == nil || !strings.Contains(err.Error(), "not among the last ones") {
		t.Errorf("an item that the source does not have: %v", err)
	}
}
