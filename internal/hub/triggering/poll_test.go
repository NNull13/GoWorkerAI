package triggering_test

import (
	"context"
	"errors"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap/imaptest"
)

// slowMailbox answers a connection only after release.
type slowMailbox struct {
	*imaptest.Server
	asked, release chan struct{}
}

func newSlowMailbox(server *imaptest.Server) *slowMailbox {
	return &slowMailbox{server, make(chan struct{}, 100), make(chan struct{})}
}

func (m *slowMailbox) Dial(ctx context.Context, server string) (net.Conn, error) {
	m.asked <- struct{}{}
	select {
	case <-m.release:
		return m.Server.Dial(ctx, server)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// startSlowPoll signs in to the mailbox, delivers a mail, and starts a pass
// that waits for the mail server. The function it returns lets the pass end.
func (f *mailFixture) startSlowPoll() (finish func()) {
	f.t.Helper()
	if err := f.SetTriggerPassword(f.t.Context(), "intake", imaptest.Password); err != nil {
		f.t.Fatal(err)
	}
	f.nextPoll()
	f.server.Deliver(exampleMail + "Subject: hello\n\nText.")
	slow := newSlowMailbox(f.server)
	f.OpenMail = imap.Opener(slow.Dial)
	f.clock.Add(int64(time.Minute))
	done := make(chan error, 1)
	go func() { done <- f.PollTriggers(f.t.Context()) }()
	<-slow.asked
	return func() {
		f.t.Helper()
		close(slow.release)
		if err := <-done; err != nil {
			f.t.Fatal(err)
		}
	}
}

func TestSlowSourceHoldsNothingElseUp(t *testing.T) {
	f := newMailFixture(t, mailTrigger+`,"clock":`+hubtest.MinuteTrigger+`,"button":`+hubtest.ManualTrigger)
	finish := f.startSlowPoll()
	started := func(text string) bool {
		return slices.ContainsFunc(hubtest.TaskInputs(t, f.db), func(in string) bool { return strings.Contains(in, text) })
	}

	// A pass that finds the mailbox busy serves the schedule and returns.
	f.clock.Add(int64(time.Minute))
	slot := time.Unix(0, f.clock.Load()).UTC().Format(time.RFC3339)
	for i := 0; i < 100 && !started(slot); i++ {
		hubtest.PollTimes(t, f.Hub, 1)
	}
	if !started(slot) {
		t.Fatalf("tasks = %q, want the one of the schedule for %s", hubtest.TaskInputs(t, f.db), slot)
	}
	if _, _, err := f.FireTrigger(t.Context(), "button", "one", []byte(`{"title":"by hand"}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.PauseTrigger(t.Context(), "button", true); err != nil {
		t.Fatal(err)
	}
	if !started("by hand") || started("hello") {
		t.Fatalf("tasks = %q, want the one by hand and not the mail", hubtest.TaskInputs(t, f.db))
	}

	finish()
	if !started("hello") {
		t.Fatalf("tasks = %q, want the slow mail too", hubtest.TaskInputs(t, f.db))
	}
}

func TestReadingOfATriggerThatChangedIsDropped(t *testing.T) {
	publish := func(definition string) func(*mailFixture) error {
		return func(f *mailFixture) error {
			active, err := f.db.Active(f.t.Context())
			if err == nil {
				_, err = f.Publish(f.t.Context(), hubtest.TriggerConfig(definition), active.ID, true)
			}
			return err
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*mailFixture) error
		after  int
	}{
		{"paused", func(f *mailFixture) error { return f.PauseTrigger(f.t.Context(), "intake", true) }, 0},
		{"other conditions", publish(withConditions(mailTrigger, `{"rules":[{"field":"subject","is":"equals","value":"bye"}]}`)), 0},
		{"another source", publish(hubtest.ManualTrigger), 0},
		{"another password", func(f *mailFixture) error {
			f.OpenMail = imap.Opener(f.server.Dial)
			return f.SetTriggerPassword(f.t.Context(), "intake", imaptest.Password)
		}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newMailFixture(t, mailTrigger)
			finish := f.startSlowPoll()
			if err := tt.change(f); err != nil {
				t.Fatal(err)
			}
			changed, err := f.db.TriggerState(t.Context(), "intake")
			if err != nil {
				t.Fatal(err)
			}
			finish()
			if got := hubtest.TaskInputs(t, f.db); len(got) != 0 {
				t.Fatalf("tasks = %q, want none from what was read before the change", got)
			}
			if state, err := f.db.TriggerState(t.Context(), "intake"); err != nil || !reflect.DeepEqual(state, changed) {
				t.Fatalf("state = %+v, %v, want it as the change left it: %+v", state, err, changed)
			}
			if got := f.nextPoll(); len(got) != tt.after {
				t.Fatalf("tasks after the change = %q, want %d", got, tt.after)
			}
		})
	}
}

func TestSourcesAreReadAFewAtATime(t *testing.T) {
	const boxes = triggering.MaxSourceReads + 3
	var others strings.Builder
	for i := 1; i < boxes; i++ {
		others.WriteString(`,"box` + strconv.Itoa(i) + `":` + mailTrigger)
	}
	f := newMailFixture(t, mailTrigger+others.String())
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
		t.Fatal(err)
	}
	slow := newSlowMailbox(f.server)
	f.OpenMail = imap.Opener(slow.Dial)
	f.clock.Add(int64(time.Minute))
	done := make(chan error, 1)
	go func() { done <- f.PollTriggers(t.Context()) }()
	for range triggering.MaxSourceReads {
		<-slow.asked
	}
	select {
	case <-slow.asked:
		t.Errorf("more than %d sources were read at the same time", triggering.MaxSourceReads)
	case <-time.After(50 * time.Millisecond):
	}
	close(slow.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rest := len(slow.asked); rest != boxes-triggering.MaxSourceReads {
		t.Errorf("%d more sources were read after the first ones, want %d", rest, boxes-triggering.MaxSourceReads)
	}
}

func TestScheduleRunsFakeWorkflowFromHubRun(t *testing.T) {
	db := hubtest.OpenStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := hub.New(hub.Deps{
		Store: db, Specs: hubtest.Adapters(), Now: func() time.Time { return now },
		StateDir: t.TempDir(), Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}},
		NewAgent: hubtest.FakeFactory,
	})
	if _, err := h.Publish(t.Context(), hubtest.TriggerConfig(hubtest.MinuteTrigger), "none", true); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	hubtest.StartHub(t, h)
	deadline := time.Now().Add(hubtest.Wait)
	var task tasks.Task
	for time.Now().Before(deadline) {
		items, err := db.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && items[0].Status == tasks.AwaitingApproval {
			task = items[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if task.Source != "trigger/intake" {
		t.Fatalf("task at approval = %+v", task)
	}
	approval := hubtest.SoleApproval(t, db)
	if _, err := h.Decide(t.Context(), approval.ID, approval.Hash, tasks.Approve, "smoke"); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
}

type triggerCheckpointFailure struct {
	storage.Store
	err error
}

func (f triggerCheckpointFailure) SaveTrigger(ctx context.Context, state *storage.TriggerState, events ...storage.TriggerEvent) error {
	if state != nil && state.Pending == "" {
		return f.err
	}
	return f.Store.SaveTrigger(ctx, state, events...)
}

func TestScheduleRecoversAdmissionBeforeCursorCommit(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	h := hubtest.NewTriggerHub(t, db, &now, hubtest.MinuteTrigger)
	failure := errors.New("checkpoint interrupted")
	h.Poller.Store = triggerCheckpointFailure{db, failure}
	now = now.Add(time.Minute)
	if err := h.PollTriggers(ctx); !errors.Is(err, failure) {
		t.Fatalf("poll = %v, want injected failure after admission", err)
	}
	state, err := db.TriggerState(ctx, "intake")
	if err != nil || state.Pending != "2026-12-21T12:01:00Z" || state.Cursor != "2026-12-21T12:00:00Z" {
		t.Fatalf("crash state = %+v, %v", state, err)
	}

	h = hubtest.NewTriggerHub(t, db, &now, "")
	if err := h.PollTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := db.List(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("recovered tasks = %+v, %v", items, err)
	}
	state, err = db.TriggerState(ctx, "intake")
	if err != nil || state.Cursor != "2026-12-21T12:01:00Z" || state.Pending != "" {
		t.Fatalf("recovered state = %+v, %v", state, err)
	}
}
