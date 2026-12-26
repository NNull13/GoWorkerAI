package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

type fakeNoticeAPI struct {
	tasks map[string]client.Task
	inbox int
	// waiting are the tasks with an approval for a person.
	waiting []string
	// failing are the triggers that stopped working.
	failing []string
}

func (f *fakeNoticeAPI) GetTask(_ context.Context, id string) (client.Task, error) {
	found, ok := f.tasks[id]
	if !ok {
		return client.Task{}, errors.New("not found")
	}
	return found, nil
}

func (f *fakeNoticeAPI) Inbox(context.Context) (client.Inbox, error) {
	items := slices.Repeat([]client.InboxItem{{}}, f.inbox)
	for _, id := range f.waiting {
		items = append(items, client.InboxItem{TaskID: id, Kind: client.InboxApproval})
	}
	for _, id := range f.failing {
		items = append(items, client.InboxItem{TriggerID: id, Workflow: "review", Kind: client.InboxTrigger})
	}
	return client.Inbox{Items: items}, nil
}

type recordingNotifier struct {
	notices []Notice
	badges  []int
	err     error
}

func (r *recordingNotifier) Notify(notice Notice) error {
	if r.err != nil {
		return r.err
	}
	r.notices = append(r.notices, notice)
	return nil
}

func (r *recordingNotifier) SetBadge(count int) error {
	r.badges = append(r.badges, count)
	return nil
}

var noticeStart = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func taskEvent(seq int64, taskID, kind, data string) client.Event {
	return client.Event{Seq: seq, TaskID: &taskID, Kind: kind, Data: json.RawMessage(data), At: noticeStart.Add(time.Duration(seq) * time.Second)}
}

func newTestNotifications() (*Notifications, *fakeNoticeAPI, *recordingNotifier) {
	api := &fakeNoticeAPI{tasks: map[string]client.Task{
		"t_1": {ID: "t_1", Workflow: "fix", Status: "awaiting_approval", Inputs: json.RawMessage(`{"issue":"Login breaks\nmore detail"}`)},
		"t_2": {ID: "t_2", Workflow: "mission", Inputs: json.RawMessage(`{"summary":"Ship it"}`), Children: []string{"t_1"}},
		"t_3": {ID: "t_3", Workflow: "fix", Status: "awaiting_approval"},
	}}
	out := &recordingNotifier{}
	return NewNotifications(api, out, noticeStart), api, out
}

