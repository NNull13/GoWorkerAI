package hub

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// repinConfig's demo workflow runs an edit step, an approval and a review by
// the one member of the reviewer role. The team needs a coordinator, which
// launches the other workflow.
const repinConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"tools":[{"name":"task.submit","kind":"hub","workflows":["launch"]}],
	"profiles":{"coord":{"adapter":"fake","tools":["task.submit"]},"dev":{"adapter":"fake","access":"edit"},"rev":{"adapter":"fake"}},
	"team":{"pilot":{"profile":"coord","role":"coordinator","description":"Queues work."},"lin":{"profile":"rev","role":"reviewer","description":"Reviews."}},
	"workflows":{"launch":{"projects":["repo"],"steps":[
		{"id":"plan","type":"agent","profile":"dev"},
		{"id":"ok","type":"approval","of":["plan"]}
	]},"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev"},
		{"id":"gate","type":"approval","of":["implement"]},
		{"id":"review","type":"agent","role":"reviewer"}
	]}},
	"approvals":{"timeout":"1h"}
}`

// removalWorkspace counts workspace removals.
type removalWorkspace struct {
	*acceptanceWorkspace
	removed atomic.Int32
}

func (w *removalWorkspace) Remove(context.Context, string, string) error {
	w.removed.Add(1)
	return nil
}

// startRepinHub publishes repinConfig and runs edit while the first agent
// invocation of each task runs, so the change lands mid-task. It returns what
// the unconfirmed publication of edit reported.
func startRepinHub(t *testing.T, edit string) (*Hub, *removalWorkspace, *atomic.Int32, chan *Error) {
	t.Helper()
	db := openTestStore(t)
	ws := &removalWorkspace{acceptanceWorkspace: &acceptanceWorkspace{diff: []byte("changed")}}
	var invocations atomic.Int32
	reported := make(chan *Error, 1)
	var h *Hub
	h = New(Deps{
		Store: db, Workspace: ws, StateDir: t.TempDir(),
		Specs: manifest.Adapters{{Name: agents.Fake, MaxTurns: true}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return agentFunc(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
				if invocations.Add(1) == 1 {
					active, err := db.Active(ctx)
					if err != nil {
						return agents.Result{}, err
					}
					_, err = h.Publish(ctx, []byte(edit), active.ID, false)
					var confirm *Error
					if errors.As(err, &confirm) && confirm.Kind == AuthorityConfirmation {
						reported <- confirm
						_, err = h.Publish(ctx, []byte(edit), active.ID, true)
					}
					if err != nil {
						return agents.Result{}, err
					}
				}
				return fake.New(fake.Config{Message: "done"}).Run(ctx, step, sink)
			}), nil
		},
	})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(repinConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	return h, ws, &invocations, reported
}

type agentFunc func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error)

func (f agentFunc) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	return f(ctx, step, sink)
}

func approveSoleGate(t *testing.T, h *Hub) {
	t.Helper()
	gate := soleApproval(t, h.db)
	if _, err := h.Decide(t.Context(), gate.ID, gate.Hash, tasks.Approve, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
}

func TestRunningTaskSurvivesUnrelatedAuthorityChanges(t *testing.T) {
	for _, tt := range []struct {
		name string
		old  string
		new  string
	}{
		{"member joins the reviewer role", `"team":{`, `"team":{"sam":{"profile":"dev","role":"reviewer","description":"Reviews too."},`},
		{"member with another role", `"team":{`, `"team":{"pat":{"profile":"dev","role":"builder","description":"Builds."},`},
		{"new workflow", `"workflows":{`, `"workflows":{"other":{"projects":["repo"],"steps":[{"id":"build","type":"agent","profile":"dev"}]},`},
		{"new profile", `"profiles":{`, `"profiles":{"ops":{"adapter":"fake","access":"edit"},`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, _, invocations, reported := startRepinHub(t, strings.Replace(repinConfig, tt.old, tt.new, 1))
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			waitForStatus(t, h.db, task.ID, tasks.AwaitingApproval)
			select {
			case confirm := <-reported:
				if len(confirm.Stops) != 0 {
					t.Fatalf("publication would stop %v", confirm.Stops)
				}
			default:
			}
			approveSoleGate(t, h)
			waitForStatus(t, h.db, task.ID, tasks.Succeeded)
			if got := invocations.Load(); got != 2 {
				t.Fatalf("agent invocations = %d, want 2", got)
			}
		})
	}
}

func TestChangedStepHoldsTaskUntilRepin(t *testing.T) {
	changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	h, ws, invocations, reported := startRepinHub(t, changed)
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, h.db, task.ID, tasks.AwaitingApproval)
	select {
	case confirm := <-reported:
		if !slices.Equal(confirm.Stops, []string{task.ID}) || !strings.Contains(confirm.Error(), task.ID) {
			t.Fatalf("confirmation = %v, stops %v", confirm, confirm.Stops)
		}
	case <-time.After(testWait):
		t.Fatal("the publication needed no confirmation")
	}
	// The gate itself did not change, so the approval stands.
	approveSoleGate(t, h)

	held := waitForStatus(t, h.db, task.ID, tasks.Paused)
	if held.Reason != tasks.PauseConfigChanged || held.Step != 2 || !held.ResumeAt.IsZero() {
		t.Fatalf("held task = %+v", held)
	}
	if invocations.Load() != 1 || ws.removed.Load() != 0 {
		t.Fatalf("invocations = %d, removals = %d", invocations.Load(), ws.removed.Load())
	}
	// A held task is never resumed by the quota timer.
	h.resumeQuota(t.Context())
	if got, err := h.db.Get(t.Context(), task.ID); err != nil || got.Reason != tasks.PauseConfigChanged {
		t.Fatalf("after quota tick: %+v, %v", got, err)
	}

	active, err := h.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	repinned, err := h.Repin(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repinned.Revision != active.ID || repinned.Revision == task.Revision {
		t.Fatalf("repinned revision = %s, want %s", repinned.Revision, active.ID)
	}
	waitForStatus(t, h.db, task.ID, tasks.Succeeded)
	if got := invocations.Load(); got != 2 {
		t.Fatalf("agent invocations = %d, want only the review to run again", got)
	}
	if _, err := h.Repin(t.Context(), task.ID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("repin of a finished task = %v", err)
	}
}

func TestRepinRefusesARevisionThatChangedCompletedSteps(t *testing.T) {
	changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	h, _, _, _ := startRepinHub(t, changed)
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, h.db, task.ID, tasks.AwaitingApproval)
	approveSoleGate(t, h)
	waitForStatus(t, h.db, task.ID, tasks.Paused)
	active, err := h.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reordered := strings.Replace(changed, `{"id":"implement","type":"agent","profile":"dev"},`, `{"id":"draft","type":"agent","profile":"dev"},`, 1)
	reordered = strings.Replace(reordered, `"of":["implement"]`, `"of":["draft"]`, 1)
	if _, err := h.Publish(t.Context(), []byte(reordered), active.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Repin(t.Context(), task.ID); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "steps it completed") {
		t.Fatalf("repin = %v", err)
	}
	if got, err := h.db.Get(t.Context(), task.ID); err != nil || got.Reason != tasks.PauseConfigChanged {
		t.Fatalf("refused repin changed the task: %+v, %v", got, err)
	}
}
