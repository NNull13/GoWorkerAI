package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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

func openTestStore(t *testing.T) *sqlite.Store {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// testMaintenanceEvery replaces the one-second maintenance interval in tests, so
// a test that advances its clock does not wait for a real second.
const testMaintenanceEvery = 100 * time.Millisecond

// awaitMaintenance gives the hub time for several maintenance passes. Tests use
// it before they check that a pass changed nothing.
func awaitMaintenance() { time.Sleep(5 * testMaintenanceEvery) }

func startHub(t *testing.T, h *Hub) {
	t.Helper()
	h.maintenanceEvery = testMaintenanceEvery
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = h.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Errorf("run hub: %v", runErr)
			}
		case <-time.After(testWait):
			t.Error("hub did not stop after cancellation")
		}
	})
	select {
	case <-h.Ready():
	case <-done:
		t.Fatalf("hub stopped before recovery: %v", runErr)
	case <-time.After(testWait):
		t.Fatal("hub did not finish recovery")
	}
}

func soleApproval(t *testing.T, reader storage.Reader) tasks.Approval {
	t.Helper()
	items, err := reader.Approvals(t.Context())
	if err != nil || len(items) != 1 {
		t.Fatalf("pending approvals = %+v, %v", items, err)
	}
	return items[0]
}

// waitForNoFile waits for path to go: a workspace goes right after its task ends.
func waitForNoFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(testWait); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is still there", path)
		}
	}
}

func waitForStatus(t *testing.T, reader storage.Reader, id string, status tasks.Status) tasks.Task {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		task, err := reader.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == status {
			return task
		}
		if task.Status.Terminal() || time.Now().After(deadline) {
			t.Fatalf("task = %+v, want %s", task, status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// recordingAgent keeps the steps it is asked to run.
type recordingAgent struct {
	steps chan agents.Step
}

func (r recordingAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	r.steps <- step
	return agents.Result{Message: "ok"}, nil
}

// runAgentStep runs one step outside of a task.
func runAgentStep(t *testing.T, h *Hub, cfg workflows.Catalog, step workflows.Step, stream *stepOutput) (workflows.StepEvidence, error) {
	t.Helper()
	run := stepRun{taskRun: &taskRun{hub: h, cfg: cfg, tree: worktree{ws: h.ws, artifacts: t.TempDir()}}, step: step, stream: stream}
	return run.run(t.Context())
}

func publishConfig(t *testing.T, h *Hub, config string) {
	t.Helper()
	if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
}

// nextApproval waits for the pending approval to be one other than prior.
func nextApproval(t *testing.T, db storage.Reader, prior string) tasks.Approval {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		items, err := db.Approvals(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && items[0].ID != prior {
			return items[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending approvals = %+v, want a new one after %q", items, prior)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func submitOn(t *testing.T, h *Hub, workflow, project string) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: workflow, Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func submitDemo(t *testing.T, h *Hub) tasks.Task {
	t.Helper()
	return submitDemoOn(t, h, "repo")
}

func submitDemoOn(t *testing.T, h *Hub, project string) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func waitForApprovals(t *testing.T, db storage.Reader, n int) []tasks.Approval {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		items, err := db.Approvals(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == n {
			return items
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending approvals = %d, want %d", len(items), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitForEvents returns the events of kind of task once there are at least n.
func waitForEvents(t *testing.T, db storage.Reader, task string, kind tasks.EventKind, n int) []tasks.Event {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		events, err := db.Events(t.Context(), task, kind)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) >= n {
			return events
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s has %d %s events, want %d", task, len(events), kind, n)
		}
		time.Sleep(time.Millisecond)
	}
}
