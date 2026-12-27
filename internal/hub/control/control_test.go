package control_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/autonomy"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

func TestPauseHoldsDispatchUntilResume(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	log := &hubtest.StepLog{}
	h := hubtest.RevisionHub(t, db, t.TempDir(), log, nil)
	hubtest.StartHub(t, h)
	hubtest.PublishConfig(t, h, hubtest.TwoProjectConfig)

	log.Hang.Store(true)
	running := hubtest.SubmitOn(t, h, "plain", "repo")
	hubtest.WaitForStatus(t, db, running.ID, tasks.Running)

	if err := h.Pause(ctx, "  lunch break "); err != nil {
		t.Fatal(err)
	}
	if err := h.Pause(ctx, "ignored second reason"); err != nil {
		t.Fatalf("pausing a paused hub = %v", err)
	}
	queued := hubtest.SubmitOn(t, h, "plain", "other")
	time.Sleep(100 * time.Millisecond) // several scheduler passes
	if got, err := db.Get(ctx, queued.ID); err != nil || got.Status != tasks.Queued {
		t.Fatalf("task submitted while paused = %+v, %v; want queued", got, err)
	}
	if got, err := db.Get(ctx, running.ID); err != nil || got.Status != tasks.Running {
		t.Fatalf("running task = %+v, %v; the pause must not stop it", got, err)
	}
	status, err := h.Status(ctx)
	if err != nil || !status.Paused || status.PausedBy != "operator" || status.PausedWhy != "lunch break" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	events, err := db.EventsAfter(ctx, 0, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if n := countKind(events, tasks.HubPaused); n != 1 {
		t.Fatalf("hub_paused events = %d, want 1", n)
	}

	log.Hang.Store(false)
	if err := h.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Cancel(ctx, running.ID); err != nil { // frees the only slot
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, queued.ID, tasks.Succeeded)
	if status, err := h.Status(ctx); err != nil || status.Paused || status.PausedBy != "" || status.PausedWhy != "" {
		t.Fatalf("status after resume = %+v, %v", status, err)
	}
}

func countKind(events []storage.FeedEvent, kind tasks.EventKind) int {
	n := 0
	for _, event := range events {
		if event.Kind == kind {
			n++
		}
	}
	return n
}

func TestPauseRejectsALongReason(t *testing.T) {
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t)})
	err := h.Pause(t.Context(), strings.Repeat("x", autonomy.MaxPauseReasonBytes+1))
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Kind != fault.InputInvalid {
		t.Fatalf("Pause = %v, want an invalid input error", err)
	}
	if status, err := h.Status(t.Context()); err != nil || status.Paused {
		t.Fatalf("status = %+v, %v; a rejected pause must not pause", status, err)
	}
}

