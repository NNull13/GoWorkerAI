package hub

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

type acceptanceWorkspace struct {
	deliveryWorkspace
	mu        sync.RWMutex
	diff      []byte
	delivered map[string]bool
}

func (w *acceptanceWorkspace) Evidence(context.Context, string, string, string) ([]byte, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return append([]byte(nil), w.diff...), nil
}

func (w *acceptanceWorkspace) Deliver(ctx context.Context, root, workspace, artifacts, base, branch string) (string, error) {
	commit, err := w.deliveryWorkspace.Deliver(ctx, root, workspace, artifacts, base, branch)
	if err == nil {
		w.mu.Lock()
		if w.delivered == nil {
			w.delivered = make(map[string]bool)
		}
		w.delivered[branch] = true
		w.mu.Unlock()
	}
	return commit, err
}

func acceptanceHub(t *testing.T, db storage.Store, dir string, ws *acceptanceWorkspace, now func() time.Time) *Hub {
	t.Helper()
	return New(Deps{Store: db, Workspace: ws, StateDir: dir, Specs: testAdapters(), NewAgent: fakeFactory, Now: now})
}

func acceptanceSubmit(t *testing.T, h *Hub) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func acceptancePublish(t *testing.T, h *Hub) {
	t.Helper()
	if _, err := h.Publish(t.Context(), []byte(runConfig), "none", false); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalRestartPreservesPendingAndDelivers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ws := &acceptanceWorkspace{diff: []byte("original")}
	h := acceptanceHub(t, db, dir, ws, nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	acceptancePublish(t, h)
	task := acceptanceSubmit(t, h)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := soleApproval(t, db)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h = acceptanceHub(t, db, dir, ws, nil)
	startHub(t, h)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	if pending := soleApproval(t, db); pending.ID != item.ID || pending.Hash != item.Hash {
		t.Fatalf("pending approval = %+v, want %+v", pending, item)
	}
	if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	result := waitForStatus(t, db, task.ID, tasks.Succeeded)
	if result.Delivery == nil {
		t.Fatal("missing delivery")
	}
}

func TestApprovalChangedEvidenceSupersedes(t *testing.T) {
	db := openTestStore(t)
	ws := &acceptanceWorkspace{diff: []byte("original")}
	h := acceptanceHub(t, db, t.TempDir(), ws, nil)
	startHub(t, h)
	acceptancePublish(t, h)
	task := acceptanceSubmit(t, h)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := soleApproval(t, db)
	ws.mu.Lock()
	ws.diff = []byte("changed")
	ws.mu.Unlock()
	_, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, "")
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != EvidenceChanged {
		t.Fatalf("decision error = %v, want EvidenceChanged", err)
	}
	stored, err := db.Approval(t.Context(), item.ID)
	if err != nil || stored.State != tasks.Superseded {
		t.Fatalf("approval = %+v, %v", stored, err)
	}
}

func TestApprovalConcurrentCancel(t *testing.T) {
	db := openTestStore(t)
	ws := &acceptanceWorkspace{diff: []byte("original")}
	h := acceptanceHub(t, db, t.TempDir(), ws, nil)
	startHub(t, h)
	acceptancePublish(t, h)
	for i := 0; i < 50; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			task := acceptanceSubmit(t, h)
			waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			item := soleApproval(t, db)
			start := make(chan struct{})
			approveResult := make(chan error, 1)
			cancelResult := make(chan error, 1)
			go func() {
				<-start
				_, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, "")
				approveResult <- err
			}()
			go func() { <-start; cancelResult <- h.Cancel(t.Context(), task.ID) }()
			close(start)
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			var approveErr, cancelErr error
			for approveResult != nil || cancelResult != nil {
				select {
				case approveErr = <-approveResult:
					approveResult = nil
				case cancelErr = <-cancelResult:
					cancelResult = nil
				case <-deadline.C:
					t.Fatal("concurrent calls did not return")
				}
			}
			end := time.Now().Add(5 * time.Second)
			var result tasks.Task
			for {
				var err error
				result, err = db.Get(t.Context(), task.ID)
				if err != nil {
					t.Fatal(err)
				}
				if result.Status.Terminal() {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("task did not finish: %+v", result)
				}
				time.Sleep(5 * time.Millisecond)
			}
			stored, err := db.Approval(t.Context(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.ApprovalApproved, tasks.ApprovalCancelled, tasks.ApprovalRejected, tasks.ApprovalExpired, tasks.ApprovalSuperseded)
			if err != nil || len(events) != 1 {
				t.Fatalf("decision events = %+v, %v", events, err)
			}
			ws.mu.RLock()
			delivered := ws.delivered["goworker/"+task.ID]
			ws.mu.RUnlock()
			switch stored.State {
			case tasks.ApprovalCancelledState:
				if !errors.Is(approveErr, storage.ErrConflict) || cancelErr != nil || result.Status != tasks.Cancelled || delivered || events[0].Kind != tasks.ApprovalCancelled {
					t.Fatalf("approval = %+v, task = %+v, delivered = %v, approve = %v, cancel = %v, events = %+v", stored, result, delivered, approveErr, cancelErr, events)
				}
			case tasks.Approved:
				if approveErr != nil || events[0].Kind != tasks.ApprovalApproved || !(result.Status == tasks.Succeeded && delivered && result.Delivery != nil || result.Status == tasks.Cancelled && !delivered && result.Delivery == nil) {
					t.Fatalf("approval = %+v, task = %+v, delivered = %v, approve = %v, cancel = %v, events = %+v", stored, result, delivered, approveErr, cancelErr, events)
				}
			default:
				t.Fatalf("unexpected approval state: %+v", stored)
			}
		})
	}
}

func TestApprovalExpiryDispatchesNextTask(t *testing.T) {
	db := openTestStore(t)
	ws := &acceptanceWorkspace{diff: []byte("original")}
	var clock atomic.Int64
	clock.Store(time.Now().UTC().UnixNano())
	h := acceptanceHub(t, db, t.TempDir(), ws, func() time.Time { return time.Unix(0, clock.Load()) })
	startHub(t, h)
	acceptancePublish(t, h)
	first := acceptanceSubmit(t, h)
	waitForStatus(t, db, first.ID, tasks.AwaitingApproval)
	item := soleApproval(t, db)
	second := acceptanceSubmit(t, h)
	clock.Store(item.Expires.Add(time.Second).UnixNano())
	h.notify.signal()
	failed := waitForStatus(t, db, first.ID, tasks.Failed)
	if failed.Reason != "approval_expired" {
		t.Fatalf("reason = %q", failed.Reason)
	}
	waitForStatus(t, db, second.ID, tasks.AwaitingApproval)
	expired, err := db.Approval(t.Context(), item.ID)
	if err != nil || expired.State != tasks.Expired {
		t.Fatalf("approval = %+v, %v", expired, err)
	}
}
