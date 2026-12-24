package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// testSignature is a well-formed request signature for tests that call the store directly.
const testSignature = "0000000000000000000000000000000000000000000000000000000000000000"

// testHash returns a well-formed subject hash for test approvals.
func testHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// newStoredHub returns a hub at a fixed time over a store with an empty
// configuration, and its state directory.
func newStoredHub(t *testing.T, now time.Time) (*Hub, *sqlite.Store, string) {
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
	return New(Deps{Store: db, StateDir: stateDir, Now: func() time.Time { return now }}), db, stateDir
}

// submitStored puts a task in the store of newStoredHub, without the hub.
func submitStored(t *testing.T, db *sqlite.Store) tasks.Task {
	t.Helper()
	rev, err := db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: testSignature})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// runStored is submitStored for a task that is already running.
func runStored(t *testing.T, db *sqlite.Store) tasks.Task {
	t.Helper()
	submitStored(t, db)
	task, err := db.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return task
}