func TestCancelTreeStopsTheMission(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h := hubtest.RevisionHub(t, db, t.TempDir(), &hubtest.StepLog{}, nil)
	hubtest.PublishConfig(t, h, hubtest.TwoProjectConfig)
	if err := h.Pause(ctx, ""); err != nil {
		t.Fatal(err)
	}
	submitChild := func(parent string) tasks.Task {
		t.Helper()
		key := fmt.Sprintf("%s/%d", parent, time.Now().UnixNano())
		task, _, err := h.Submit(ctx, storage.Request{Workflow: "plain", Project: "repo", Key: key, ParentTaskID: parent})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	root := submitChild("")
	done, live := submitChild(root.ID), submitChild(root.ID)
	grandchild := submitChild(live.ID)
	unrelated := submitChild("")
	if err := h.Cancel(ctx, done.ID); err != nil {
		t.Fatal(err)
	}

	cancelled, err := h.CancelTree(ctx, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{root.ID, live.ID, grandchild.ID}; !slices.Equal(cancelled, want) {
		t.Fatalf("cancelled = %v, want %v", cancelled, want)
	}
	for _, id := range []string{root.ID, done.ID, live.ID, grandchild.ID} {
		if got, err := db.Get(ctx, id); err != nil || got.Status != tasks.Cancelled {
			t.Fatalf("task %s = %+v, %v; want cancelled", id, got, err)
		}
	}
	if got, err := db.Get(ctx, unrelated.ID); err != nil || got.Status != tasks.Queued {
		t.Fatalf("unrelated task = %+v, %v; want queued", got, err)
	}

	again, err := h.CancelTree(ctx, root.ID)
	if err != nil || len(again) != 0 {
		t.Fatalf("second CancelTree = %v, %v; want nothing left to cancel", again, err)
	}
	if _, err := h.CancelTree(ctx, "t_999"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("CancelTree of an unknown task = %v", err)
	}
}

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
	*hubtest.AcceptanceWorkspace
	removed atomic.Int32
}

func (w *removalWorkspace) Remove(context.Context, string, string) error {
	w.removed.Add(1)
	return nil
}

// startRepinHub publishes repinConfig and runs edit while the first agent
// invocation of each task runs, so the change lands mid-task. It returns what
// the unconfirmed publication of edit reported.
func startRepinHub(t *testing.T, edit string, repin bool) (*hub.Hub, *removalWorkspace, *atomic.Int32, chan *fault.Error) {
	t.Helper()
	db := hubtest.OpenStore(t)
	ws := &removalWorkspace{AcceptanceWorkspace: &hubtest.AcceptanceWorkspace{Diff: []byte("changed")}}
	var invocations atomic.Int32
	reported := make(chan *fault.Error, 1)
	var h *hub.Hub
	h = hub.New(hub.Deps{
		Store: db, Workspace: ws, StateDir: t.TempDir(),
		Specs: manifest.Adapters{{Name: agents.Fake, MaxTurns: true}},
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.AgentFunc(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
				if invocations.Add(1) == 1 {
					active, err := db.Active(ctx)
					if err != nil {
						return agents.Result{}, err
					}
					_, err = h.Publish(ctx, []byte(edit), active.ID, false)
					var confirm *fault.Error
					if errors.As(err, &confirm) && confirm.Kind == fault.AuthorityConfirmation {
						reported <- confirm
						_, err = h.Apply(ctx, []byte(edit), active.ID, true, repin)
					}
					if err != nil {
						return agents.Result{}, err
					}
				}
				return fake.New(fake.Config{Message: "done"}).Run(ctx, step, sink)
			}), nil
		},
	})
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(repinConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	return h, ws, &invocations, reported
}

func TestRepinRefusesABranchThatIsGone(t *testing.T) {
	t.Parallel()
	// The first branch has the only slot, so the second one waits in the queue.
	const config = `{"apiVersion":"goworker/v1","max_slots":1,"projects":{"repo":{"root":"/repo"}},"profiles":{"dev":{"adapter":"fake","access":"edit"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"both","type":"parallel","branches":[
			{"name":"first","steps":[{"id":"one","type":"agent","profile":"dev"}]},
			{"name":%q,"steps":[{"id":"two","type":"agent","profile":"dev"}]}]},{"id":"gate","type":"approval","of":["both"]}]}}}`
	db := hubtest.OpenStore(t)
	running, release := make(chan struct{}, 1), make(chan struct{})
	h := hub.New(hub.Deps{Store: db, Workspace: &branchWorkspace{hubtest.AcceptanceWorkspace{Diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		NewAgent: func(string, agents.Options) (agents.Agent, error) {
			return hubtest.AgentFunc(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
				running <- struct{}{}
				<-release
				return fake.New(fake.Config{Message: "done"}).Run(ctx, step, sink)
			}), nil
		}})
	first, err := h.Publish(t.Context(), fmt.Appendf(nil, config, "second"), "none", true)
	if err != nil {
		t.Fatal(err)
	}
	hubtest.StartHub(t, h)
	parent, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	<-running
	if _, err := h.Publish(t.Context(), fmt.Appendf(nil, config, "renamed"), first.ID, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	children, err := db.Children(t.Context(), parent.ID)
	if err != nil || len(children) != 2 {
		t.Fatalf("branches = %v, %v", children, err)
	}
	if held := hubtest.WaitForStatus(t, db, children[1], tasks.Paused); held.Reason != tasks.PauseConfigChanged {
		t.Fatalf("branch = %+v", held)
	}
	if _, err := h.Repin(t.Context(), children[1]); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "no longer has branch second; publish one that does, or cancel task "+parent.ID) {
		t.Errorf("repin = %v", err)
	}
}

// branchWorkspace has a start for parallel branches.
type branchWorkspace struct{ hubtest.AcceptanceWorkspace }

func (*branchWorkspace) Snapshot(context.Context, string, string, string, string, string) (string, error) {
	return "snapshot", nil
}

func (*branchWorkspace) DropSnapshot(context.Context, string, string) error { return nil }

func (*branchWorkspace) Combine(context.Context, string, string, string, string, []workspaces.Work) error {
	return nil
}

func approveSoleGate(t *testing.T, h *hub.Hub) {
	t.Helper()
	gate := hubtest.SoleApproval(t, h.Intake.Store)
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
			h, _, invocations, reported := startRepinHub(t, strings.Replace(repinConfig, tt.old, tt.new, 1), true)
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			waiting := hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.AwaitingApproval)
			if waiting.Revision != task.Revision {
				t.Fatal("unrelated change moved the task")
			}
			select {
			case confirm := <-reported:
				if len(confirm.Stops) != 0 {
					t.Fatalf("publication would stop %v", confirm.Stops)
				}
			default:
			}
			approveSoleGate(t, h)
			hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.Succeeded)
			if got := invocations.Load(); got != 2 {
				t.Fatalf("agent invocations = %d, want 2", got)
			}
		})
	}
}

