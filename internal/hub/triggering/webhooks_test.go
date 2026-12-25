package triggering_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/webhook"
)

const webhookTrigger = `{"source":"webhook","project":"repo","limits":{"max_per_day":20},"sample":{"title":"Example"},
	"target":{"workflow":"demo","inputs":{"brief":"{{.data.title}}"}}}`

// webhookFixture is a hub that can stop and start again over the same state.
type webhookFixture struct {
	*hub.Hub
	t   *testing.T
	db  *sqlite.Store
	dir string
}

func newWebhookFixture(t *testing.T) *webhookFixture {
	t.Helper()
	f := &webhookFixture{t: t, db: hubtest.OpenStore(t), dir: t.TempDir()}
	f.restart()
	f.publish(webhookTrigger)
	return f
}

func (f *webhookFixture) restart() {
	f.Hub = hub.New(hub.Deps{Store: f.db, Specs: hubtest.Adapters(), StateDir: f.dir, Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }})
}

func (f *webhookFixture) publish(definition string) {
	f.t.Helper()
	expected := "none"
	if active, err := f.db.Active(f.t.Context()); err == nil {
		expected = active.ID
	}
	config := append([]byte(`{"webhooks":{"reach":"computer"},`), hubtest.TriggerConfig(definition)[1:]...)
	if _, err := f.Publish(f.t.Context(), config, expected, true); err != nil {
		f.t.Fatal(err)
	}
}

func (f *webhookFixture) createKey() string {
	f.t.Helper()
	key, err := f.CreateWebhookKey(f.t.Context(), "intake")
	if err != nil || !strings.HasPrefix(key, triggering.WebhookKeyPrefix) || len(key) < 40 {
		f.t.Fatalf("new key of %d bytes, %v", len(key), err)
	}
	return key
}

func (f *webhookFixture) wantKey(want string) {
	f.t.Helper()
	if key, err := f.WebhookKey("intake"); err != nil || key != want {
		f.t.Fatalf("key = %q, %v, want %q", key, err, want)
	}
}

