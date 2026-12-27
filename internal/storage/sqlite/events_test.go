package sqlite

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestFeedResumesAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s := openTestStore(t, path)
	revision := publishTestRevision(t, s, "{}")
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

func TestRecordAgentEventsFencesAndRollsBack(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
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
	revision := publishTestRevision(t, s, "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: []byte(`{}`)}); err != nil {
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

func TestMemberObservationsAreMilestones(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
	submitTestTask(t, s, revision)
	task, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events := []tasks.Event{
		{Kind: tasks.MemberQueued, Data: []byte(`{"role":"implementer","position":1}`)},
		{Kind: tasks.MemberAssigned, Data: []byte(`{"member":"ada","profile":"impl","provider":"fake","waited_ms":12}`)},
	}
	if err := s.RecordAgentEvents(ctx, task.ID, task.AttemptID, events); err != nil {
		t.Fatal(err)
	}
	var ephemeral int
	if err := s.readDB.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE kind IN ('member_queued', 'member_assigned') AND ephemeral = 1`).Scan(&ephemeral); err != nil || ephemeral != 0 {
		t.Fatalf("ephemeral member events = %d, %v", ephemeral, err)
	}
	recorded, err := s.Events(ctx, task.ID, tasks.MemberQueued, tasks.MemberAssigned)
	if err != nil || len(recorded) != 2 || string(recorded[1].Data) != string(events[1].Data) {
		t.Fatalf("recorded = %+v, %v", recorded, err)
	}
	if err := s.RecordAgentEvents(ctx, task.ID, "at_9999", events[:1]); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("stale attempt err = %v", err)
	}
}

func TestBrokerCallInFeed(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, ":memory:")
	revision := publishTestRevision(t, s, "{}")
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
	revision := publishTestRevision(t, s, "{}")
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
	partial := []byte(`{"path":"artifacts/t_0001/partial-work.diff"}`)
	if err := s.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.PartialWorkSaved, Data: partial}); err != nil {
		t.Fatal(err)
	}
	saved, err := s.Events(ctx, task.ID, tasks.PartialWorkSaved)
	if err != nil || len(saved) != 1 || string(saved[0].Data) != string(partial) {
		t.Fatalf("partial work events = %+v, %v", saved, err)
	}
	events, err := s.Events(ctx, task.ID, tasks.ArtifactPruned)
	if err != nil || len(events) != 1 || string(events[0].Data) != string(payload) {
		t.Fatalf("events = %+v, %v", events, err)
	}
}

func TestPruneEventsRetentionAndSummary(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s, err := Open(filepath.Join(t.TempDir(), "state.sqlite"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	revision := publishTestRevision(t, s, "{}")

	// Terminal task with old ephemeral events and a milestone event.
	oldTask := submitTestTask(t, s, revision)
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(-48 * time.Hour)
	s.now = func() time.Time { return now }
	if err := s.RecordAgentEvents(ctx, claimed.ID, claimed.AttemptID, []tasks.Event{
		{Kind: tasks.AgentMessage, Data: []byte(`{"text":"old-1"}`)},
		{Kind: tasks.AgentToolCall, Data: []byte(`{"tool":"read"}`)},
		{Kind: tasks.AgentNote, Data: []byte(`{"text":"milestone"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}

	// Second terminal task with recent ephemeral events (kept under older_than, pruned under max_bytes).
	now = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	recentTask := submitTestTask(t, s, revision)
	claimedRecent, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordAgentEvents(ctx, claimedRecent.ID, claimedRecent.AttemptID, []tasks.Event{
		{Kind: tasks.AgentMessage, Data: []byte(`{"text":"recent-1"}`)},
		{Kind: tasks.AgentMessage, Data: []byte(`{"text":"recent-2"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, claimedRecent.ID, claimedRecent.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}

	// Interrupted task (protected) with old ephemeral event.
	now = time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	interrupted := submitTestTask(t, s, revision)
	claimedInt, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordAgentEvents(ctx, claimedInt.ID, claimedInt.AttemptID, []tasks.Event{
		{Kind: tasks.AgentMessage, Data: []byte(`{"text":"protected"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, claimedInt.ID, claimedInt.AttemptID, tasks.Interrupted, "lost", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}

	now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Validation errors.
	if _, err := s.PruneEvents(ctx, storage.EventPruneOptions{OlderThan: -time.Second}); err == nil {
		t.Error("expected error for negative OlderThan")
	}
	if _, err := s.PruneEvents(ctx, storage.EventPruneOptions{MaxBytes: -1}); err == nil {
		t.Error("expected error for negative MaxBytes")
	}

	// Zero limits delete nothing.
	if n, err := s.PruneEvents(ctx, storage.EventPruneOptions{}); err != nil || n != 0 {
		t.Fatalf("zero limits = %d, %v", n, err)
	}

	// Dry run reports count without deleting or recording a summary event.
	dryCount, err := s.PruneEvents(ctx, storage.EventPruneOptions{OlderThan: 24 * time.Hour, DryRun: true})
	if err != nil || dryCount != 2 {
		t.Fatalf("dry run count = %d, %v; want 2", dryCount, err)
	}
	if evs, err := s.Events(ctx, oldTask.ID, tasks.AgentMessage, tasks.AgentToolCall); err != nil || len(evs) != 2 {
		t.Fatalf("dry run deleted events: %+v, %v", evs, err)
	}

	// Real prune deletes the 2 old ephemeral rows and records exactly 1 summary milestone event.
	deleted, err := s.PruneEvents(ctx, storage.EventPruneOptions{OlderThan: 24 * time.Hour})
	if err != nil || deleted != 2 {
		t.Fatalf("older_than deleted = %d, %v; want 2", deleted, err)
	}
	if evs, err := s.Events(ctx, oldTask.ID, tasks.AgentMessage, tasks.AgentToolCall); err != nil || len(evs) != 0 {
		t.Fatalf("old ephemeral events remained: %+v, %v", evs, err)
	}
	// Milestone event and interrupted task's ephemeral event are kept.
	if evs, err := s.Events(ctx, oldTask.ID, tasks.AgentNote); err != nil || len(evs) != 1 {
		t.Fatalf("milestone event lost: %+v, %v", evs, err)
	}
	if evs, err := s.Events(ctx, interrupted.ID, tasks.AgentMessage); err != nil || len(evs) != 1 {
		t.Fatalf("interrupted ephemeral event lost: %+v, %v", evs, err)
	}
	if evs, err := s.Events(ctx, recentTask.ID, tasks.AgentMessage); err != nil || len(evs) != 2 {
		t.Fatalf("recent ephemeral events unexpectedly removed: %+v, %v", evs, err)
	}

	// Verify exactly one summary milestone event with task_id == nil.
	feed, err := s.EventsAfter(ctx, 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	var summaries []storage.FeedEvent
	for _, ev := range feed {
		if ev.Kind == tasks.ArtifactPruned {
			summaries = append(summaries, ev)
		}
	}
	if len(summaries) != 1 || summaries[0].TaskID != nil {
		t.Fatalf("summaries = %+v, want 1 hub-level artifact_pruned", summaries)
	}
	var data eventsPrunedData
	if err := json.Unmarshal(summaries[0].Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Scope != "events" || data.EventsDeleted != 2 || data.Reason != "older_than" {
		t.Fatalf("summary data = %+v", data)
	}

	// Budget prune deletes recent events while protecting the interrupted task's row (20 bytes).
	// Total remaining ephemeral bytes = 20 (protected) + 21 (recent-1) + 21 (recent-2) = 62.
	// With MaxBytes=41, only recent-1 is deleted so remaining is 41.
	budgetDeleted, err := s.PruneEvents(ctx, storage.EventPruneOptions{MaxBytes: 41})
	if err != nil || budgetDeleted != 1 {
		t.Fatalf("max_bytes deleted = %d, %v; want 1", budgetDeleted, err)
	}
	if evs, err := s.Events(ctx, recentTask.ID, tasks.AgentMessage); err != nil || len(evs) != 1 {
		t.Fatalf("recent events after budget prune = %+v, %v", evs, err)
	}
	if evs, err := s.Events(ctx, interrupted.ID, tasks.AgentMessage); err != nil || len(evs) != 1 {
		t.Fatalf("interrupted event after budget prune = %+v, %v", evs, err)
	}
}