func TestChangedStepHoldsTaskUntilRepin(t *testing.T) {
	changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	h, ws, invocations, reported := startRepinHub(t, changed, false)
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.AwaitingApproval)
	select {
	case confirm := <-reported:
		if !slices.Equal(confirm.Stops, []string{task.ID}) || !strings.Contains(confirm.Error(), task.ID) || !strings.Contains(confirm.Error(), "--repin") {
			t.Fatalf("confirmation = %v, stops %v", confirm, confirm.Stops)
		}
	case <-time.After(hubtest.Wait):
		t.Fatal("the publication needed no confirmation")
	}
	// The gate itself did not change, so the approval stands.
	approveSoleGate(t, h)

	held := hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.Paused)
	if held.Reason != tasks.PauseConfigChanged || held.Step != 2 || !held.ResumeAt.IsZero() {
		t.Fatalf("held task = %+v", held)
	}
	if invocations.Load() != 1 || ws.removed.Load() != 0 {
		t.Fatalf("invocations = %d, removals = %d", invocations.Load(), ws.removed.Load())
	}
	// A held task is never resumed by the quota timer.
	h.ResumeQuota(t.Context())
	if got, err := h.Intake.Store.Get(t.Context(), task.ID); err != nil || got.Reason != tasks.PauseConfigChanged {
		t.Fatalf("after quota tick: %+v, %v", got, err)
	}

	active, err := h.Intake.Store.Active(t.Context())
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
	hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.Succeeded)
	if got := invocations.Load(); got != 2 {
		t.Fatalf("agent invocations = %d, want only the review to run again", got)
	}
	if _, err := h.Repin(t.Context(), task.ID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("repin of a finished task = %v", err)
	}
}

func TestRepinRefusesARevisionThatChangedCompletedSteps(t *testing.T) {
	changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	h, _, _, _ := startRepinHub(t, changed, false)
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.AwaitingApproval)
	approveSoleGate(t, h)
	hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.Paused)
	active, err := h.Intake.Store.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reordered := strings.Replace(changed, `{"id":"implement","type":"agent","profile":"dev"},`, `{"id":"draft","type":"agent","profile":"dev"},`, 1)
	reordered = strings.Replace(reordered, `"of":["implement"]`, `"of":["draft"]`, 1)
	published, publishErr := h.Apply(t.Context(), []byte(reordered), active.ID, true, true)
	if publishErr != nil || !strings.Contains(published.RepinConflicts[task.ID], "steps it completed") {
		t.Fatalf("publish = %+v, %v", published, publishErr)
	}
	if _, err := h.Repin(t.Context(), task.ID); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "steps it completed") {
		t.Fatalf("repin = %v", err)
	}
	if got, err := h.Intake.Store.Get(t.Context(), task.ID); err != nil || got.Reason != tasks.PauseConfigChanged {
		t.Fatalf("refused repin changed the task: %+v, %v", got, err)
	}
	fixed, fixErr := h.Apply(t.Context(), []byte(changed), published.ID, true, true)
	if fixErr != nil || !slices.Equal(fixed.Repinned, []string{task.ID}) {
		t.Fatalf("fixed = %+v, %v", fixed, fixErr)
	}
	hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.Succeeded)
}

