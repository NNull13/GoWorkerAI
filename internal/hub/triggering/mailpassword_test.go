package triggering_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/triggering"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail/imap/imaptest"
)

const mailTrigger = `{"source":"mail","project":"repo","mail":{"address":"me@gmail.com","from":["ana@example.com"]},
	"target":{"workflow":"demo","inputs":{"brief":"{{.from}}: {{.subject}} / {{.body}}"}}}`

const exampleMail = "Authentication-Results: mx.google.com; dmarc=pass header.from=example.com\nFrom: ana@example.com\n"

type mailFixture struct {
	*hub.Hub
	t      *testing.T
	db     *sqlite.Store
	server *imaptest.Server
	state  string
	clock  atomic.Int64
}

func newMailFixture(t *testing.T, definition string) *mailFixture {
	t.Helper()
	f := &mailFixture{t: t, db: hubtest.OpenStore(t), server: imaptest.New(), state: t.TempDir()}
	f.clock.Store(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC).UnixNano())
	f.Hub = hub.New(hub.Deps{Store: f.db, Specs: hubtest.Adapters(), StateDir: f.state, OpenMail: imap.Opener(f.server.Dial), Now: func() time.Time { return time.Unix(0, f.clock.Load()).UTC() }})
	if _, err := f.Publish(t.Context(), hubtest.TriggerConfig(definition), "none", true); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *mailFixture) nextPoll() []string {
	f.t.Helper()
	f.clock.Add(int64(time.Minute))
	hubtest.PollTimes(f.t, f.Hub, 3)
	return hubtest.TaskInputs(f.t, f.db)
}

func (f *mailFixture) lastError() string {
	f.t.Helper()
	state, err := f.db.TriggerState(f.t.Context(), "intake")
	if err != nil {
		f.t.Fatal(err)
	}
	return state.LastError
}

func TestMailTriggerStartsATaskPerMail(t *testing.T) {
	f := newMailFixture(t, withConditions(mailTrigger, `{"rules":[{"field":"subject","is":"starts_with","value":"task"}]}`))
	if got := f.nextPoll(); len(got) != 0 || !strings.Contains(f.lastError(), "has no password yet") {
		t.Fatalf("without a password: tasks %q, error %q", got, f.lastError())
	}
	if err := f.SetTriggerPassword(t.Context(), "intake", "wrong"); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("a wrong password = %v", err)
	}
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password+"\n"); err != nil {
		t.Fatal(err)
	}
	f.nextPoll()
	if f.lastError() != "" {
		t.Fatalf("error = %q", f.lastError())
	}

	f.server.Deliver(exampleMail + "Subject: hello\n\nnot a task")
	f.server.Deliver("From: ana@example.com\nSubject: task forged\n\nx")
	f.server.Deliver(exampleMail + "Subject: Task one\n\nfix the login")
	if got := f.nextPoll(); len(got) != 1 || got[0] != `{"brief":"ana@example.com: Task one / fix the login"}` {
		t.Fatalf("tasks = %q", got)
	}
	events, err := f.db.TriggerEvents(t.Context(), "intake", 20)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	titles := map[tasks.EventKind][]string{}
	for _, e := range events {
		if e.Kind == tasks.TriggerSkipped {
			reasons = append(reasons, string(e.Data))
		}
		if strings.Contains(string(e.Data), "forged") {
			t.Errorf("an event carries the text of a refused mail: %s", e.Data)
		}
		var data struct{ Title string }
		if err := json.Unmarshal(e.Data, &data); err != nil {
			t.Fatal(err)
		}
		titles[e.Kind] = append(titles[e.Kind], data.Title)
	}
	if len(reasons) != 2 || !strings.Contains(reasons[0], "sender_not_verified") || !strings.Contains(reasons[1], "conditions") {
		t.Fatalf("skips = %q", reasons)
	}
	if got, want := titles[tasks.TriggerSkipped], []string{"ana@example.com", "hello"}; !slices.Equal(got, want) {
		t.Errorf("titles of the skips = %q, want %q", got, want)
	}
	if got := titles[tasks.TriggerAdmitted]; !slices.Equal(got, []string{"Task one"}) {
		t.Errorf("titles of the starts = %q", got)
	}
}

// A mail that waits for a limit is not lost while the server is away.
func TestMailTriggerKeepsAWaitingMailWithoutNetwork(t *testing.T) {
	f := newMailFixture(t, strings.Replace(mailTrigger, `"target"`, `"limits":{"max_per_hour":1},"target"`, 1))
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
		t.Fatal(err)
	}
	f.nextPoll()
	f.server.Deliver(exampleMail + "Subject: one\n\nx")
	f.server.Deliver(exampleMail + "Subject: two\n\nx")
	if got := f.nextPoll(); len(got) != 1 {
		t.Fatalf("tasks = %q", got)
	}
	f.nextPoll()
	if state, err := f.db.TriggerState(t.Context(), "intake"); err != nil || state.Pending == "" {
		t.Fatalf("the second mail does not wait: %+v, %v", state, err)
	}
	f.server.SetDown(true)
	f.nextPoll()
	if !strings.Contains(f.lastError(), "connection refused") {
		t.Fatalf("error = %q", f.lastError())
	}
	f.server.SetDown(false)
	f.clock.Add(int64(2 * time.Hour))
	if got := f.nextPoll(); len(got) != 2 {
		t.Fatalf("the waiting mail was lost: %q", got)
	}
}

