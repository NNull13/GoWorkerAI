package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/internal/workspaces/git"
)

// deliverFixture is a project with branches main and develop, develop checked
// out, whose tasks write "work" into the file named by their summary.
type deliverFixture struct {
	*Hub
	root string
	// check is the project check of a delivery; it returns the exit status.
	check func(workspace string) int
}

func newDeliverFixture(t *testing.T, project, rails string) *deliverFixture {
	t.Helper()
	f := &deliverFixture{root: t.TempDir(), check: func(string) int { return 0 }}
	recoveryGit(t, f.root, "init", "-q", "-b", "main")
	recoveryGit(t, f.root, "config", "user.name", "Deliver Test")
	recoveryGit(t, f.root, "config", "user.email", "deliver@example.test")
	f.commit(t, "shared", "base")
	recoveryGit(t, f.root, "switch", "-qc", "develop")
	f.Hub = New(Deps{Store: openTestStore(t), StateDir: t.TempDir(), Specs: testAdapters(), Workspace: gitws.New(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			return funcAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				switch {
				case name != checkAdapter:
					return agents.Result{}, os.WriteFile(filepath.Join(step.Workspace, "shared"), []byte("work"), 0o600)
				case strings.Contains(step.Workspace, "deliveries"):
					return agents.Result{ExitCode: f.check(step.Workspace)}, nil
				default:
					return agents.Result{}, nil
				}
			}), nil
		},
	})
	f.publish(t, project, rails)
	return f
}

