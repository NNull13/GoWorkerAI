package hub

import (
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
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