func TestMailTriggerStartsOverInAnotherMailbox(t *testing.T) {
	first, second := imaptest.New(), imaptest.New()
	for _, title := range []string{"one", "two", "three"} {
		second.Deliver(exampleMail + "Subject: old " + title + "\n\nText.")
	}
	f := newMailFixture(t, mailTrigger)
	f.OpenMail = imap.Opener(func(ctx context.Context, server string) (net.Conn, error) {
		if server == "imap.example.com:993" {
			return second.Dial(ctx, server)
		}
		return first.Dial(ctx, server)
	})
	signIn := func() {
		t.Helper()
		if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
			t.Fatal(err)
		}
	}
	signIn()
	f.nextPoll()
	first.Deliver(exampleMail + "Subject: new\n\nText.")
	if got := f.nextPoll(); len(got) != 1 {
		t.Fatalf("tasks = %q, want one for the new mail", got)
	}

	// Both servers number their mail alike, so the cursor of one looks good in the other.
	active, err := f.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(mailTrigger, `"from"`, `"server":"imap.example.com","verifier":"mx.google.com","from"`, 1)
	if _, err := f.Publish(t.Context(), hubtest.TriggerConfig(moved), active.ID, true); err != nil {
		t.Fatal(err)
	}
	signIn()
	if got := f.nextPoll(); len(got) != 1 {
		t.Fatalf("tasks = %q, want none for the mail that was there before", got)
	}
	second.Deliver(exampleMail + "Subject: arrived\n\nText.")
	if got := f.nextPoll(); len(got) != 2 || !strings.Contains(got[1], "arrived") {
		t.Fatalf("tasks = %q, want one more for the mail that arrived", got)
	}
}

func TestMailPasswordFile(t *testing.T) {
	f := newMailFixture(t, mailTrigger)
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
		t.Fatal(err)
	}
	files := func() []string {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(f.state, "mail", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	kept := files()
	if len(kept) != 1 {
		t.Fatalf("files = %q", kept)
	}
	info, err := os.Stat(kept[0])
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
	folder, err := os.Stat(filepath.Dir(kept[0]))
	if err != nil || folder.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode = %v, %v", folder.Mode(), err)
	}

	publish := func(definition string) {
		t.Helper()
		active, err := f.db.Active(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Publish(t.Context(), hubtest.TriggerConfig(definition), active.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	publish(strings.Replace(mailTrigger, "ana@example.com", "eva@example.com", 1))
	if got := files(); len(got) != 1 {
		t.Fatalf("a change of senders lost the password: %q", got)
	}
	// Another server must not get the password of this one.
	publish(strings.Replace(mailTrigger, `"from"`, `"server":"imap.evil.com","verifier":"evil.com","from"`, 1))
	if got := files(); len(got) != 0 {
		t.Fatalf("the password outlived its trigger: %q", got)
	}
	f.nextPoll()
	if !strings.Contains(f.lastError(), "has no password yet") {
		t.Fatalf("error = %q", f.lastError())
	}
}

func TestMailPasswordRecoversAFailingTrigger(t *testing.T) {
	f := newMailFixture(t, mailTrigger)
	for range triggering.FailingAfter {
		f.clock.Add(int64(time.Hour))
		hubtest.PollTimes(t, f.Hub, 1)
	}
	if list, err := f.FailingTriggers(t.Context()); err != nil || len(list) != 1 {
		t.Fatalf("failing = %+v, %v, want the trigger without a password", list, err)
	}
	if err := f.SetTriggerPassword(t.Context(), "intake", imaptest.Password); err != nil {
		t.Fatal(err)
	}
	if list, err := f.FailingTriggers(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("failing = %+v, %v, want none", list, err)
	}
	if got := triggerEvents(t, f.db, tasks.TriggerResumed); len(got) != 1 || got[0]["reason"] != "recovered" {
		t.Fatalf("events = %v, want one that says it recovered", got)
	}
}

func TestSetTriggerPasswordErrors(t *testing.T) {
	f := newMailFixture(t, hubtest.ManualTrigger)
	if err := f.SetTriggerPassword(t.Context(), "intake", "x"); err == nil || !strings.Contains(err.Error(), "only mail triggers") {
		t.Errorf("password of a manual trigger = %v", err)
	}
	if err := f.SetTriggerPassword(t.Context(), "nope", "x"); err == nil {
		t.Error("password of an unknown trigger was accepted")
	}
}