func TestEventNotices(t *testing.T) {
	t.Parallel()
	old := taskEvent(1, "t_1", "failed", `{}`)
	old.At = noticeStart.Add(-time.Second)
	allOff := &NotifyPrefs{Lang: "en"}
	tests := []struct {
		name   string
		prefs  *NotifyPrefs
		events []client.Event
		want   []string // "title | body"
	}{
		{name: "approval", events: []client.Event{taskEvent(1, "t_1", "awaiting_approval", `{}`)},
			want: []string{"Approval needed | Login breaks is waiting for your decision."}},
		{name: "approval that the policy gives", events: []client.Event{taskEvent(1, "t_3", "awaiting_approval", `{}`)}},
		{name: "failed", events: []client.Event{taskEvent(1, "t_1", "failed", `{}`)},
			want: []string{"Task failed | Login breaks needs a look."}},
		{name: "interrupted", events: []client.Event{taskEvent(1, "t_1", "interrupted", `{}`)},
			want: []string{"Task interrupted | Login breaks needs a look."}},
		{name: "provider limit", events: []client.Event{taskEvent(1, "t_1", "paused", `{"reason":"provider_limit"}`)},
			want: []string{"Task paused | Login breaks: the provider reached its limit."}},
		{name: "a value is missing", events: []client.Event{taskEvent(1, "t_1", "paused", `{"reason":"decision_needed"}`)},
			want: []string{"Task paused | Login breaks: a value is missing, so choose the path to follow."}},
		{name: "unknown pause reason", events: []client.Event{taskEvent(1, "t_1", "paused", `{"reason":"new"}`)},
			want: []string{"Task paused | Login breaks: paused."}},
		{name: "mission finished", events: []client.Event{taskEvent(1, "t_2", "succeeded", `{}`)},
			want: []string{"Mission finished | Ship it and its subtasks are done."}},
		{name: "a task without subtasks finishing is quiet", events: []client.Event{taskEvent(1, "t_1", "succeeded", `{}`)}},
		{name: "other events are quiet", events: []client.Event{taskEvent(1, "t_1", "step_completed", `{}`), {Kind: "hub_paused", At: noticeStart}}},
		{name: "older than the app", events: []client.Event{old}},
		{name: "unknown task", events: []client.Event{taskEvent(1, "t_9", "failed", `{}`)}},
		{name: "once per task and kind",
			events: []client.Event{taskEvent(1, "t_1", "failed", `{}`), taskEvent(2, "t_1", "interrupted", `{}`)},
			want:   []string{"Task failed | Login breaks needs a look."}},
		{name: "again after the task runs",
			events: []client.Event{taskEvent(1, "t_1", "awaiting_approval", `{}`), taskEvent(2, "t_1", "running", `{}`), taskEvent(3, "t_1", "awaiting_approval", `{}`)},
			want:   []string{"Approval needed | Login breaks is waiting for your decision.", "Approval needed | Login breaks is waiting for your decision."}},
		{name: "switched off", prefs: allOff, events: []client.Event{
			taskEvent(1, "t_1", "awaiting_approval", `{}`), taskEvent(2, "t_1", "failed", `{}`),
			taskEvent(3, "t_1", "paused", `{}`), taskEvent(4, "t_2", "succeeded", `{}`)}},
		{name: "spanish", prefs: &NotifyPrefs{Lang: "es", Pause: true},
			events: []client.Event{taskEvent(1, "t_1", "paused", `{"reason":"login_required"}`)},
			want:   []string{"Tarea en pausa | Login breaks: inicia sesión en el proveedor y luego reanuda."}},
		{name: "unknown language", prefs: &NotifyPrefs{Lang: "fr", Failure: true},
			events: []client.Event{taskEvent(1, "t_1", "failed", `{}`)},
			want:   []string{"Task failed | Login breaks needs a look."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			notes, api, out := newTestNotifications()
			api.waiting = []string{"t_1"}
			if tt.prefs != nil {
				notes.SetPrefs(*tt.prefs)
			}
			notes.Observe(t.Context(), tt.events)
			var got []string
			for _, notice := range out.notices {
				got = append(got, notice.Title+" | "+notice.Body)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("notices = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNoticeTextInEveryLanguage(t *testing.T) {
	t.Parallel()
	for key := range noticeText["en"] {
		if noticeText["es"][key] == "" {
			t.Errorf("es lacks %q", key)
		}
	}
	if len(noticeText["es"]) != len(noticeText["en"]) {
		t.Error("es and en have different keys")
	}
}

func TestFailedNoticeIsRetried(t *testing.T) {
	t.Parallel()
	notes, _, out := newTestNotifications()
	out.err = errors.New("unavailable")
	notes.Observe(t.Context(), []client.Event{taskEvent(1, "t_1", "failed", `{}`)})
	out.err = nil
	notes.Observe(t.Context(), []client.Event{taskEvent(2, "t_1", "failed", `{}`)})
	if len(out.notices) != 1 || out.notices[0].TaskID != "t_1" {
		t.Fatalf("notices = %+v", out.notices)
	}
}

func TestBadgeFollowsInbox(t *testing.T) {
	t.Parallel()
	notes, api, out := newTestNotifications()
	api.inbox = 2
	notes.Observe(t.Context(), nil) // the first page sets the badge
	api.inbox = 3
	notes.Observe(t.Context(), []client.Event{taskEvent(1, "t_1", "agent_message", `{}`)}) // cannot change the inbox
	notes.Observe(t.Context(), []client.Event{taskEvent(2, "t_1", "awaiting_approval", `{}`)})
	notes.Observe(t.Context(), []client.Event{taskEvent(3, "t_1", "handled", `{}`)}) // unchanged count
	api.inbox = 0
	notes.Observe(t.Context(), []client.Event{taskEvent(4, "t_1", "approval_approved", `{}`)})
	if want := []int{2, 3, 0}; !slices.Equal(out.badges, want) {
		t.Fatalf("badges = %v, want %v", out.badges, want)
	}
}

func TestAutonomyPauseUpdatesBadge(t *testing.T) {
	t.Parallel()
	notes, api, out := newTestNotifications()
	notes.Observe(t.Context(), nil)
	api.inbox = 1
	notes.Observe(t.Context(), []client.Event{{Kind: "autonomy_paused", At: noticeStart.Add(time.Second)}})
	if got := out.badges[len(out.badges)-1]; got != 1 {
		t.Fatalf("badges = %v", out.badges)
	}
}

func TestTriggerThatStoppedWorkingNotifiesOnce(t *testing.T) {
	t.Parallel()
	notes, api, out := newTestNotifications()
	event := func(kind string, after time.Duration) {
		notes.Observe(t.Context(), []client.Event{{Kind: kind, Data: json.RawMessage(`{"trigger_id":"mail"}`), At: noticeStart.Add(after)}})
	}
	titles := func(want ...string) {
		t.Helper()
		var got []string
		for _, notice := range out.notices {
			got = append(got, notice.Title+": "+notice.Body)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("notices = %q, want %q", got, want)
		}
	}
	const stopped = "A trigger stopped working: review does not start by itself anymore. The Cockpit says why."
	event("trigger_error", time.Second) // may work again
	titles()
	api.failing = []string{"mail"}
	event("trigger_error", -time.Second) // before the window opened
	titles()
	event("trigger_error", 2*time.Second)
	event("trigger_error", 3*time.Second)
	titles(stopped)
	if got := out.badges[len(out.badges)-1]; got != 1 {
		t.Fatalf("badges = %v, want 1 at the end", out.badges)
	}
	api.failing = nil
	event("trigger_resumed", 4*time.Second)
	if got := out.badges[len(out.badges)-1]; got != 0 {
		t.Fatalf("badges = %v, want 0 at the end", out.badges)
	}
	api.failing = []string{"mail"}
	event("trigger_error", 5*time.Second)
	titles(stopped, stopped)
	event("config_published", 6*time.Second) // changed something else
	event("trigger_error", 6*time.Second)
	titles(stopped, stopped)
	api.failing = nil
	event("config_published", 6*time.Second)
	api.failing = []string{"mail"}
	event("trigger_error", 6*time.Second)
	titles(stopped, stopped, stopped)
	notes.SetPrefs(NotifyPrefs{Lang: "es"})
	event("trigger_resumed", 6*time.Second)
	event("trigger_error", 7*time.Second)
	titles(stopped, stopped, stopped)
}

func TestNotifySettingsRoute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, method, path, body string
		status                   int
		approval                 bool
	}{
		{"saves", http.MethodPost, "/notifications/settings", `{"lang":"es","approval":false}`, http.StatusOK, false},
		{"rejects bad JSON", http.MethodPost, "/notifications/settings", `{`, http.StatusBadRequest, true},
		{"passes others on", http.MethodGet, "/snapshot.json", ``, http.StatusTeapot, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			notes, _, _ := newTestNotifications()
			handler := notes.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusTeapot)
			}))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))
			if w.Code != tt.status || notes.currentPrefs().Approval != tt.approval {
				t.Fatalf("status = %d, prefs = %+v", w.Code, notes.currentPrefs())
			}
		})
	}
}
