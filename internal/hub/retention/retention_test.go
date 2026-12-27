package retention

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// signature is a well-formed request signature.
const signature = "0000000000000000000000000000000000000000000000000000000000000000"

// hash returns a well-formed subject hash.
func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func newPruner(t *testing.T, now time.Time) (*Pruner, *sqlite.Store, string) {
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
	return &Pruner{Files: statedir.New(stateDir, ""), Store: db, Now: func() time.Time { return now }}, db, stateDir
}

func submitTaskInStatus(t *testing.T, db *sqlite.Store, status tasks.Status) tasks.Task {
	t.Helper()
	ctx := t.Context()
	rev, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: signature})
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
		if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: hash("hash-" + claimed.ID), Subject: json.RawMessage(`{"policy_revision":"rev","snapshot":"snap","evidence":[]}`), Expires: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		got, err := db.Get(ctx, claimed.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	case tasks.Ready:
		if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: hash("hash-" + claimed.ID), Subject: json.RawMessage(`{"policy_revision":"rev","snapshot":"snap","evidence":[]}`), Expires: time.Now().Add(time.Hour)}); err != nil {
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
	p, db, stateDir := newPruner(t, now)

	done := submitTaskInStatus(t, db, tasks.Succeeded)
	failed := submitTaskInStatus(t, db, tasks.Failed)
	cancelled := submitTaskInStatus(t, db, tasks.Cancelled)

	oldLog, oldSum := writeArtifactFile(t, stateDir, done.ID, "implement.log", []byte("old-succeeded-log"), now.Add(-48*time.Hour))
	newLog, _ := writeArtifactFile(t, stateDir, done.ID, "check.log", []byte("new-log"), now.Add(-12*time.Hour))
	failDiff, failSum := writeArtifactFile(t, stateDir, failed.ID, "implement.diff", []byte("old-failed-diff"), now.Add(-30*time.Hour))
	cancelLog, _ := writeArtifactFile(t, stateDir, cancelled.ID, "step.log", []byte("recent-cancel"), now.Add(-24*time.Hour)) // exactly OlderThan: kept
	basePath, _ := writeArtifactFile(t, stateDir, done.ID, "base", []byte("deadbeef\n"), now.Add(-90*time.Hour))

	stats, err := p.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantTotal := int64(len("old-succeeded-log") + len("new-log") + len("old-failed-diff") + len("recent-cancel"))
	if stats.FileCount != 4 || stats.TotalBytes != wantTotal || stats.EligibleBytes != wantTotal || stats.ProtectedBytes != 0 {
		t.Fatalf("stats = %+v, want count=4 total=%d", stats, wantTotal)
	}

	res, err := p.Prune(t.Context(), Options{OlderThan: 24 * time.Hour})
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

	assertPrunedEvent(t, db, done.ID, "artifacts/"+done.ID+"/implement.log", int64(len("old-succeeded-log")), oldSum, ReasonOlderThan)
	assertPrunedEvent(t, db, failed.ID, "artifacts/"+failed.ID+"/implement.diff", int64(len("old-failed-diff")), failSum, ReasonOlderThan)
}