// cutCancelStore fails every cancellation after the first one, as a daemon does
// that dies there.
type cutCancelStore struct {
	storage.Store
	calls int
}

func (s *cutCancelStore) Cancel(ctx context.Context, id string) error {
	s.calls++
	if s.calls > 1 {
		return errors.New("the daemon died")
	}
	return s.Store.Cancel(ctx, id)
}

func TestStartFinishesACancelThatWasCut(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	dir := t.TempDir()
	h := hubtest.RevisionHub(t, &cutCancelStore{Store: db}, dir, &hubtest.StepLog{}, nil)
	hubtest.PublishConfig(t, h, hubtest.TwoProjectConfig)
	if err := h.Pause(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var ids []string
	parent := ""
	for range 3 {
		task, _, err := h.Submit(ctx, storage.Request{Workflow: "plain", Project: "repo", ParentTaskID: parent})
		if err != nil {
			t.Fatal(err)
		}
		ids, parent = append(ids, task.ID), task.ID
	}
	if cancelled, err := h.CancelTree(ctx, ids[0]); err == nil || !slices.Equal(cancelled, ids[:1]) {
		t.Fatalf("CancelTree = %v, %v, want an error after the first task", cancelled, err)
	}
	hubtest.StartHub(t, hubtest.RevisionHub(t, db, dir, &hubtest.StepLog{}, nil))
	for _, id := range ids {
		hubtest.WaitForStatus(t, db, id, tasks.Cancelled)
	}
	events, err := db.Events(ctx, ids[0], tasks.CancelRequested)
	if err != nil || len(events) == 0 || string(events[len(events)-1].Data) != `{"tree":true,"done":true}` {
		t.Fatalf("cancel_requested events = %+v, %v, want a last one that is done", events, err)
	}
}

func TestApplyRepinsRunningTask(t *testing.T) {
	for _, tt := range []struct {
		name  string
		later bool
		want  tasks.Status
		calls int32
	}{
		{"this publication", false, tasks.Succeeded, 2},
		{"later publication without repin", true, tasks.Paused, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
			h, _, calls, _ := startRepinHub(t, changed, true)
			task := hubtest.SubmitDemo(t, h)
			waiting := hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tasks.AwaitingApproval)
			if waiting.Revision == task.Revision {
				t.Fatal("running task kept the old revision")
			}
			if tt.later {
				later := strings.Replace(changed, `"max_turns":5`, `"max_turns":6`, 1)
				if _, err := h.Publish(t.Context(), []byte(later), waiting.Revision, true); err != nil {
					t.Fatal(err)
				}
			}
			approveSoleGate(t, h)
			got := hubtest.WaitForStatus(t, h.Intake.Store, task.ID, tt.want)
			if got.Revision != waiting.Revision || calls.Load() != tt.calls || tt.later && got.Reason != tasks.PauseConfigChanged {
				t.Fatalf("task = %+v, calls = %d", got, calls.Load())
			}
		})
	}
}

func TestPublishReopensApproval(t *testing.T) {
	for _, tt := range []struct {
		name     string
		approved bool
	}{{"pending", false}, {"approved before dispatch", true}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h, _, _, _ := startRepinHub(t, repinConfig, false)
			db := h.Intake.Store
			task := hubtest.SubmitDemo(t, h)
			hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			old := hubtest.SoleApproval(t, db)
			if err := h.Pause(ctx, "hold dispatch"); err != nil {
				t.Fatal(err)
			}
			if tt.approved {
				approveSoleGate(t, h)
			}
			changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
			moved, err := h.Apply(ctx, []byte(changed), task.Revision, true, true)
			if err != nil || !slices.Equal(moved.Repinned, []string{task.ID}) {
				t.Fatalf("move = %+v, %v", moved, err)
			}
			prior, err := db.Approval(ctx, old.ID)
			if err != nil || prior.State != tasks.Superseded {
				t.Fatalf("prior = %+v, %v", prior, err)
			}
			if err := h.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			approveSoleGate(t, h)
			hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
		})
	}
}

