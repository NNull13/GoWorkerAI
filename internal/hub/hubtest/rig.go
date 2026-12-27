// Package hubtest starts hubs for the tests of internal/hub and its modules, with
// agents, workspaces and sources that answer what a test tells them.
package hubtest

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/codex"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func Adapters() manifest.Adapters {
	return manifest.Adapters{
		{Name: agents.Fake},
		{Name: agents.Codex, AcceptsExecutable: true, Policies: codex.Policies()},
	}
}

func FakeFactory(string, agents.Options) (agents.Agent, error) {
	return fake.New(fake.Config{}), nil
}

var updateGolden = flag.Bool("update", false, "rewrite golden files in testdata")

// testdata is compiled into the test binary, so a cached pass stays valid in
// another checkout: Go keys files opened at run time by their absolute path.
//
//go:embed testdata
var Testdata embed.FS

func CheckGolden(t *testing.T, name, got string) {
	t.Helper()
	if *updateGolden {
		if err := os.WriteFile(filepath.Join("testdata", name), []byte(got+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := Testdata.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got+"\n" {
		t.Fatalf("%s changed:\n got: %s\nwant: %s", name, got, want)
	}
}

type StubWorkspace struct{ Diff []byte }

func (StubWorkspace) Ensure(context.Context, string, string, string, string) (string, error) {
	return "", nil
}

func (StubWorkspace) Remove(context.Context, string, string) error { return nil }

func (StubWorkspace) Base(context.Context, string, string, string) (string, error) {
	return "0123abc", nil
}

func (w StubWorkspace) Evidence(context.Context, string, string, string, string) ([]byte, error) {
	return w.Diff, nil
}

func (StubWorkspace) Deliver(context.Context, string, string, string, string, string, string) (name, commit string, err error) {
	panic("unexpected delivery in snapshot test")
}

// Signature is a well-formed request signature for tests that call the store directly.
const Signature = "0000000000000000000000000000000000000000000000000000000000000000"

// Hash returns a well-formed subject hash for test approvals.
func Hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// NewStoredHub returns a hub at a fixed time over a store with an empty
// configuration, and its state directory.
func NewStoredHub(t *testing.T, now time.Time) (*hub.Hub, *sqlite.Store, string) {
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
	return hub.New(hub.Deps{Store: db, StateDir: stateDir, Now: func() time.Time { return now }}), db, stateDir
}

// SubmitStored puts a task in the store of NewStoredHub, without the hub.
func SubmitStored(t *testing.T, db *sqlite.Store) tasks.Task {
	t.Helper()
	rev, err := db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: Signature})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// RunStored is SubmitStored for a task that is already running.
func RunStored(t *testing.T, db *sqlite.Store) tasks.Task {
	t.Helper()
	SubmitStored(t, db)
	task, err := db.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func OpenStore(t *testing.T) *sqlite.Store {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// MaintenanceEvery replaces the one-second maintenance interval in tests, so
// a test that advances its clock does not wait for a real second.
const MaintenanceEvery = 100 * time.Millisecond

// Quicken shortens the maintenance interval of h. Call it before Run.
func Quicken(h *hub.Hub) {
	h.MaintenanceEvery, h.RetryEvery = MaintenanceEvery, MaintenanceEvery
}

// AwaitMaintenance gives the hub time for several maintenance passes. Tests use
// it before they check that a pass changed nothing.
func AwaitMaintenance() { time.Sleep(5 * MaintenanceEvery) }

func StartHub(t *testing.T, h *hub.Hub) {
	t.Helper()
	Quicken(h)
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
		case <-time.After(Wait):
			t.Error("hub did not stop after cancellation")
		}
	})
	select {
	case <-h.Ready():
	case <-done:
		t.Fatalf("hub stopped before recovery: %v", runErr)
	case <-time.After(Wait):
		t.Fatal("hub did not finish recovery")
	}
}

func SoleApproval(t *testing.T, reader storage.Reader) tasks.Approval {
	t.Helper()
	items, err := reader.Approvals(t.Context())
	if err != nil || len(items) != 1 {
		t.Fatalf("pending approvals = %+v, %v", items, err)
	}
	return items[0]
}

// WaitForNoFile waits for path to go: a workspace goes right after its task ends.
func WaitForNoFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(Wait); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is still there", path)
		}
	}
}

func WaitForStatus(t *testing.T, reader storage.Reader, id string, status tasks.Status) tasks.Task {
	t.Helper()
	deadline := time.Now().Add(Wait)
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

// RecordingAgent keeps the steps it is asked to run.
type RecordingAgent struct {
	Steps chan agents.Step
}

func (r RecordingAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	r.Steps <- step
	return agents.Result{Message: "ok"}, nil
}

// RunAgentStep runs one step outside of a task.
func RunAgentStep(t *testing.T, h *hub.Hub, cfg workflows.Catalog, step workflows.Step, stream *output.Step) (workflows.StepEvidence, error) {
	t.Helper()
	run := execution.StepRun{TaskRun: &execution.TaskRun{Runner: h.Runner, Cfg: cfg, Tree: evidence.Worktree{Workspaces: h.Deliverer.Workspaces, Artifacts: t.TempDir()}}, Step: step, Stream: stream}
	return run.Run(t.Context())
}

func PublishConfig(t *testing.T, h *hub.Hub, config string) {
	t.Helper()
	if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
}

// NextApproval waits for the pending approval to be one other than prior.
func NextApproval(t *testing.T, db storage.Reader, prior string) tasks.Approval {
	t.Helper()
	deadline := time.Now().Add(Wait)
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

func SubmitOn(t *testing.T, h *hub.Hub, workflow, project string) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: workflow, Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

type Clock struct {
	mu sync.Mutex
	At time.Time
}

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.At
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.At = c.At.Add(d)
}

func SubmitDemo(t *testing.T, h *hub.Hub) tasks.Task {
	t.Helper()
	return SubmitDemoOn(t, h, "repo")
}

func SubmitDemoOn(t *testing.T, h *hub.Hub, project string) tasks.Task {
	t.Helper()
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: project})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func WaitForApprovals(t *testing.T, db storage.Reader, n int) []tasks.Approval {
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

// WaitForEvents returns the events of kind of task once there are at least n.
func WaitForEvents(t *testing.T, db storage.Reader, task string, kind tasks.EventKind, n int) []tasks.Event {
	t.Helper()
	deadline := time.Now().Add(Wait)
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

// Wait bounds how long a test waits for something that should happen. A
// passing test stops waiting as soon as it happens, so the bound only matters
// on a loaded machine, where a short one fails tests that are correct.
const Wait = 30 * time.Second
