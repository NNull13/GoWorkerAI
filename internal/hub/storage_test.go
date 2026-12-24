package hub

import (
	"errors"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/retention"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestPruneRefusesNegativeLimits(t *testing.T) {
	h, _, _ := newStoredHub(t, time.Now())
	for _, opts := range []retention.Options{{OlderThan: -time.Second}, {MaxBytes: -1}} {
		var invalid *Error
		if _, err := h.Prune(t.Context(), opts); !errors.As(err, &invalid) || invalid.Kind != InputInvalid {
			t.Errorf("Prune(%+v) error = %v, want an invalid input", opts, err)
		}
	}
}

func TestHubClockControlsApprovalExpiry(t *testing.T) {
	now := time.Unix(100, 0)
	h, db, _ := newStoredHub(t, now)
	task := runStored(t, db)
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
	task = runStored(t, db)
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
