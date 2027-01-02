package approval_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func acceptanceHub(t *testing.T, db storage.Store, dir string, ws *hubtest.AcceptanceWorkspace, now func() time.Time) *hub.Hub {
	t.Helper()
	return hub.New(hub.Deps{Store: db, Workspace: ws, StateDir: dir, Specs: hubtest.Adapters(), NewAgent: hubtest.FakeFactory, Now: now})
}

func acceptancePublish(t *testing.T, h *hub.Hub) {
	t.Helper()
	if _, err := h.Publish(t.Context(), []byte(hubtest.RunConfig), "none", false); err != nil {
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
	ws := &hubtest.AcceptanceWorkspace{Diff: []byte("original")}
	h := acceptanceHub(t, db, dir, ws, nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	acceptancePublish(t, h)
	task := hubtest.AcceptanceSubmit(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, db)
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
	defer func() { _ = db.Close() }()
	h = acceptanceHub(t, db, dir, ws, nil)
	hubtest.StartHub(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	if pending := hubtest.SoleApproval(t, db); pending.ID != item.ID || pending.Hash != item.Hash {
		t.Fatalf("pending approval = %+v, want %+v", pending, item)
	}
	if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	result := hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
	if result.Delivery == nil {
		t.Fatal("missing delivery")
	}
}

func TestApprovalChangedEvidenceSupersedes(t *testing.T) {
	db := hubtest.OpenStore(t)
	ws := &hubtest.AcceptanceWorkspace{Diff: []byte("original")}
	h := acceptanceHub(t, db, t.TempDir(), ws, nil)
	hubtest.StartHub(t, h)
	acceptancePublish(t, h)
	task := hubtest.AcceptanceSubmit(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, db)
	ws.Mu.Lock()
	ws.Diff = []byte("changed")
	ws.Mu.Unlock()
	_, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, "")
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Kind != fault.EvidenceChanged {
		t.Fatalf("decision error = %v, want EvidenceChanged", err)
	}
	stored, err := db.Approval(t.Context(), item.ID)
	if err != nil || stored.State != tasks.Superseded {
		t.Fatalf("approval = %+v, %v", stored, err)
	}
}

// fullDiskWorkspace cannot capture evidence while full is set.
type fullDiskWorkspace struct {
	*hubtest.AcceptanceWorkspace
	full atomic.Bool
}

func (w *fullDiskWorkspace) Evidence(ctx context.Context, project, path, artifacts, base string) ([]byte, error) {
	if w.full.Load() {
		return nil, fmt.Errorf("git add: %w", syscall.ENOSPC)
	}
	return w.AcceptanceWorkspace.Evidence(ctx, project, path, artifacts, base)
}

func TestApprovalStaysPendingWhenTheDiskIsFull(t *testing.T) {
	db := hubtest.OpenStore(t)
	ws := &fullDiskWorkspace{AcceptanceWorkspace: &hubtest.AcceptanceWorkspace{Diff: []byte("original")}}
	h := hub.New(hub.Deps{Store: db, Workspace: ws, StateDir: t.TempDir(), Specs: hubtest.Adapters(), NewAgent: hubtest.FakeFactory})
	hubtest.StartHub(t, h)
	acceptancePublish(t, h)
	task := hubtest.AcceptanceSubmit(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, db)
	ws.full.Store(true)
	if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); !errors.Is(err, storage.ErrDiskFull) {
		t.Fatalf("decision error = %v, want ErrDiskFull", err)
	}
	if stored, err := db.Approval(t.Context(), item.ID); err != nil || stored.State != tasks.Pending {
		t.Fatalf("approval = %+v, %v, want it pending", stored, err)
	}
	ws.full.Store(false)
	if _, err := h.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
}

func TestApprovalConcurrentCancel(t *testing.T) {
	db := hubtest.OpenStore(t)
	ws := &hubtest.AcceptanceWorkspace{Diff: []byte("original")}
	h := acceptanceHub(t, db, t.TempDir(), ws, nil)
	hubtest.StartHub(t, h)
	acceptancePublish(t, h)
	for i := range 50 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			task := hubtest.AcceptanceSubmit(t, h)
			hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			item := hubtest.SoleApproval(t, db)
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
			deadline := time.NewTimer(hubtest.Wait)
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
			end := time.Now().Add(hubtest.Wait)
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
			ws.Mu.RLock()
			delivered := ws.Delivered["goworker/"+task.ID]
			ws.Mu.RUnlock()
			switch stored.State {
			case tasks.ApprovalCancelledState:
				if !errors.Is(approveErr, storage.ErrConflict) || cancelErr != nil || result.Status != tasks.Cancelled || delivered || events[0].Kind != tasks.ApprovalCancelled {
					t.Fatalf("approval = %+v, task = %+v, delivered = %v, approve = %v, cancel = %v, events = %+v", stored, result, delivered, approveErr, cancelErr, events)
				}
			case tasks.Approved:
				deliveredSuccess := result.Status == tasks.Succeeded && delivered && result.Delivery != nil
				// A cancel that arrives while the branch is created leaves the branch, not a delivery.
				cancelledUndelivered := result.Status == tasks.Cancelled && result.Delivery == nil
				if approveErr != nil || events[0].Kind != tasks.ApprovalApproved || !deliveredSuccess && !cancelledUndelivered {
					t.Fatalf("approval = %+v, task = %+v, delivered = %v, approve = %v, cancel = %v, events = %+v", stored, result, delivered, approveErr, cancelErr, events)
				}
			default:
				t.Fatalf("unexpected approval state: %+v", stored)
			}
		})
	}
}

func TestApprovalExpiryDispatchesNextTask(t *testing.T) {
	db := hubtest.OpenStore(t)
	ws := &hubtest.AcceptanceWorkspace{Diff: []byte("original")}
	var clock atomic.Int64
	clock.Store(time.Now().UTC().UnixNano())
	h := acceptanceHub(t, db, t.TempDir(), ws, func() time.Time { return time.Unix(0, clock.Load()) })
	hubtest.StartHub(t, h)
	acceptancePublish(t, h)
	first := hubtest.AcceptanceSubmit(t, h)
	hubtest.WaitForStatus(t, db, first.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, db)
	second := hubtest.AcceptanceSubmit(t, h)
	clock.Store(item.Expires.Add(time.Second).UnixNano())
	h.Intake.Notify.Signal()
	failed := hubtest.WaitForStatus(t, db, first.ID, tasks.Failed)
	if failed.Reason != "approval_expired" {
		t.Fatalf("reason = %q", failed.Reason)
	}
	hubtest.WaitForStatus(t, db, second.ID, tasks.AwaitingApproval)
	expired, err := db.Approval(t.Context(), item.ID)
	if err != nil || expired.State != tasks.Expired {
		t.Fatalf("approval = %+v, %v", expired, err)
	}
}
