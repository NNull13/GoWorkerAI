package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestRunRecoversOrphanBeforeReady(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Claim(ctx); err != nil {
		t.Fatal(err)
	}

	h := New(Deps{StateDir: t.TempDir(), Store: db})
	startHub(t, h)

	recovered, err := db.Get(ctx, task.ID)
	if err != nil || recovered.Status != tasks.Interrupted || recovered.Reason != "orphaned_attempt" {
		t.Fatalf("recovered task = %+v, %v", recovered, err)
	}
	if _, err := db.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim after recovery = %v, want paused", err)
	}
	if err := h.Run(ctx); err == nil {
		t.Fatal("second Run started another scheduler")
	}
}

func TestParallelRecoveryClosesThreeOrphansBeforeReady(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.sqlite")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	roots := map[string]string{"repo": parallelRepo(t), "other": parallelRepo(t)}
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q},"other":{"root":%q}},"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo","other"],"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`, roots["repo"], roots["other"])
	rev, err := db.Publish(ctx, "none", []byte(config), storage.DispatchLimits{MaxSlots: 3, MaxParallel: map[string]int{"repo": 2}})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(project string) tasks.Task {
		t.Helper()
		task, err := db.Submit(ctx, rev.ID, storage.Request{Project: project, Workflow: "demo", Signature: testSignature})
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := db.Claim(ctx)
		if err != nil || task.ID != claimed.ID {
			t.Fatalf("claim %s: %+v %v", task.ID, claimed, err)
		}
		return claimed
	}
	reviewer := claim("approval")
	deadline := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	if err := db.PauseApproval(ctx, reviewer.ID, reviewer.AttemptID, storage.Gate{
		Hash: testHash("orphan-recovery"), Subject: json.RawMessage(`{"policy_revision":"rev","snapshot":"snap","evidence":[]}`), Expires: deadline,
	}); err != nil {
		t.Fatal(err)
	}
	approval := soleApproval(t, db)
	quota := claim("quota")
	if err := db.PauseTask(ctx, quota.ID, quota.AttemptID, deadline, "paused-session", "provider_limit"); err != nil {
		t.Fatal(err)
	}
	orphans := []tasks.Task{claim("repo"), claim("repo"), claim("other")}
	if err := db.Cancel(ctx, orphans[1].ID); err != nil {
		t.Fatal(err)
	}
	workspace := gitws.New()
	for _, orphan := range orphans {
		worktree := filepath.Join(dir, "workspaces", orphan.ID)
		if _, err := workspace.Ensure(ctx, roots[orphan.Project], worktree, "", ""); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(worktree, "retained"), []byte(orphan.AttemptID), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	h := New(Deps{Store: reopened, StateDir: dir, Workspace: workspace, Specs: testAdapters()})
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- h.Run(runCtx) }()
	receiveParallel(t, h.Ready())
	stop()
	if err := receiveParallel(t, done); err != nil {
		t.Fatal(err)
	}
	var previous int64
	for _, orphan := range orphans {
		task, err := reopened.Get(ctx, orphan.ID)
		if err != nil || task.Status != tasks.Interrupted || task.AttemptID != "" || task.Reason != "orphaned_attempt" {
			t.Fatalf("recovered task = %+v %v", task, err)
		}
		events, err := reopened.Events(ctx, orphan.ID, tasks.EventKind(tasks.Interrupted))
		if err != nil || len(events) != 1 || events[0].Seq <= previous || !strings.Contains(string(events[0].Data), orphan.AttemptID) {
			t.Fatalf("closure for %s = %+v %v", orphan.ID, events, err)
		}
		previous = events[0].Seq
		worktree := filepath.Join(dir, "workspaces", orphan.ID)
		view, err := h.Recovery(ctx, orphan.ID)
		if err != nil || view.Workspace != worktree || view.ProcessGroup != "unknown" || view.HasChanges == nil || !*view.HasChanges {
			t.Fatalf("recovery view for %s = %+v %v", orphan.ID, view, err)
		}
		if got, err := os.ReadFile(filepath.Join(worktree, "retained")); err != nil || string(got) != orphan.AttemptID {
			t.Fatalf("retained worktree for %s = %q %v", orphan.ID, got, err)
		}
		if err := reopened.Finish(ctx, orphan.ID, orphan.AttemptID, tasks.Succeeded, "", tasks.Delivery{}); !errors.Is(err, storage.ErrConflict) {
			t.Fatalf("stale closure = %v", err)
		}
	}
	saved := soleApproval(t, reopened)
	if saved.ID != approval.ID || saved.Hash != approval.Hash || !saved.Expires.Equal(approval.Expires) {
		t.Fatalf("approval changed: %+v", saved)
	}
	paused, err := reopened.Get(ctx, quota.ID)
	if err != nil || paused.Status != tasks.Paused || paused.SessionID != "paused-session" || !paused.ResumeAt.Equal(deadline) {
		t.Fatalf("quota changed: %+v %v", paused, err)
	}
	if _, err := reopened.Claim(ctx); !errors.Is(err, storage.ErrPaused) {
		t.Fatalf("claim after recovery = %v", err)
	}
	for _, orphan := range orphans {
		if err := h.Resume(ctx); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), orphan.ID) {
			t.Fatalf("resume guard for %s = %v", orphan.ID, err)
		}
		if _, err := h.RecoverAction(ctx, orphan.ID, "retry"); err != nil {
			t.Fatal(err)
		}
	}
	// Verify all slots were released and the pause persisted until guarded resume.
	if err := h.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := reopened.Claim(ctx); err != nil {
			t.Fatalf("claim after reconciliation: %v", err)
		}
	}
}

func TestParallelClaimSkipsQueuedRetiringID(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	submit := func(project string) tasks.Task {
		t.Helper()
		task, err := db.Submit(ctx, revision.ID, storage.Request{Project: project, Workflow: "demo", Signature: testSignature})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	excluded, eligible := submit("repo"), submit("other")
	claimed, err := db.Claim(ctx, excluded.ID)
	if err != nil || claimed.ID != eligible.ID {
		t.Fatalf("claim with exclusion = %+v, %v", claimed, err)
	}
	claimed, err = db.Claim(ctx)
	if err != nil || claimed.ID != excluded.ID {
		t.Fatalf("claim after clearing exclusion = %+v, %v", claimed, err)
	}
}
