package hub

import (
	"context"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/imap"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/imap/imaptest"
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
	f.openMail = imap.Opener(slow.Dial)
	f.clock.Add(int64(time.Minute))
	done := make(chan error, 1)
	go func() { done <- f.pollTriggers(f.t.Context()) }()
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
	f := newMailFixture(t, mailTrigger+`,"clock":`+minuteTrigger+`,"button":`+manualTrigger)
	finish := f.startSlowPoll()
	started := func(text string) bool {
		return slices.ContainsFunc(taskInputs(t, f.db), func(in string) bool { return strings.Contains(in, text) })
	}

	// A pass that finds the mailbox busy serves the schedule and returns.
	f.clock.Add(int64(time.Minute))
	slot := time.Unix(0, f.clock.Load()).UTC().Format(time.RFC3339)
	for i := 0; i < 100 && !started(slot); i++ {
		pollTimes(t, f.Hub, 1)
	}
	if !started(slot) {
		t.Fatalf("tasks = %q, want the one of the schedule for %s", taskInputs(t, f.db), slot)
	}
	if _, _, err := f.FireTrigger(t.Context(), "button", "one", []byte(`{"title":"by hand"}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.PauseTrigger(t.Context(), "button", true); err != nil {
		t.Fatal(err)
	}
	if !started("by hand") || started("hello") {
		t.Fatalf("tasks = %q, want the one by hand and not the mail", taskInputs(t, f.db))
	}

	finish()
	if !started("hello") {
		t.Fatalf("tasks = %q, want the slow mail too", taskInputs(t, f.db))
	}
}

func TestReadingOfATriggerThatChangedIsDropped(t *testing.T) {
	publish := func(definition string) func(*mailFixture) error {
		return func(f *mailFixture) error {
			active, err := f.db.Active(f.t.Context())
			if err == nil {
				_, err = f.Publish(f.t.Context(), triggerConfig(definition), active.ID, true)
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
		{"another source", publish(manualTrigger), 0},
		{"another password", func(f *mailFixture) error {
			f.openMail = imap.Opener(f.server.Dial)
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
			if got := taskInputs(t, f.db); len(got) != 0 {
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
	const boxes = maxSourceReads + 3
	var others strings.Builder
	for i := 1; i < boxes; i++ {
		others.WriteString(`,"box` + strconv.Itoa(i) + `":` + mailTrigger)
	}
	f := newMailFixture(t, mailTrigger+others.String())
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
		t.Fatal(err)
	}
	slow := newSlowMailbox(f.server)
	f.openMail = imap.Opener(slow.Dial)
	f.clock.Add(int64(time.Minute))
	done := make(chan error, 1)
	go func() { done <- f.pollTriggers(t.Context()) }()
	for range maxSourceReads {
		<-slow.asked
	}
	select {
	case <-slow.asked:
		t.Errorf("more than %d sources were read at the same time", maxSourceReads)
	case <-time.After(50 * time.Millisecond):
	}
	close(slow.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rest := len(slow.asked); rest != boxes-maxSourceReads {
		t.Errorf("%d more sources were read after the first ones, want %d", rest, boxes-maxSourceReads)
	}
}