func TestPruneMaxBytesAndBothLimits(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	p, db, stateDir := newPruner(t, now)

	task := submitTaskInStatus(t, db, tasks.Succeeded)
	p1, s1 := writeArtifactFile(t, stateDir, task.ID, "a.log", bytes.Repeat([]byte("a"), 10), now.Add(-50*time.Hour))
	p2, s2 := writeArtifactFile(t, stateDir, task.ID, "b.log", bytes.Repeat([]byte("b"), 10), now.Add(-20*time.Hour))
	p3, _ := writeArtifactFile(t, stateDir, task.ID, "c.log", bytes.Repeat([]byte("c"), 10), now.Add(-10*time.Hour))
	p4, _ := writeArtifactFile(t, stateDir, task.ID, "d.log", bytes.Repeat([]byte("d"), 10), now.Add(-1*time.Hour))

	// Both limits: OlderThan=24h removes a.log (older_than), leaving 30 bytes;
	// MaxBytes=20 removes b.log (max_bytes), leaving 20 bytes (c.log and d.log).
	res, err := p.Prune(t.Context(), Options{OlderThan: 24 * time.Hour, MaxBytes: 20})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedCount != 2 || res.PrunedBytes != 20 || res.RemainingBytes != 20 {
		t.Fatalf("prune result = %+v", res)
	}
	if res.Pruned[0].Reason != ReasonOlderThan || res.Pruned[0].SHA256 != s1 {
		t.Errorf("first pruned = %+v", res.Pruned[0])
	}
	if res.Pruned[1].Reason != ReasonMaxBytes || res.Pruned[1].SHA256 != s2 {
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
	assertPrunedEvent(t, db, task.ID, "artifacts/"+task.ID+"/a.log", 10, s1, ReasonOlderThan)
	assertPrunedEvent(t, db, task.ID, "artifacts/"+task.ID+"/b.log", 10, s2, ReasonMaxBytes)

	// MaxBytes alone removes c.log (oldest remaining) to fit under 10 bytes.
	res2, err := p.Prune(t.Context(), Options{MaxBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res2.PrunedCount != 1 || res2.RemainingBytes != 10 || res2.Pruned[0].Reason != ReasonMaxBytes {
		t.Fatalf("max_bytes only result = %+v", res2)
	}
}

func TestPruneDryRunLeavesFilesAndEventsUntouched(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	p, db, stateDir := newPruner(t, now)

	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, sum := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("dry-run-data"), now.Add(-100*time.Hour))

	res, err := p.Prune(t.Context(), Options{OlderThan: time.Hour, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.PrunedCount != 1 || res.PrunedBytes != int64(len("dry-run-data")) || res.RemainingBytes != 0 {
		t.Fatalf("dry-run result = %+v", res)
	}
	if res.Pruned[0].SHA256 != sum || res.Pruned[0].Reason != ReasonOlderThan {
		t.Errorf("dry-run entry = %+v", res.Pruned[0])
	}
	if _, err := os.Stat(path); err != nil {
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
			p, db, stateDir := newPruner(t, now)

			task := submitTaskInStatus(t, db, status)
			path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("protected"), now.Add(-1000*time.Hour))
			unknownPath, _ := writeArtifactFile(t, stateDir, "t_9999", "orphan.log", []byte("orphan"), now.Add(-1000*time.Hour))

			stats, err := p.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			wantProtected := int64(len("protected") + len("orphan"))
			if stats.ProtectedBytes != wantProtected || stats.EligibleBytes != 0 {
				t.Fatalf("stats for %s = %+v", status, stats)
			}

			res, err := p.Prune(t.Context(), Options{OlderThan: time.Second, MaxBytes: 1})
			if err != nil {
				t.Fatal(err)
			}
			if res.PrunedCount != 0 || res.RemainingBytes != wantProtected {
				t.Fatalf("prune touched protected %s: %+v", status, res)
			}
			for _, kept := range []string{path, unknownPath} {
				if _, err := os.Stat(kept); err != nil {
					t.Errorf("protected file %s removed: %v", kept, err)
				}
			}
		})
	}
}

func TestPrunePreservesTaskAndApprovalDigests(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	p, db, stateDir := newPruner(t, now)

	// Create a task that passes through approval and then finishes as succeeded.
	ctx := t.Context()
	rev, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: signature})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	subject := json.RawMessage(`{"policy_revision":"pol-1","snapshot":"snap-1","evidence":[{"step":"implement"}]}`)
	if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: hash("digest-abc"), Subject: subject, Expires: time.Now().Add(time.Hour)}); err != nil {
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

	res, err := p.Prune(ctx, Options{OlderThan: time.Hour})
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
	p, _, _ := newPruner(t, now)

	stats, err := p.Stats(t.Context())
	if err != nil || stats.FileCount != 0 || stats.TotalBytes != 0 {
		t.Fatalf("empty stats = %+v, %v", stats, err)
	}
	if err := (Options{OlderThan: -time.Second}).Validate(); err == nil {
		t.Error("expected error for negative OlderThan")
	}
	if err := (Options{MaxBytes: -1}).Validate(); err == nil {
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
		var data prunedData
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
	p, db, dir := newPruner(t, now)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, digest := writeArtifactFile(t, dir, task.ID, "gone.log", []byte("content"), now)
	file := artifactFile{taskID: task.ID, absPath: path, relPath: "artifacts/" + task.ID + "/gone.log", size: 7}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := p.removeArtifact(t.Context(), file, digest, ReasonOlderThan); err != nil {
		t.Fatal(err)
	}
	assertPrunedEvent(t, db, task.ID, file.relPath, 7, digest, ReasonOlderThan)
}

type removalCheckingStore struct {
	Store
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
	p, db, dir := newPruner(t, now)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, digest := writeArtifactFile(t, dir, task.ID, "order.log", []byte("data"), now)
	check := &removalCheckingStore{Store: db, path: path}
	p.Store = check
	if err := p.removeArtifact(t.Context(), artifactFile{taskID: task.ID, absPath: path, relPath: "order.log", size: 4}, digest, ReasonMaxBytes); err != nil {
		t.Fatal(err)
	}
	if !check.sawMissing {
		t.Fatal("event was recorded before removal")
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
	p := &Pruner{Files: statedir.New(stateDir, ""), Store: db, Now: func() time.Time { return now }}

	// Create a terminal task with 2 old ephemeral events.
	taskTime := now.Add(-48 * time.Hour)
	now = taskTime
	rev, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	submitted, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: signature})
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
	dry, err := p.Prune(ctx, Options{OlderThan: 24 * time.Hour, DryRun: true})
	if err != nil || dry.EventsDeleted != 2 || !dry.DryRun {
		t.Fatalf("dry prune = %+v, %v", dry, err)
	}
	res, err := p.Prune(ctx, Options{OlderThan: 24 * time.Hour})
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
			p, db, stateDir := newPruner(t, now)
			task := submitTaskInStatus(t, db, tasks.Failed)
			path, digest := writeArtifactFile(t, stateDir, task.ID, "step.log", tt.content, now.Add(-48*time.Hour))
			result, err := p.Prune(t.Context(), Options{OlderThan: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			if exists(path) || result.PrunedCount != 1 || result.PrunedBytes != int64(len(tt.content)) {
				t.Fatalf("file kept %t, result %+v", exists(path), result)
			}
			assertPrunedEvent(t, db, task.ID, "artifacts/"+task.ID+"/step.log", int64(len(tt.content)), digest, ReasonOlderThan)
		})
	}
}