func (f *deliverFixture) publish(t *testing.T, project, rails string) {
	t.Helper()
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","rails":{%s},"projects":{"repo":{"root":%q,"check":{"argv":["check"]}%s}},
		"profiles":{"agent":{"adapter":"fake"}},"workflows":{"demo":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":256}},"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`,
		rails, f.root, project)
	expect := "none"
	if active, err := f.db.Active(t.Context()); err == nil {
		expect = active.ID
	}
	if _, err := f.Publish(t.Context(), []byte(config), expect, true); err != nil {
		t.Fatal(err)
	}
}

func (f *deliverFixture) commit(t *testing.T, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	recoveryGit(t, f.root, "add", ".")
	recoveryGit(t, f.root, "commit", "-qm", "change "+name)
}

func (f *deliverFixture) succeed(t *testing.T) tasks.Task {
	t.Helper()
	task, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"summary":"Improve it"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return waitForStatus(t, f.db, task.ID, tasks.Succeeded)
}

// settled waits until the delivery of a task ended.
func (f *deliverFixture) settled(t *testing.T, id string) client.Integration {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		last, err := f.lastDelivery(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if last != nil && last.State != client.IntegrationRunning {
			return *last
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery = %+v, want it ended", last)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *deliverFixture) deliveryEvents(t *testing.T, id string) []tasks.Event {
	t.Helper()
	events, err := f.db.Events(t.Context(), id, tasks.DeliveryStarted, tasks.Delivered, tasks.DeliveryFailed)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func (f *deliverFixture) branchExists(t *testing.T, branch string) bool {
	t.Helper()
	return recoveryGit(t, f.root, "branch", "--list", branch) != ""
}

func TestDeliver(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, project string
		req           client.DeliverTaskRequest
		// prepare runs once the task succeeded.
		prepare func(t *testing.T, f *deliverFixture)
		into    string // where the work must be; empty means nothing moved
		parents int
		kind    ErrorKind
		wantErr string
		// recorded says that the failure must stay on record.
		recorded  bool
		conflicts []string
	}{
		{name: "merge into the base branch, checked out and clean", into: "develop", parents: 2},
		{name: "squash and keep", req: client.DeliverTaskRequest{Method: "squash", KeepBranch: true}, into: "develop", parents: 1},
		{name: "into a branch that is not checked out", req: client.DeliverTaskRequest{Into: "release"}, into: "release", parents: 2,
			prepare: func(t *testing.T, f *deliverFixture) { recoveryGit(t, f.root, "branch", "release", "main") }},
		{name: "base_branch while another is checked out", project: `,"base_branch":"next"`, into: "next", parents: 2},
		{name: "dry run", req: client.DeliverTaskRequest{DryRun: true}},
		{name: "conflict", kind: DeliveryFailed, wantErr: "conflicts in shared", recorded: true, conflicts: []string{"shared"},
			prepare: func(t *testing.T, f *deliverFixture) { f.commit(t, "shared", "theirs") }},
		{name: "conflict in a dry run", req: client.DeliverTaskRequest{DryRun: true}, kind: DeliveryFailed, wantErr: "conflicts in shared",
			prepare: func(t *testing.T, f *deliverFixture) { f.commit(t, "shared", "theirs") }},
		{name: "dirty checkout", kind: DeliveryFailed, wantErr: "uncommitted changes", recorded: true,
			prepare: func(t *testing.T, f *deliverFixture) {
				if err := os.WriteFile(filepath.Join(f.root, "mine"), []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "protected branch", req: client.DeliverTaskRequest{Into: "main"}, kind: RailBlocked, wantErr: "protected"},
		{name: "protected branch in other case", req: client.DeliverTaskRequest{Into: "Main"}, kind: RailBlocked, wantErr: "protected"},
		{name: "branch protected since", kind: RailBlocked, wantErr: "develop is protected",
			prepare: func(t *testing.T, f *deliverFixture) {
				f.publish(t, "", `"git":{"protected_branches":["develop"]}`)
			}},
		{name: "missing branch", req: client.DeliverTaskRequest{Into: "nope"}, kind: InputInvalid, wantErr: "does not exist"},
		{name: "unknown method", req: client.DeliverTaskRequest{Method: "rebase"}, kind: InputInvalid, wantErr: "unknown method"},
		{name: "failing check", kind: DeliveryFailed, wantErr: "check failed", recorded: true,
			prepare: func(t *testing.T, f *deliverFixture) {
				f.check = func(workspace string) int {
					if data, err := os.ReadFile(filepath.Join(workspace, "shared")); err != nil || string(data) != "work" {
						t.Errorf("the check sees %q, %v; want the merged work", data, err)
					}
					return 3
				}
			}},
		{name: "target moves once during the check", into: "develop", parents: 2,
			prepare: func(t *testing.T, f *deliverFixture) {
				runs := 0
				f.check = func(string) int {
					runs++
					if runs == 1 {
						f.commit(t, "meanwhile", "theirs")
					}
					return 0
				}
			}},
		{name: "target keeps moving", kind: DeliveryFailed, wantErr: "moved 3 times", recorded: true,
			prepare: func(t *testing.T, f *deliverFixture) {
				runs := 0
				f.check = func(string) int {
					runs++
					f.commit(t, fmt.Sprintf("meanwhile%d", runs), "theirs")
					return 0
				}
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, tt.project, "")
			recoveryGit(t, f.root, "branch", "next", "main")
			startHub(t, f.Hub)
			task := f.succeed(t)
			if tt.prepare != nil {
				tt.prepare(t, f)
			}
			got, err := f.Deliver(t.Context(), task.ID, tt.req)
			events := f.deliveryEvents(t, task.ID)
			if left, globErr := filepath.Glob(filepath.Join(f.stateDir, "deliveries", "*")); globErr != nil || len(left) != 0 {
				t.Errorf("delivery worktrees left: %q, %v", left, globErr)
			}
			if tt.into == "" {
				if tt.wantErr == "" && (err != nil || got.State != client.IntegrationPending || got.Into != "develop") {
					t.Fatalf("Deliver = %+v, %v", got, err)
				}
				var failure *Error
				if tt.wantErr != "" && (!errors.As(err, &failure) || failure.Kind != tt.kind || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("Deliver error = %v, want kind %v with %q", err, tt.kind, tt.wantErr)
				}
				for _, branch := range []string{"main", "develop", "next"} {
					if data := recoveryGit(t, f.root, "show", branch+":shared"); data == "work" {
						t.Errorf("%s has the work", branch)
					}
				}
				if !f.branchExists(t, task.Delivery.Branch) || waitForStatus(t, f.db, task.ID, tasks.Succeeded).Delivery == nil {
					t.Error("the task lost its work")
				}
				if !tt.recorded {
					if len(events) != 0 {
						t.Errorf("events = %+v, want none", events)
					}
					return
				}
				last := f.settled(t, task.ID)
				if last.State != client.IntegrationFailed || last.Reason == "" || last.Into != "develop" || last.Commit != "" || !slices.Equal(last.Conflicts, tt.conflicts) {
					t.Errorf("recorded = %+v", last)
				}
				return
			}
			if err != nil || got.State != client.IntegrationDelivered || got.Into != tt.into || got.Actor != "operator" {
				t.Fatalf("Deliver = %+v, %v", got, err)
			}
			if tip := recoveryGit(t, f.root, "rev-parse", tt.into); tip != got.Commit {
				t.Errorf("%s at %s, want %s", tt.into, tip, got.Commit)
			}
			if data := recoveryGit(t, f.root, "show", tt.into+":shared"); data != "work" {
				t.Errorf("%s:shared = %q", tt.into, data)
			}
			if parents := strings.Fields(recoveryGit(t, f.root, "log", "-1", "--format=%P", tt.into)); len(parents) != tt.parents {
				t.Errorf("parents = %q, want %d", parents, tt.parents)
			}
			want := "Improve it|Deliver Test"
			if tt.parents == 2 {
				want = "Merge: " + want
			}
			if subject := recoveryGit(t, f.root, "log", "-1", "--format=%B|%an", tt.into); strings.ReplaceAll(subject, "\n", "") != want {
				t.Errorf("commit = %q, want %q", subject, want)
			}
			if status := recoveryGit(t, f.root, "status", "--porcelain"); status != "" {
				t.Errorf("project folder is dirty: %q", status)
			}
			if f.branchExists(t, task.Delivery.Branch) != tt.req.KeepBranch {
				t.Errorf("task branch exists = %v, want %v", !tt.req.KeepBranch, tt.req.KeepBranch)
			}
			// Repeating it changes nothing.
			again, err := f.Deliver(t.Context(), task.ID, tt.req)
			if err != nil || again.Commit != got.Commit || len(f.deliveryEvents(t, task.ID)) != len(events) {
				t.Errorf("repeated Deliver = %+v, %v", again, err)
			}
			if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{Into: "other"}); err == nil {
				t.Error("delivered a second time into another branch")
			}
		})
	}
}

func TestAutomaticDelivery(t *testing.T) {
	t.Parallel()
	const integrate = `"git":{"integrate":{"into":["develop"],"method":"squash"}}`
	for _, tt := range []struct {
		name, rails string
		check       int
		before      func(t *testing.T, f *deliverFixture)
		state       string
	}{
		{name: "rails ask for it", rails: integrate, state: client.IntegrationDelivered},
		{name: "failing check", rails: integrate, check: 1, state: client.IntegrationFailed},
		{name: "no rule", state: client.IntegrationPending},
		{name: "autonomy paused during the check", rails: integrate, state: client.IntegrationFailed, before: func(t *testing.T, f *deliverFixture) {
			f.check = func(string) int {
				if err := f.PauseAutonomy(t.Context(), "stop"); err != nil {
					t.Error(err)
				}
				return 0
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", tt.rails)
			f.check = func(string) int { return tt.check }
			if tt.before != nil {
				tt.before(t, f)
			}
			startHub(t, f.Hub)
			task := f.succeed(t)
			if tt.state == client.IntegrationPending {
				awaitMaintenance()
			} else {
				f.settled(t, task.ID)
			}
			got, err := f.Integration(t.Context(), task)
			if err != nil || got.State != tt.state || got.Into != "develop" {
				t.Fatalf("Integration = %+v, %v; want %s", got, err, tt.state)
			}
			if tt.state != client.IntegrationPending && (got.Actor != "auto" || got.Method != "squash") {
				t.Errorf("Integration = %+v", got)
			}
			if landed := recoveryGit(t, f.root, "show", "develop:shared") == "work"; landed != (tt.state == client.IntegrationDelivered) {
				t.Errorf("develop has the work = %v", landed)
			}
		})
	}
}

func TestAutomaticDeliveryNeedsAutonomyAndTheActiveRule(t *testing.T) {
	t.Parallel()
	const integrate = `"git":{"integrate":{"into":["develop"]}}`
	f := newDeliverFixture(t, "", integrate)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	inner := f.newAgent
	f.newAgent = func(name string, options agents.Options) (agents.Agent, error) {
		agent, err := inner(name, options)
		if name == checkAdapter {
			return agent, err
		}
		return funcAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
			entered <- struct{}{}
			<-release
			return agent.Run(ctx, step, sink)
		}), err
	}
	startHub(t, f.Hub)
	run := func(meanwhile func()) tasks.Task {
		task, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
		if err != nil {
			t.Fatal(err)
		}
		receiveParallel(t, entered)
		meanwhile()
		release <- struct{}{}
		task = waitForStatus(t, f.db, task.ID, tasks.Succeeded)
		awaitMaintenance()
		if events := f.deliveryEvents(t, task.ID); len(events) != 0 {
			t.Fatalf("events = %+v, want no automatic delivery", events)
		}
		return task
	}
	run(func() { f.publish(t, "", "") })
	f.publish(t, "", integrate)
	paused := run(func() {
		if err := f.PauseAutonomy(t.Context(), "stop"); err != nil {
			t.Fatal(err)
		}
	})
	// A person can still deliver it.
	if got, err := f.Deliver(t.Context(), paused.ID, client.DeliverTaskRequest{}); err != nil || got.State != client.IntegrationDelivered {
		t.Fatalf("Deliver = %+v, %v", got, err)
	}
}

func TestDeliveryRecoversAfterARestart(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		moved bool
		state string
	}{
		{"branch had moved", true, client.IntegrationDelivered},
		{"branch had not moved", false, client.IntegrationFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", "")
			ctx, stop := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- f.Run(ctx) }()
			<-f.Ready()
			task := f.succeed(t)
			stop()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			d, err := f.planDelivery(t.Context(), task, client.DeliverTaskRequest{})
			if err != nil {
				t.Fatal(err)
			}
			tip, merged, err := f.mergeTask(t.Context(), d)
			if err != nil {
				t.Fatal(err)
			}
			d.Commit = merged
			if err := f.recordDelivery(t.Context(), d, tasks.DeliveryStarted); err != nil {
				t.Fatal(err)
			}
			if err := d.git.Checkout(t.Context(), f.root, f.deliveryPath(task.ID), merged); err != nil {
				t.Fatal(err)
			}
			if tt.moved {
				if err := d.git.Land(t.Context(), f.root, "develop", tip, merged); err != nil {
					t.Fatal(err)
				}
			}
			restarted := New(Deps{Store: f.db, StateDir: f.stateDir, Specs: testAdapters(), Workspace: gitws.New(), NewAgent: fakeFactory})
			startHub(t, restarted)
			got, err := restarted.Integration(t.Context(), task)
			if err != nil || got.State != tt.state || got.Into != "develop" {
				t.Fatalf("Integration = %+v, %v; want %s", got, err, tt.state)
			}
			if f.branchExists(t, task.Delivery.Branch) == tt.moved {
				t.Errorf("task branch exists = %v", !tt.moved)
			}
			if _, err := os.Stat(f.deliveryPath(task.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("delivery worktree remains: %v", err)
			}
		})
	}
}

func TestHandleDismissesAFailedDelivery(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	startHub(t, f.Hub)
	task := f.succeed(t)
	if err := f.Handle(t.Context(), task.ID, "not failed"); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("Handle before a failure = %v", err)
	}
	f.check = func(string) int { return 1 }
	for _, want := range []tasks.EventKind{tasks.DeliveryFailed, tasks.TaskHandled} {
		if want == tasks.DeliveryFailed {
			if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err == nil {
				t.Fatal("Deliver passed a failing check")
			}
		} else if err := f.Handle(t.Context(), task.ID, "merged by hand"); err != nil {
			t.Fatal(err)
		}
		last, err := f.db.Deliveries(t.Context())
		if err != nil || last[task.ID].Kind != want {
			t.Fatalf("Deliveries = %+v, %v; want %s", last, err, want)
		}
	}
	f.check = func(string) int { return 0 }
	if got, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err != nil || got.State != client.IntegrationDelivered {
		t.Fatalf("Deliver after a failure = %+v, %v", got, err)
	}
}

func TestStoppingTheHubEndsADelivery(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	<-f.Ready()
	task := f.succeed(t)
	f.check = func(string) int {
		stop()
		<-f.stopping.Done()
		return 0
	}
	if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err == nil {
		t.Error("the branch moved after the hub was told to stop")
	}
	if last := f.settled(t, task.ID); last.State != client.IntegrationFailed {
		t.Errorf("recorded = %+v", last)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