func TestRepublishHeldRevision(t *testing.T) {
	ctx := t.Context()
	changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	h, _, _, _ := startRepinHub(t, changed, false)
	db := h.Intake.Store
	task := hubtest.SubmitDemo(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	approveSoleGate(t, h)
	hubtest.WaitForStatus(t, db, task.ID, tasks.Paused)
	active, err := db.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := h.Apply(ctx, []byte(repinConfig), active.ID, true, true)
	if err != nil || restored.ID != task.Revision || !slices.Equal(restored.Repinned, []string{task.ID}) {
		t.Fatalf("restore = %+v, %v", restored, err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
}

type advanceOnPublish struct {
	storage.Store
	advanced bool
}

func (s *advanceOnPublish) Publish(ctx context.Context, expected string, data []byte, limits storage.DispatchLimits) (tasks.Revision, error) {
	if !s.advanced && len(limits.Repins) > 0 {
		task := limits.Repins[0].Task
		if err := s.Advance(ctx, task.ID, task.AttemptID, storage.StepCompletion{Evidence: []byte(`{"step":"implement"}`)}); err != nil {
			return tasks.Revision{}, err
		}
		s.advanced = true
	}
	return s.Store.Publish(ctx, expected, data, limits)
}

func TestPublishRechecksAdvancedTask(t *testing.T) {
	ctx := t.Context()
	db := &advanceOnPublish{Store: hubtest.OpenStore(t)}
	h := hub.New(hub.Deps{Store: db, StateDir: t.TempDir(), Workspace: &hubtest.AcceptanceWorkspace{}, Specs: manifest.Adapters{{Name: agents.Fake, MaxTurns: true}}})
	hubtest.PublishConfig(t, h, repinConfig)
	hubtest.SubmitDemo(t, h)
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(repinConfig, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	moved, err := h.Apply(ctx, []byte(changed), task.Revision, true, true)
	if err != nil || !db.advanced || !slices.Equal(moved.Repinned, []string{task.ID}) {
		t.Fatalf("move = %+v, %v", moved, err)
	}
}

func TestRepinChecksQuotaOnPublishedRevision(t *testing.T) {
	for _, tt := range []struct {
		name string
		used float64
	}{
		{name: "room", used: 8},
		{name: "still full", used: 100},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			db := hubtest.OpenStore(t)
			now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
			h := hub.New(hub.Deps{
				Store: db, Specs: hubtest.Adapters(), Now: func() time.Time { return now },
				Workspace: hubtest.StubWorkspace{}, StateDir: t.TempDir(), ProbeContext: ctx,
				ProviderProbes: map[string]func(context.Context) agents.Connection{
					"codex": func(context.Context) agents.Connection {
						return agents.Connection{Installed: true, Auth: agents.AuthSignedIn}
					},
				},
				LimitReaders: map[string]agents.LimitReader{
					"codex": func(context.Context) (agents.Limits, error) {
						return agents.Limits{Windows: []agents.LimitWindow{{UsedPercent: tt.used}}}, nil
					},
				},
			})
			hubtest.PublishConfig(t, h, hubtest.QuotaConfig)
			hubtest.SubmitDemo(t, h)
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			deadline := now.Add(time.Hour)
			if err := db.PauseTask(ctx, task.ID, task.AttemptID, deadline, "saved-session", tasks.PauseProviderLimit, storage.QuotaNotice{Provider: "codex"}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
			got, err := h.Repin(ctx, task.ID)
			if tt.used < 100 {
				if err != nil || got.Status != tasks.Ready || got.SessionID != "saved-session" || got.Revision != task.Revision || got.Step != task.Step {
					t.Fatalf("repinned = %+v, %v", got, err)
				}
				return
			}
			if !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "100% used") || !strings.Contains(err.Error(), deadline.Format(time.RFC3339)) {
				t.Fatalf("repin error = %v", err)
			}
			got, err = db.Get(ctx, task.ID)
			if err != nil || got.Status != tasks.Paused || !got.ResumeAt.Equal(deadline) {
				t.Fatalf("still waiting = %+v, %v", got, err)
			}
		})
	}
}