func TestPruneKeepsFileItCannotRemove(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	p, db, stateDir := newPruner(t, now)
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
	if _, err := p.Prune(t.Context(), Options{OlderThan: time.Hour}); err == nil {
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

const autoPruneConfig = `{"apiVersion":"goworker/v1",%s
	"projects":{"sandbox":{"root":"/sandbox"}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["sandbox"],"steps":[{"id":"implement","type":"agent","profile":"agent"}]}}}`

// newAutoPruner returns a pruner on a fake clock whose active revision holds the
// given manifest fragment, such as `"retention":{"max_age":"1h"},`.
func newAutoPruner(t *testing.T, clock *fakeClock, fragment string) (*Pruner, *sqlite.Store, string) {
	t.Helper()
	stateDir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cat, snapshot, err := manifest.ParseSnapshot([]byte(strings.Replace(autoPruneConfig, "%s", fragment, 1)), manifest.Adapters{{Name: "fake"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Publish(t.Context(), "none", snapshot, storage.DispatchLimits{MaxSlots: 1}); err != nil {
		t.Fatal(err)
	}
	limits := func(context.Context) (workflows.Retention, error) { return cat.Retention, nil }
	return &Pruner{Files: statedir.New(stateDir, ""), Store: db, Now: clock.Now, Limits: limits}, db, stateDir
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &buf
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestAutoRunsAfterStartAndEveryDay(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	artifact := func(name string) string { return filepath.Join(stateDir, "artifacts", task.ID, name) }
	old := func(name string) {
		writeArtifactFile(t, stateDir, task.ID, name, []byte("data"), clock.Now().Add(-2*time.Hour))
	}
	old("first.log")
	first, second := artifact("first.log"), artifact("second.log")
	logs := captureLog(t)

	steps := []struct {
		name    string
		advance time.Duration
		before  func()
		gone    []string
		kept    []string
		logged  int
	}{
		{name: "first call only schedules", kept: []string{first}},
		{name: "just before the delay", advance: firstDelay - time.Second, kept: []string{first}},
		{name: "after the delay", advance: time.Second, gone: []string{first}, logged: 1},
		{name: "nothing is due again", advance: interval - time.Second, before: func() { old("second.log") }, kept: []string{second}, logged: 1},
		{name: "a day after the run", advance: time.Second, gone: []string{second}, logged: 2},
		{name: "nothing left to remove", advance: interval, logged: 2},
	}
	for _, tt := range steps {
		t.Run(tt.name, func(t *testing.T) {
			clock.Advance(tt.advance)
			if tt.before != nil {
				tt.before()
			}
			p.auto(t.Context())
			for _, file := range tt.gone {
				if exists(file) {
					t.Errorf("%s still exists", filepath.Base(file))
				}
			}
			for _, file := range tt.kept {
				if !exists(file) {
					t.Errorf("%s was removed", filepath.Base(file))
				}
			}
			if got := strings.Count(logs.String(), "\n"); got != tt.logged {
				t.Errorf("log lines = %d, want %d: %q", got, tt.logged, logs.String())
			}
		})
	}
}

func TestAutoRetentionLimits(t *testing.T) {
	tests := []struct {
		name     string
		fragment string
		age      time.Duration
		want     bool // the artifact is removed
	}{
		{"default age removes old data", "", 31 * 24 * time.Hour, true},
		{"default age keeps recent data", "", 29 * 24 * time.Hour, false},
		{"configured age", `"retention":{"max_age":"1h"},`, 2 * time.Hour, true},
		{"age zero leaves the default budget", `"retention":{"max_age":"0s"},`, 400 * 24 * time.Hour, false},
		{"byte budget alone", `"retention":{"max_age":"0s","max_bytes":1},`, time.Hour, true},
		{"both zero never prunes", `"retention":{"max_age":"0s","max_bytes":0},`, 400 * 24 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
			p, db, stateDir := newAutoPruner(t, clock, tt.fragment)
			task := submitTaskInStatus(t, db, tasks.Failed)
			path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("data"), clock.Now().Add(-tt.age))
			p.auto(t.Context())
			clock.Advance(firstDelay)
			p.auto(t.Context())
			if got := !exists(path); got != tt.want {
				t.Fatalf("removed = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestAutoKeepsProtectedData(t *testing.T) {
	protected := []tasks.Status{tasks.Queued, tasks.Running, tasks.Cancelling, tasks.AwaitingApproval, tasks.Ready, tasks.Paused, tasks.Interrupted}
	for _, status := range protected {
		t.Run(string(status), func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
			p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h","max_bytes":1},`)
			task := submitTaskInStatus(t, db, status)
			path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("protected"), clock.Now().Add(-1000*time.Hour))
			orphan, _ := writeArtifactFile(t, stateDir, "t_9999", "orphan.log", []byte("orphan"), clock.Now().Add(-1000*time.Hour))
			logs := captureLog(t)
			p.auto(t.Context())
			clock.Advance(firstDelay)
			p.auto(t.Context())
			if !exists(path) || !exists(orphan) || logs.Len() != 0 {
				t.Fatalf("protected data touched: task file %t, orphan %t, log %q", exists(path), exists(orphan), logs)
			}
		})
	}
}

func TestAutoKeepsPartialWorkOfFailedTasks(t *testing.T) {
	tests := []struct {
		name   string
		manual bool
		want   bool // the partial work is removed
	}{
		{"automatic run", false, false},
		{"manual prune", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
			p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
			task := submitTaskInStatus(t, db, tasks.Failed)
			age := clock.Now().Add(-100 * time.Hour)
			partial, _ := writeArtifactFile(t, stateDir, task.ID, statedir.PartialWork, []byte("diff"), age)
			stepLog, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("log"), age)
			if tt.manual {
				if _, err := p.Prune(t.Context(), Options{OlderThan: time.Hour}); err != nil {
					t.Fatal(err)
				}
			} else {
				p.auto(t.Context())
				clock.Advance(firstDelay)
				p.auto(t.Context())
			}
			if got := !exists(partial); got != tt.want {
				t.Errorf("partial work removed = %t, want %t", got, tt.want)
			}
			if exists(stepLog) {
				t.Error("step log was kept")
			}
		})
	}
}

// blockingStore holds the first read of task statuses, which every prune
// makes under the prune lock, until release closes. entered holds one signal, so
// a read that comes before the test listens is not missed.
type blockingStore struct {
	Store
	entered chan struct{}
	release chan struct{}
}

func (s *blockingStore) TaskStatuses(ctx context.Context) (map[string]tasks.Status, error) {
	select {
	case s.entered <- struct{}{}:
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	default:
	}
	return s.Store.TaskStatuses(ctx)
}

func TestAutoWaitsForManualPrune(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	path, _ := writeArtifactFile(t, stateDir, task.ID, "step.log", []byte("data"), clock.Now().Add(-2*time.Hour))
	store := &blockingStore{Store: p.Store, entered: make(chan struct{}, 1), release: make(chan struct{})}
	p.Store = store

	p.auto(t.Context())
	clock.Advance(firstDelay)
	manual := make(chan error, 1)
	go func() {
		_, err := p.Prune(t.Context(), Options{DryRun: true})
		manual <- err
	}()
	<-store.entered
	p.auto(t.Context())
	if !exists(path) {
		t.Fatal("automatic prune ran during a manual prune")
	}
	close(store.release)
	if err := <-manual; err != nil {
		t.Fatal(err)
	}
	// The skipped pass is still due, so the next call runs it.
	p.auto(t.Context())
	if exists(path) {
		t.Fatal("automatic prune did not run after the manual prune")
	}
}

func TestAutoWithoutActiveConfigStaysDue(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p := &Pruner{Now: clock.Now, Limits: func(context.Context) (workflows.Retention, error) {
		return workflows.Retention{}, storage.ErrNotFound
	}}
	p.auto(t.Context())
	scheduled := p.next
	clock.Advance(firstDelay + time.Hour)
	p.auto(t.Context())
	if !p.next.Equal(scheduled) {
		t.Fatalf("next = %s, want it to stay at %s until a configuration is active", p.next, scheduled)
	}
}

func TestAutoRecoversWhenTheClockGoesBack(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
	p, db, stateDir := newAutoPruner(t, clock, `"retention":{"max_age":"1h"},`)
	task := submitTaskInStatus(t, db, tasks.Succeeded)
	p.auto(t.Context())
	clock.Advance(firstDelay)
	p.auto(t.Context())

	// The clock is corrected a year back.
	clock.Advance(-365 * 24 * time.Hour)
	path, _ := writeArtifactFile(t, stateDir, task.ID, "late.log", []byte("data"), clock.Now().Add(-2*time.Hour))
	p.auto(t.Context())
	if exists(path) {
		t.Fatal("automatic prune waited for the old clock to come round again")
	}
}