func webhookItem(t *testing.T, key, body string) triggers.Item {
	t.Helper()
	item, err := webhook.Item(key, "application/json", "", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestWebhookPublishValidatesTheTrigger(t *testing.T) {
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Specs: hubtest.Adapters()})
	for _, tt := range []struct{ name, old, new, want string }{
		{"no limit", `"limits":{"max_per_day":20},`, "", "need limits.max_per_hour"},
		{"only a limit of open tasks", "max_per_day", "max_open", "need limits.max_per_hour"},
		{"a field that the sample lacks", "{{.data.title}}", "{{.data.name}}", "map has no entry"},
		{"a schedule", `"project"`, `"cron":"* * * * *","project"`, "only a sample"},
		{"a branch", `"project"`, `"branch":"main","project"`, "only supported for git"},
		{"conditions on another field", `"project"`, `"conditions":{"rules":[{"field":"from","is":"contains","value":"x"}]},"project"`, "one of text, event"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.Publish(t.Context(), hubtest.TriggerConfig(strings.Replace(webhookTrigger, tt.old, tt.new, 1)), "none", true)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Publish = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestWebhookConfirmsWhoCanReachIt(t *testing.T) {
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Specs: hubtest.Adapters()})
	_, err := h.Publish(t.Context(), append([]byte(`{"webhooks":{"reach":"network"},`), []byte(hubtest.RunConfig)[1:]...), "none", false)
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Kind != fault.AuthorityConfirmation || strings.Join(failure.Changes, " ") != "webhooks/network" {
		t.Fatalf("the first configuration opens a port without asking: %v", err)
	}
}

func TestWebhookKeyLivesWithItsTrigger(t *testing.T) {
	f := newWebhookFixture(t)
	f.wantKey("")
	first := f.createKey()
	f.wantKey(first)
	f.restart()
	f.publish(strings.Replace(webhookTrigger, `"max_per_day":20`, `"max_per_day":10`, 1))
	f.wantKey(first)
	second := f.createKey()
	if second == first {
		t.Fatal("a new key is the old one")
	}
	f.wantKey(second)

	files, err := filepath.Glob(filepath.Join(f.dir, "webhooks", "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %q, %v, want one", files, err)
	}
	for path, want := range map[string]os.FileMode{files[0]: 0o600, filepath.Dir(files[0]): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v, %v, want %o", path, info.Mode(), err, want)
		}
	}
	events, err := f.db.EventsAfter(t.Context(), 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	created := 0
	for _, event := range events {
		if strings.Contains(string(event.Data), triggering.WebhookKeyPrefix) {
			t.Fatalf("an event has a key: %s", event.Data)
		}
		if event.Kind == tasks.WebhookKeyCreated {
			created++
		}
	}
	if created != 2 {
		t.Fatalf("%d events of new keys, want 2", created)
	}

	// A trigger that comes back with the same name starts without a key.
	f.publish(hubtest.ManualTrigger)
	f.publish(webhookTrigger)
	f.wantKey("")
}

func TestWebhookKeyErrors(t *testing.T) {
	f := newWebhookFixture(t)
	if _, err := f.CreateWebhookKey(t.Context(), "nope"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("key for no trigger = %v", err)
	}
	f.publish(hubtest.ManualTrigger)
	if _, err := f.CreateWebhookKey(t.Context(), "intake"); err == nil || !strings.Contains(err.Error(), "only webhook triggers") {
		t.Fatalf("key for another source = %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "webhooks"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.publish(webhookTrigger)
	if _, err := f.CreateWebhookKey(t.Context(), "intake"); err == nil {
		t.Fatal("a key that was not kept looks made")
	}
}

func TestReceiveWebhookRefusesOtherTriggers(t *testing.T) {
	f := newWebhookFixture(t)
	item := webhookItem(t, "one", `{"title":"Hello"}`)
	if _, _, err := f.ReceiveWebhook(t.Context(), "nobody", item); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("trigger that does not exist = %v, want not found", err)
	}
	// The same ID now belongs to a trigger that a request from outside must not start.
	f.publish(strings.Replace(webhookTrigger, `"webhook"`, `"fire"`, 1))
	if _, _, err := f.ReceiveWebhook(t.Context(), "intake", item); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("trigger of another source = %v, want not found", err)
	}
	if got := hubtest.TaskInputs(t, f.db); len(got) != 0 {
		t.Errorf("tasks = %q, want none", got)
	}
}

func TestWebhookStartsOnlyByRequest(t *testing.T) {
	f := newWebhookFixture(t)
	wantLines(t, try(t, f.Hub, "intake", "", ""), "Example||Example")
	if err := f.PollTriggers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.StartTrigger(t.Context(), "intake", ""); err == nil || !strings.Contains(err.Error(), "another program") {
		t.Fatalf("start by hand = %v", err)
	}
	if got := hubtest.TaskInputs(t, f.db); len(got) != 0 {
		t.Fatalf("tasks = %q, want none before a request", got)
	}
}

func TestWebhookSurvivesRestart(t *testing.T) {
	f := newWebhookFixture(t)
	receive := func(key, body string, duplicate bool) error {
		t.Helper()
		_, repeated, err := f.ReceiveWebhook(t.Context(), "intake", webhookItem(t, key, body))
		if err == nil && repeated != duplicate {
			t.Fatalf("repeated = %t, want %t", repeated, duplicate)
		}
		return err
	}
	if err := receive("a", `{"title":"one"}`, false); err != nil {
		t.Fatal(err)
	}
	f.restart()
	if err := receive("a", `{"title":"one"}`, true); err != nil {
		t.Fatal(err)
	}
	if err := receive("a", `{"title":"two"}`, false); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("the same key with another body = %v", err)
	}
	if got := hubtest.TaskInputs(t, f.db); len(got) != 1 || got[0] != `{"brief":"one"}` {
		t.Fatalf("tasks = %q, want one", got)
	}
}

func TestWebhookWaitsForAutonomy(t *testing.T) {
	f := newWebhookFixture(t)
	if err := f.PauseAutonomy(t.Context(), "holidays"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.ReceiveWebhook(t.Context(), "intake", webhookItem(t, "a", `{"title":"one"}`)); !errors.Is(err, storage.ErrAutonomyPaused) {
		t.Fatalf("receive while everything is paused = %v", err)
	}
}
