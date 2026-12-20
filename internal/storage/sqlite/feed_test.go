package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestFeedResumesAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)
	revision := publishTestRevision(t, s, "none", "{}")
	first := submitTestTask(t, s, revision)
	second := submitTestTask(t, s, revision)
	if err := s.Cancel(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	all, err := s.EventsAfter(ctx, 0, 10, "")
	if err != nil || len(all) != 4 {
		t.Fatalf("initial feed = %+v, %v", all, err)
	}
	for i, event := range all {
		if event.Seq != int64(i+1) {
			t.Fatalf("sequence at %d = %d", i, event.Seq)
		}
	}
	if all[0].TaskID != nil || all[1].TaskID == nil || *all[1].TaskID != first.ID {
		t.Fatalf("unexpected task IDs in feed: %+v", all)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, path)
	if err := s.Cancel(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	page, err := s.EventsAfter(ctx, all[1].Seq, 2, "")
	if err != nil || !reflect.DeepEqual(page, all[2:]) {
		t.Fatalf("resumed page = %+v, %v, want %+v", page, err, all[2:])
	}
	tail, err := s.EventsAfter(ctx, page[1].Seq, 2, "")
	if err != nil || len(tail) != 1 || tail[0].Seq != all[3].Seq+1 || tail[0].Kind != tasks.EventKind(tasks.Cancelled) {
		t.Fatalf("tail page = %+v, %v", tail, err)
	}
	empty, err := s.EventsAfter(ctx, tail[0].Seq, 2, "")
	if err != nil || len(empty) != 0 {
		t.Fatalf("page after tail = %+v, %v", empty, err)
	}
	filtered, err := s.EventsAfter(ctx, all[1].Seq, 2, first.ID)
	if err != nil || !reflect.DeepEqual(filtered, all[3:]) {
		t.Fatalf("filtered page = %+v, %v", filtered, err)
	}
}

func TestFeedMigrationPreservesLegacyCursor(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v2.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, schema+`
		ALTER TABLE tasks ADD COLUMN delivered_branch TEXT;
		ALTER TABLE tasks ADD COLUMN delivered_commit TEXT;
		INSERT INTO revisions VALUES ('legacy', x'7b7d', 0);
		UPDATE hub SET revision = 'legacy';
		INSERT INTO tasks (revision, workflow, project, inputs, signature)
			VALUES ('legacy', 'demo', 'repo', x'7b7d', '');
		INSERT INTO events VALUES (57, 't_0001', 'queued', 0, x'7b7d', 1);
		PRAGMA user_version = 2;
	`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTestStore(t, path)
	old, err := s.EventsAfter(ctx, 56, 1, "t_0001")
	if err != nil || len(old) != 1 || old[0].Seq != 57 {
		t.Fatalf("migrated event = %+v, %v", old, err)
	}
	publishTestRevision(t, s, "legacy", `{"new":true}`)
	next, err := s.EventsAfter(ctx, old[0].Seq, 10, "")
	if err != nil || len(next) != 1 || next[0].Seq != 58 || next[0].TaskID != nil {
		t.Fatalf("page after migration = %+v, %v", next, err)
	}
}

func TestRecordAgentEventsFencesAndRollsBack(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	good := tasks.Event{Kind: tasks.AgentMessage, Data: []byte(`{"text":"working"}`)}
	if err := s.RecordAgentEvents(ctx, task.ID, "stale", []tasks.Event{good}); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale attempt error = %v", err)
	}
	for _, invalid := range []tasks.Event{
		{Kind: tasks.EventKind(tasks.Succeeded), Data: []byte("{}")},
		{Kind: tasks.AgentMessage, Data: []byte("{")},
		{Kind: tasks.AgentMessage, Data: make([]byte, storage.MaxAgentEventBytes+1)},
	} {
		if err := s.RecordAgentEvents(ctx, task.ID, task.AttemptID, []tasks.Event{good, invalid}); err == nil {
			t.Fatalf("batch with invalid %q accepted", invalid.Kind)
		}
	}
	events, err := s.Events(ctx, task.ID, tasks.AgentMessage)
	if err != nil || len(events) != 0 {
		t.Fatalf("partial agent write survived: %+v, %v", events, err)
	}
	assertStatus(t, s, task.ID, tasks.Running)
}

func TestFixObservationsDoNotAdvanceStep(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, task.ID, task.AttemptID, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	events := []tasks.Event{
		{Kind: tasks.CheckFailed, Step: 1, Data: []byte(`{"step":"check"}`)},
		{Kind: tasks.FixAttemptStarted, Step: 0, Data: []byte(`{"step":"implement","attempt":1}`)},
		{Kind: tasks.FixAttemptCompleted, Step: 0, Data: []byte(`{"step":"implement"}`)},
	}
	if err := s.RecordAgentEvents(ctx, task.ID, task.AttemptID, events); err != nil {
		t.Fatal(err)
	}
	stored, err := s.Get(ctx, task.ID)
	if err != nil || stored.Status != tasks.Running || stored.Step != 1 {
		t.Fatalf("task after observations = %+v, %v", stored, err)
	}
	recorded, err := s.Events(ctx, task.ID, tasks.CheckFailed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted)
	if err != nil || len(recorded) != len(events) {
		t.Fatalf("recorded observations = %+v, %v", recorded, err)
	}
	for i, event := range recorded {
		if event.Kind != events[i].Kind || event.Step != events[i].Step || string(event.Data) != string(events[i].Data) {
			t.Errorf("observation %d = %+v, want %+v", i, event, events[i])
		}
	}
}

func TestBrokerCallInFeed(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"member":"member","tool":"server.echo","result":"denied"}`)
	if err = s.RecordAgentEvents(ctx, task.ID, task.AttemptID, []tasks.Event{{Kind: tasks.BrokerCall, Data: data}}); err != nil {
		t.Fatal(err)
	}
	events, err := s.EventsAfter(ctx, 0, 100, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.Kind != tasks.BrokerCall || string(last.Data) != string(data) {
		t.Fatalf("event: %+v", last)
	}
}

func TestRecordTaskEventArtifactPruned(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "none", "{}")
	task := submitTestTask(t, s, revision)
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTaskEvent(ctx, "t_9999", tasks.Event{Kind: tasks.ArtifactPruned, Data: []byte(`{}`)}); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing task err = %v", err)
	}
	if err := s.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.AgentMessage, Data: []byte(`{}`)}); err == nil {
		t.Fatal("expected error for non-artifact_pruned kind")
	}
	payload := []byte(`{"path":"artifacts/t_0001/step.log","size":12,"sha256":"abc","reason":"older_than"}`)
	if err := s.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.ArtifactPruned, Data: payload}); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, task.ID, tasks.ArtifactPruned)
	if err != nil || len(events) != 1 || string(events[0].Data) != string(payload) {
		t.Fatalf("events = %+v, %v", events, err)
	}
}
