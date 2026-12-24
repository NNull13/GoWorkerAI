package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func newRetentionHub(t *testing.T, now time.Time) (*Hub, *sqlite.Store, string) {
	t.Helper()
	stateDir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	h := New(Deps{
		Store:    db,
		StateDir: stateDir,
		Now:      func() time.Time { return now },
	})
	return h, db, stateDir
}

func submitTaskInStatus(t *testing.T, db *sqlite.Store, status tasks.Status) tasks.Task {
	t.Helper()
	ctx := t.Context()
	rev, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	if status == tasks.Queued {
		return task
	}
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	switch status {
	case tasks.Running:
		return claimed
	case tasks.Cancelling:
		if err := db.Cancel(ctx, claimed.ID); err != nil {
			t.Fatal(err)
		}
		got, err := db.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	case tasks.AwaitingApproval:
		if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: testHash("hash-" + claimed.ID), Subject: json.RawMessage(`{"policy_revision":"rev","snapshot":"snap","evidence":[]}`), Expires: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		got, err := db.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	case tasks.Ready:
		if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: testHash("hash-" + claimed.ID), Subject: json.RawMessage(`{"policy_revision":"rev","snapshot":"snap","evidence":[]}`), Expires: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		apps, err := db.Approvals(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range apps {
			if a.TaskID == claimed.ID {
				if _, err := db.Decide(ctx, a.ID, a.Hash, tasks.Approve, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		got, err := db.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	case tasks.Paused:
		if err := db.PauseTask(ctx, claimed.ID, claimed.AttemptID, time.Now().Add(time.Hour), "sess", tasks.PauseProviderLimit); err != nil {
			t.Fatal(err)
		}
		got, err := db.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	case tasks.Succeeded, tasks.Failed, tasks.Cancelled, tasks.Interrupted:
		if err := db.Finish(ctx, claimed.ID, claimed.AttemptID, status, "done", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
		got, err := db.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	default:
		t.Fatalf("unsupported status %s", status)
		return tasks.Task{}
	}
}

func writeArtifactFile(t *testing.T, stateDir, taskID, name string, content []byte, modTime time.Time) (string, string) {
	t.Helper()
	full := filepath.Join(stateDir, "artifacts", taskID, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(full, modTime, modTime); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return full, hex.EncodeToString(sum[:])
}

func TestPruneOlderThanAndAuditEvents(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h, db, stateDir := newRetentionHub(t, now)

	done := submitTaskInStatus(t, db, tasks.Succeeded)
	failed := submitTaskInStatus(t, db, tasks.Failed)
	cancelled := submitTaskInStatus(t, db, tasks.Cancelled)

	oldLog, oldSum := writeArtifactFile(t, stateDir, done.ID, "implement.log", []byte("old-succeeded-log"), now.Add(-48*time.Hour))
	newLog, _ := writeArtifactFile(t, stateDir, done.ID, "check.log", []byte("new-log"), now.Add(-12*time.Hour))
	failDiff, failSum := writeArtifactFile(t, stateDir, failed.ID, "implement.diff", []byte("old-failed-diff"), now.Add(-30*time.Hour))
	cancelLog, _ := writeArtifactFile(t, stateDir, cancelled.ID, "step.log", []byte("recent-cancel"), now.Add(-24*time.Hour)) // exactly OlderThan: kept
	basePath, _ := writeArtifactFile(t, stateDir, done.ID, "base", []byte("deadbeef\n"), now.Add(-90*time.Hour))

	stats, err := h.StorageStats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantTotal := int64(len("old-succeeded-log") + len("new-log") + len("old-failed-diff") + len("recent-cancel"))
	if stats.FileCount != 4 || stats.TotalBytes != wantTotal || stats.EligibleBytes != wantTotal || stats.ProtectedBytes != 0 {
		t.Fatalf("stats = %+v, want count=4 total=%d", stats, wantTotal)
	}

	res, err := h.Prune(t.Context(), PruneOptions{OlderThan: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.DryRun || res.PrunedCount != 2 {
		t.Fatalf("prune result = %+v", res)
	}
	if _, err := os.Stat(oldLog); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("oldLog still exists: %v", err)
	}
	if _, err := os.Stat(failDiff); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("failDiff still exists: %v", err)
	}
	for _, kept := range []string{newLog, cancelLog, basePath} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("kept file %s missing: %v", kept, err)
		}
	}

	assertPrunedEvent(t, db, done.ID, "artifacts/"+done.ID+"/implement.log", int64(len("old-succeeded-log")), oldSum, PruneReasonOlderThan)
	assertPrunedEvent(t, db, failed.ID, "artifacts/"+failed.ID+"/implement.diff", int64(len("old-failed-diff")), failSum, PruneReasonOlderThan)
}

func TestPruneMaxBytesAndBothLimits(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h, db, stateDir := newRetentionHub(t, now)

	task := submitTaskInStatus(t, db, tasks.Succeeded)
	p1, s1 := writeArtifactFile(t, stateDir, task.ID, "a.log", bytes.Repeat([]byte("a"), 10), now.Add(-50*time.Hour))
	p2, s2 := writeArtifactFile(t, stateDir, task.ID, "b.log", bytes.Repeat([]byte("b"), 10), now.Add(-20*time.Hour))
	p3, _ := writeArtifactFile(t, stateDir, task.ID, "c.log", bytes.Repeat([]byte("c"), 10), now.Add(-10*time.Hour))
	p4, _ := writeArtifactFile(t, stateDir, task.ID, "d.log", bytes.Repeat([]byte("d"), 10), now.Add(-1*time.Hour))

	// Both limits: OlderThan=24h removes a.log (older_than), leaving 30 bytes;
	// MaxBytes=20 removes b.log (max_bytes), leaving 20 bytes (c.log and d.log).
	res, err := h.Prune(t.Context(), PruneOptions{OlderThan: 24 * time.Hour, MaxBytes: 20})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedCount != 2 || res.PrunedBytes != 20 || res.RemainingBytes != 20 {
		t.Fatalf("prune result = %+v", res)
	}
	if res.Pruned[0].Reason != PruneReasonOlderThan || res.Pruned[0].SHA256 != s1 {
		t.Errorf("first pruned = %+v", res.Pruned[0])
	}
	if res.Pruned[1].Reason != PruneReasonMaxBytes || res.Pruned[1].SHA256 != s2 {
		t.Errorf("second pruned = %+v", res.Pruned[1])
	}
	for _, removed := range []string{p1, p2} {
		if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s should be removed: %v", removed, err)
		}
	}
	for _, kept := range []string{p3, p4} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s should be kept: %v", kept, err)
		}
	}
	assertPrunedEvent(t, db, task.ID, "artifacts/"+task.ID+"/a.log", 10, s1, PruneReasonOlderThan)
	assertPrunedEvent(t, db, task.ID, "artifacts/"+task.ID+"/b.log", 10, s2, PruneReasonMaxBytes)

	// MaxBytes alone removes c.log (oldest remaining) to fit under 10 bytes.
	res2, err := h.Prune(t.Context(), PruneOptions{MaxBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res2.PrunedCount != 1 || res2.RemainingBytes != 10 || res2.Pruned[0].Reason != PruneReasonMaxBytes {
		t.Fatalf("max_bytes only result = %+v", res2)
	}
}

func TestPruneDryRunLeavesFilesAndEventsUntouched(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h, db, stateDir := newRetentionHub(t, now)

	task := submitTaskInStatus(t, db, tasks.Succeeded)
	p, sum := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("dry-run-data"), now.Add(-100*time.Hour))

	res, err := h.Prune(t.Context(), PruneOptions{OlderThan: time.Hour, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.PrunedCount != 1 || res.PrunedBytes != int64(len("dry-run-data")) || res.RemainingBytes != 0 {
		t.Fatalf("dry-run result = %+v", res)
	}
	if res.Pruned[0].SHA256 != sum || res.Pruned[0].Reason != PruneReasonOlderThan {
		t.Errorf("dry-run entry = %+v", res.Pruned[0])
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("dry-run deleted file: %v", err)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.ArtifactPruned)
	if err != nil || len(events) != 0 {
		t.Fatalf("dry-run wrote events: %+v, %v", events, err)
	}
}

func TestPruneProtectsAllNonPrunableStatesAndUnknownDirs(t *testing.T) {
	protected := []tasks.Status{
		tasks.Queued,
		tasks.Running,
		tasks.Cancelling,
		tasks.AwaitingApproval,
		tasks.Ready,
		tasks.Paused,
		tasks.Interrupted,
	}
	for _, status := range protected {
		t.Run(string(status), func(t *testing.T) {
			now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			h, db, stateDir := newRetentionHub(t, now)

			task := submitTaskInStatus(t, db, status)
			p, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("protected"), now.Add(-1000*time.Hour))
			unknownPath, _ := writeArtifactFile(t, stateDir, "t_9999", "orphan.log", []byte("orphan"), now.Add(-1000*time.Hour))

			stats, err := h.StorageStats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			wantProtected := int64(len("protected") + len("orphan"))
			if stats.ProtectedBytes != wantProtected || stats.EligibleBytes != 0 {
				t.Fatalf("stats for %s = %+v", status, stats)
			}

			res, err := h.Prune(t.Context(), PruneOptions{OlderThan: time.Second, MaxBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			if res.PrunedCount != 0 || res.RemainingBytes != wantProtected {
				t.Fatalf("prune touched protected %s: %+v", status, res)
			}
			for _, kept := range []string{p, unknownPath} {
				if _, err := os.Stat(kept); err != nil {
					t.Errorf("protected file %s removed: %v", kept, err)
				}
			}
		})
	}
}

func TestPrunePreservesTaskAndApprovalDigests(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h, db, stateDir := newRetentionHub(t, now)

	// Create a task that passes through approval and then finishes as succeeded.
	ctx := t.Context()
	rev, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	subject := json.RawMessage(`{"policy_revision":"pol-1","snapshot":"snap-1","evidence":[{"step":"implement"}]}`)
	if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: testHash("digest-abc"), Subject: subject, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	apps, err := db.Approvals(ctx)
	if err != nil || len(apps) != 1 {
		t.Fatalf("approvals = %+v, %v", apps, err)
	}
	beforeApproval := apps[0]
	if _, err := db.Decide(ctx, beforeApproval.ID, beforeApproval.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	resumed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, resumed.ID, resumed.AttemptID, tasks.Succeeded, "", tasks.Delivery{Branch: "goworker/" + submitted.ID, Commit: "abc1234"}); err != nil {
		t.Fatal(err)
	}
	beforeTask, err := db.Get(ctx, submitted.ID)
	if err != nil {
		t.Fatal(err)
	}

	writeArtifactFile(t, stateDir, submitted.ID, "implement.log", []byte("log-body"), now.Add(-100*time.Hour))
	writeArtifactFile(t, stateDir, submitted.ID, "implement.diff", []byte("diff-body"), now.Add(-100*time.Hour))

	res, err := h.Prune(ctx, PruneOptions{OlderThan: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedCount != 2 {
		t.Fatalf("pruned = %+v", res)
	}

	afterTask, err := db.Get(ctx, submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterTask.Status != beforeTask.Status || afterTask.Revision != beforeTask.Revision ||
		afterTask.Delivery == nil || *afterTask.Delivery != *beforeTask.Delivery {
		t.Fatalf("task changed after prune: before=%+v after=%+v", beforeTask, afterTask)
	}
	afterApproval, err := db.Approval(ctx, beforeApproval.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterApproval.Hash != beforeApproval.Hash || string(afterApproval.Subject) != string(beforeApproval.Subject) {
		t.Fatalf("approval changed after prune: before=%+v after=%+v", beforeApproval, afterApproval)
	}
}

func TestPruneValidationAndEmptyDir(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h, _, _ := newRetentionHub(t, now)

	stats, err := h.StorageStats(t.Context())
	if err != nil || stats.FileCount != 0 || stats.TotalBytes != 0 {
		t.Fatalf("empty stats = %+v, %v", stats, err)
	}
	if _, err := h.Prune(t.Context(), PruneOptions{OlderThan: -time.Second}); err == nil {
		t.Error("expected error for negative OlderThan")
	}
	if _, err := h.Prune(t.Context(), PruneOptions{MaxBytes: -1}); err == nil {
		t.Error("expected error for negative MaxBytes")
	}
}

func assertPrunedEvent(t *testing.T, db *sqlite.Store, taskID, wantPath string, wantSize int64, wantSHA, wantReason string) {
	t.Helper()
	events, err := db.Events(t.Context(), taskID, tasks.ArtifactPruned)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		var data artifactPrunedData
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.Path == wantPath {
			if data.Size != wantSize || data.SHA256 != wantSHA || data.Reason != wantReason {
				t.Errorf("artifact_pruned data = %+v, want size=%d sha=%s reason=%s", data, wantSize, wantSHA, wantReason)
			}
			return
		}
	}
	t.Errorf("missing artifact_pruned event for %s on task %s (got %d events)", wantPath, taskID, len(events))
}

func TestRemoveArtifactRecordsAfterRemovalAndMissingFile(t *testing.T) {
	now := time.Now()
	h, db, dir := newRetentionHub(t, now)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, digest := writeArtifactFile(t, dir, task.ID, "gone.log", []byte("content"), now)
	file := artifactFile{taskID: task.ID, absPath: path, relPath: "artifacts/" + task.ID + "/gone.log", size: 7}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := h.removeArtifact(t.Context(), file, digest, PruneReasonOlderThan); err != nil {
		t.Fatal(err)
	}
	assertPrunedEvent(t, db, task.ID, file.relPath, 7, digest, PruneReasonOlderThan)
}

type removalCheckingStore struct {
	storage.Store
	path       string
	sawMissing bool
}

func (s *removalCheckingStore) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	_, err := os.Stat(s.path)
	s.sawMissing = errors.Is(err, os.ErrNotExist)
	return s.Store.RecordTaskEvent(ctx, id, event)
}

func TestRemoveArtifactDeletesBeforeRecording(t *testing.T) {
	now := time.Now()
	h, db, dir := newRetentionHub(t, now)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, digest := writeArtifactFile(t, dir, task.ID, "order.log", []byte("data"), now)
	check := &removalCheckingStore{Store: db, path: path}
	h.db = check
	if err := h.removeArtifact(t.Context(), artifactFile{taskID: task.ID, absPath: path, relPath: "order.log", size: 4}, digest, PruneReasonMaxBytes); err != nil {
		t.Fatal(err)
	}
	if !check.sawMissing {
		t.Fatal("event was recorded before removal")
	}
}

func TestHubClockControlsApprovalExpiry(t *testing.T) {
	now := time.Unix(100, 0)
	h, db, _ := newRetentionHub(t, now)
	task := submitTaskInStatus(t, db, tasks.Running)
	if err := db.PauseApproval(t.Context(), task.ID, task.AttemptID, storage.Gate{Hash: testHash("h"), Subject: []byte(`{}`), Expires: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	approvals, err := db.Approvals(t.Context())
	if err != nil || len(approvals) != 1 {
		t.Fatalf("approvals: %v, %v", approvals, err)
	}
	if _, err := db.Decide(t.Context(), approvals[0].ID, testHash("h"), tasks.Reject, ""); err != nil {
		t.Fatalf("decision under hub clock: %v", err)
	}
	task = submitTaskInStatus(t, db, tasks.Running)
	if err := db.PauseApproval(t.Context(), task.ID, task.AttemptID, storage.Gate{Hash: testHash("h"), Subject: []byte(`{}`), Expires: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := db.Expire(t.Context(), h.now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	approvals, err = db.Approvals(t.Context())
	if err != nil || len(approvals) != 0 {
		t.Fatalf("expired approvals: %v, %v", approvals, err)
	}
}

func TestPruneDeletesEphemeralEventsAndReportsCount(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	h := New(Deps{
		Store:    db,
		StateDir: stateDir,
		Now:      func() time.Time { return now },
	})

	// Create a terminal task with 2 old ephemeral events.
	taskTime := now.Add(-48 * time.Hour)
	now = taskTime
	rev, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RecordAgentEvents(ctx, claimed.ID, claimed.AttemptID, []tasks.Event{
		{Kind: tasks.AgentMessage, Data: json.RawMessage(`{"text":"a"}`)},
		{Kind: tasks.AgentToolCall, Data: json.RawMessage(`{"tool":"b"}`)},
		{Kind: tasks.AgentNote, Data: json.RawMessage(`{"text":"keep"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}

	now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	dry, err := h.Prune(ctx, PruneOptions{OlderThan: 24 * time.Hour, DryRun: true})
	if err != nil || dry.EventsDeleted != 2 || !dry.DryRun {
		t.Fatalf("dry prune = %+v, %v", dry, err)
	}
	res, err := h.Prune(ctx, PruneOptions{OlderThan: 24 * time.Hour})
	if err != nil || res.EventsDeleted != 2 || res.DryRun {
		t.Fatalf("prune = %+v, %v", res, err)
	}
	remaining, err := db.Events(ctx, submitted.ID, tasks.AgentMessage, tasks.AgentToolCall)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("remaining ephemeral = %+v, %v", remaining, err)
	}
	notes, err := db.Events(ctx, submitted.ID, tasks.AgentNote)
	if err != nil || len(notes) != 1 {
		t.Fatalf("milestone note = %+v, %v", notes, err)
	}
}

func TestPruneArtifactContents(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
	}{
		{"empty file", nil},
		{"invalid UTF-8", []byte{0xff, 0xfe, 'a', 0xc3, 0x28, 0x00}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			h, db, stateDir := newRetentionHub(t, now)
			task := submitTaskInStatus(t, db, tasks.Failed)
			path, digest := writeArtifactFile(t, stateDir, task.ID, "step.log", tt.content, now.Add(-48*time.Hour))
			result, err := h.Prune(t.Context(), PruneOptions{OlderThan: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			if exists(path) || result.PrunedCount != 1 || result.PrunedBytes != int64(len(tt.content)) {
				t.Fatalf("file kept %t, result %+v", exists(path), result)
			}
			assertPrunedEvent(t, db, task.ID, "artifacts/"+task.ID+"/step.log", int64(len(tt.content)), digest, PruneReasonOlderThan)
		})
	}
}

func TestPruneKeepsFileItCannotRemove(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	h, db, stateDir := newRetentionHub(t, now)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("data"), now.Add(-48*time.Hour))
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600); err == nil {
		t.Skip("directory permissions are not enforced")
	}
	if _, err := h.Prune(t.Context(), PruneOptions{OlderThan: time.Hour}); err == nil {
		t.Fatal("prune hid a failed removal")
	}
	if !exists(path) {
		t.Fatal("file was lost")
	}
	events, err := db.Events(t.Context(), task.ID, tasks.ArtifactPruned)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("audit says %d files were pruned, none was", len(events))
	}
}
