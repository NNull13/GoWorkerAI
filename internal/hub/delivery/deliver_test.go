package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

// deliverFixture is a project with branches main and develop, develop checked
// out, whose tasks write work into the file shared.
type deliverFixture struct {
	*hub.Hub
	root string
	// check is the project check of a delivery; it returns the exit status.
	check func(workspace string) int
	// work is what a task writes.
	work string
	// gate adds an approval of the work to the workflow.
	gate bool
	// noCheck publishes the project without a check.
	noCheck bool
	// ran hears of every step that runs, when it is set.
	ran func(adapter string, step agents.Step)
}

func newDeliverFixture(t *testing.T, project, rails string) *deliverFixture {
	t.Helper()
	f := &deliverFixture{root: t.TempDir(), work: "work", check: func(string) int { return 0 }}
	hubtest.RecoveryGit(t, f.root, "init", "-q", "-b", "main")
	hubtest.RecoveryGit(t, f.root, "config", "user.name", "Deliver Test")
	hubtest.RecoveryGit(t, f.root, "config", "user.email", "deliver@example.test")
	f.commit(t, "shared", "base")
	hubtest.RecoveryGit(t, f.root, "switch", "-qc", "develop")
	f.Hub = hub.New(hub.Deps{Store: hubtest.OpenStore(t), StateDir: t.TempDir(), Specs: hubtest.Adapters(), Workspace: gitws.New(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			return hubtest.FuncAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				if f.ran != nil {
					f.ran(name, step)
				}
				switch {
				case name != checks.Adapter:
					if f.work == "" {
						return agents.Result{}, nil
					}
					return agents.Result{}, os.WriteFile(filepath.Join(step.Workspace, "shared"), []byte(f.work), 0o600)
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
	check := `,"check":{"argv":["check"]}`
	if f.noCheck {
		check = ""
	}
	approval := ""
	if f.gate {
		approval = `,{"id":"ok","type":"approval","of":["write"]}`
	}
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1","rails":{%s},"projects":{"repo":{"root":%q%s%s}},
		"profiles":{"agent":{"adapter":"fake","access":"edit"}},"workflows":{"demo":{"projects":["repo"],"inputs":{"summary":{"type":"string","max_bytes":256}},"steps":[{"id":"write","type":"agent","profile":"agent","allow_empty":true}%s]}}}`,
		rails, f.root, check, project, approval)
	expect := "none"
	if active, err := f.Intake.Store.Active(t.Context()); err == nil {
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
	hubtest.RecoveryGit(t, f.root, "add", ".")
	hubtest.RecoveryGit(t, f.root, "commit", "-qm", "change "+name)
}

func (f *deliverFixture) succeed(t *testing.T) tasks.Task {
	t.Helper()
	task, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"summary":"Improve it"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return hubtest.WaitForStatus(t, f.Intake.Store, task.ID, tasks.Succeeded)
}

// settled waits until the delivery of a task ended.
func (f *deliverFixture) settled(t *testing.T, id string) client.Integration {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		last, err := f.LastDelivery(t.Context(), id)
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
	events, err := f.Intake.Store.Events(t.Context(), id, tasks.DeliveryStarted, tasks.Delivered, tasks.DeliveryFailed)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func (f *deliverFixture) branchExists(t *testing.T, branch string) bool {
	t.Helper()
	return hubtest.RecoveryGit(t, f.root, "branch", "--list", branch) != ""
}

func TestProjectCommandsHaveTheirOwnBuildCache(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, `,"setup":{"argv":["setup"]}`, "")
	var mu sync.Mutex
	caches := map[string][]string{}
	f.ran = func(adapter string, step agents.Step) {
		mu.Lock()
		defer mu.Unlock()
		caches[adapter] = append(caches[adapter], step.BuildCache)
	}
	hubtest.StartHub(t, f.Hub)
	task := f.succeed(t)
	if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	// The delivery runs the setup and the check on the merged work.
	if got := caches[checks.Adapter]; len(got) < 2 {
		t.Fatalf("project commands = %q", got)
	}
	for _, cache := range caches[checks.Adapter] {
		if filepath.Base(cache) != ".checks-repo" || filepath.Base(filepath.Dir(cache)) != statedir.BuildCacheDir {
			t.Errorf("a project command compiles into %q", cache)
		}
	}
	for adapter, got := range caches {
		if adapter != checks.Adapter && slices.ContainsFunc(got, func(cache string) bool { return strings.Contains(cache, ".checks-") }) {
			t.Errorf("an agent got the cache of the checks: %q", got)
		}
	}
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
		kind    fault.ErrorKind
		wantErr string
		// recorded says that the failure must stay on record.
		recorded  bool
		conflicts []string
	}{
		{name: "merge into the base branch, checked out and clean", into: "develop", parents: 2},
		{name: "squash and keep", req: client.DeliverTaskRequest{Method: "squash", KeepBranch: true}, into: "develop", parents: 1},
		{name: "into a branch that is not checked out", req: client.DeliverTaskRequest{Into: "release"}, into: "release", parents: 2,
			prepare: func(t *testing.T, f *deliverFixture) { hubtest.RecoveryGit(t, f.root, "branch", "release", "main") }},
		{name: "base_branch while another is checked out", project: `,"base_branch":"next"`, into: "next", parents: 2},
		{name: "dry run", req: client.DeliverTaskRequest{DryRun: true}},
		{name: "conflict", kind: fault.DeliveryFailed, wantErr: "conflicts in shared", recorded: true, conflicts: []string{"shared"},
			prepare: func(t *testing.T, f *deliverFixture) { f.commit(t, "shared", "theirs") }},
		{name: "conflict in a dry run", req: client.DeliverTaskRequest{DryRun: true}, kind: fault.DeliveryFailed, wantErr: "conflicts in shared; to resolve them, merge goworker/",
			prepare: func(t *testing.T, f *deliverFixture) { f.commit(t, "shared", "theirs") }},
		{name: "dirty checkout", kind: fault.DeliveryFailed, wantErr: "uncommitted changes (shared)", recorded: true,
			prepare: func(t *testing.T, f *deliverFixture) {
				if err := os.WriteFile(filepath.Join(f.root, "shared"), []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "protected branch", req: client.DeliverTaskRequest{Into: "main"}, kind: fault.RailBlocked, wantErr: "protected"},
		{name: "protected branch in other case", req: client.DeliverTaskRequest{Into: "Main"}, kind: fault.RailBlocked, wantErr: "protected"},
		{name: "branch protected since", kind: fault.RailBlocked, wantErr: "develop is protected",
			prepare: func(t *testing.T, f *deliverFixture) {
				f.publish(t, "", `"git":{"protected_branches":["develop"]}`)
			}},
		{name: "missing branch", req: client.DeliverTaskRequest{Into: "nope"}, kind: fault.InputInvalid, wantErr: "does not exist"},
		{name: "unknown method", req: client.DeliverTaskRequest{Method: "rebase"}, kind: fault.InputInvalid, wantErr: "unknown method"},
		{name: "failing check", kind: fault.DeliveryFailed, wantErr: "check failed", recorded: true,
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
		{name: "target keeps moving", kind: fault.DeliveryFailed, wantErr: "moved 3 times", recorded: true,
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
			hubtest.RecoveryGit(t, f.root, "branch", "next", "main")
			hubtest.StartHub(t, f.Hub)
			task := f.succeed(t)
			if tt.prepare != nil {
				tt.prepare(t, f)
			}
			got, err := f.Deliver(t.Context(), task.ID, tt.req)
			events := f.deliveryEvents(t, task.ID)
			if left, globErr := filepath.Glob(filepath.Join(f.Deliverer.Files.Root, "deliveries", "*")); globErr != nil || len(left) != 0 {
				t.Errorf("delivery worktrees left: %q, %v", left, globErr)
			}
			if tt.into == "" {
				if tt.wantErr == "" && (err != nil || got.State != client.IntegrationPending || got.Into != "develop") {
					t.Fatalf("Deliver = %+v, %v", got, err)
				}
				var failure *fault.Error
				if tt.wantErr != "" && (!errors.As(err, &failure) || failure.Kind != tt.kind || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("Deliver error = %v, want kind %v with %q", err, tt.kind, tt.wantErr)
				}
				for _, branch := range []string{"main", "develop", "next"} {
					if data := hubtest.RecoveryGit(t, f.root, "show", branch+":shared"); data == "work" {
						t.Errorf("%s has the work", branch)
					}
				}
				if !f.branchExists(t, task.Delivery.Branch) || hubtest.WaitForStatus(t, f.Intake.Store, task.ID, tasks.Succeeded).Delivery == nil {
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
			if err != nil || got.State != client.IntegrationDelivered || got.Into != tt.into || got.Actor.Kind != "operator" {
				t.Fatalf("Deliver = %+v, %v", got, err)
			}
			if tip := hubtest.RecoveryGit(t, f.root, "rev-parse", tt.into); tip != got.Commit {
				t.Errorf("%s at %s, want %s", tt.into, tip, got.Commit)
			}
			if data := hubtest.RecoveryGit(t, f.root, "show", tt.into+":shared"); data != "work" {
				t.Errorf("%s:shared = %q", tt.into, data)
			}
			if parents := strings.Fields(hubtest.RecoveryGit(t, f.root, "log", "-1", "--format=%P", tt.into)); len(parents) != tt.parents {
				t.Errorf("parents = %q, want %d", parents, tt.parents)
			}
			// The whole history of the branch, bodies included, names no task.
			want := []string{"Improve it|Deliver Test"}
			if tt.parents == 2 {
				want = []string{`Merge "Improve it"|Deliver Test`, "Improve it|Deliver Test"}
			}
			history := hubtest.RecoveryGit(t, f.root, "log", "--topo-order", "--format=%B|%an%x00", "main.."+tt.into)
			for i, message := range want {
				if got := strings.ReplaceAll(strings.Split(history, "\x00")[i], "\n", ""); got != message {
					t.Errorf("commit %d = %q, want %q", i, got, message)
				}
			}
			if strings.Contains(history, task.ID) {
				t.Errorf("history names the task: %q", history)
			}
			if status := hubtest.RecoveryGit(t, f.root, "status", "--porcelain"); status != "" {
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

func TestDeliverIntoAProtectedBranch(t *testing.T) {
	t.Parallel()
	confirmed := client.DeliverTaskRequest{Into: "main", ConfirmProtected: "main"}
	for _, tt := range []struct {
		name, project, rails string
		noCheck              bool
		checkExit            int
		// dirty checks main out with a changed file, notes with a new one that
		// the work does not touch.
		dirty, notes bool
		req          client.DeliverTaskRequest
		auto         bool
		// kind and wantErr describe the failure; without one main has the work.
		kind    fault.ErrorKind
		wantErr string
		checks  int
	}{
		{name: "unconfirmed", req: client.DeliverTaskRequest{Into: "main"}, kind: fault.RailBlocked, wantErr: "--confirm-protected"},
		{name: "unconfirmed without a check", noCheck: true, req: client.DeliverTaskRequest{Into: "main"}, kind: fault.RailBlocked, wantErr: "nothing was tested"},
		{name: "unconfirmed default target", project: `,"base_branch":"main"`, kind: fault.RailBlocked, wantErr: "main is protected"},
		{name: "wrong name", req: client.DeliverTaskRequest{Into: "main", ConfirmProtected: "develop"}, kind: fault.RailBlocked, wantErr: "main is protected"},
		{name: "right name in other case", req: client.DeliverTaskRequest{Into: "main", ConfirmProtected: "Main"}, kind: fault.RailBlocked, wantErr: "main is protected"},
		{name: "name of a branch that is not the target", req: client.DeliverTaskRequest{ConfirmProtected: "main"}, kind: fault.InputInvalid, wantErr: "the target is develop"},
		{name: "right name", req: confirmed, checks: 1},
		{name: "right name of the default target", project: `,"base_branch":"main"`, req: client.DeliverTaskRequest{ConfirmProtected: "main"}, checks: 1},
		{name: "check forced", rails: `"git":{"integrate":{"into":["release"],"require_check":false}}`, req: confirmed, checks: 1},
		{name: "forced check fails", rails: `"git":{"integrate":{"into":["release"],"require_check":false}}`, checkExit: 1, req: confirmed,
			kind: fault.DeliveryFailed, wantErr: "check failed", checks: 1},
		{name: "no check", noCheck: true, req: confirmed},
		{name: "dirty checkout", dirty: true, req: confirmed, kind: fault.DeliveryFailed, wantErr: "uncommitted changes (shared)"},
		{name: "new file beside the work", notes: true, req: confirmed, checks: 1},
		{name: "automatic with a confirmation", auto: true, req: confirmed, kind: fault.DeliveryFailed, wantErr: "main is protected"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, tt.project, tt.rails)
			if tt.noCheck {
				f.noCheck = true
				f.publish(t, tt.project, tt.rails)
			}
			ran := 0
			f.check = func(string) int {
				ran++
				return tt.checkExit
			}
			hubtest.RecoveryGit(t, f.root, "branch", "release")
			hubtest.StartHub(t, f.Hub)
			// The rule of a case must not deliver on its own.
			if err := f.PauseAutonomy(t.Context(), "only by hand"); err != nil {
				t.Fatal(err)
			}
			task := f.succeed(t)
			if tt.dirty || tt.notes {
				hubtest.RecoveryGit(t, f.root, "switch", "-q", "main")
				name := "shared"
				if tt.notes {
					name = "notes"
				}
				if err := os.WriteFile(filepath.Join(f.root, name), []byte("mine"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := hubtest.RecoveryGit(t, f.root, "rev-parse", "main")
			actor := delivery.DeliveredByOperator
			if tt.auto {
				actor = delivery.DeliveredAuto
			}
			got, err := f.DeliverInto(t.Context(), task, tt.req, actor)
			if ran != tt.checks {
				t.Errorf("the check ran %d times, want %d", ran, tt.checks)
			}
			if tt.wantErr != "" {
				var failure *fault.Error
				if !errors.As(err, &failure) || failure.Kind != tt.kind || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("deliverInto error = %v, want kind %v with %q", err, tt.kind, tt.wantErr)
				}
				if tip := hubtest.RecoveryGit(t, f.root, "rev-parse", "main"); tip != before {
					t.Errorf("main moved from %s to %s", before, tip)
				}
				return
			}
			if err != nil || got.Into != "main" || hubtest.RecoveryGit(t, f.root, "show", "main:shared") != "work" {
				t.Fatalf("deliverInto = %+v, %v; want the work in main", got, err)
			}
			events := f.deliveryEvents(t, task.ID)
			recorded, err := delivery.ReadIntegration(events[len(events)-1])
			if err != nil || recorded.State != client.IntegrationDelivered || !recorded.Protected || recorded.Untested != tt.noCheck {
				t.Errorf("recorded = %+v, %v; want a confirmed protected branch", recorded, err)
			}
		})
	}
}

func TestIntegrationOffersAProtectedBranch(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, project string
		noCheck       bool
		want          client.Integration
	}{
		{"open base branch", "", true, client.Integration{State: client.IntegrationPending, Into: "develop"}},
		{"protected base branch", `,"base_branch":"main"`, false, client.Integration{State: client.IntegrationPending, Into: "main", Protected: true}},
		{"protected base branch without a check", `,"base_branch":"main"`, true, client.Integration{State: client.IntegrationPending, Into: "main", Protected: true, Untested: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, tt.project, "")
			f.noCheck = tt.noCheck
			f.publish(t, tt.project, "")
			hubtest.StartHub(t, f.Hub)
			task := f.succeed(t)
			got, err := f.Integration(t.Context(), task)
			if err != nil || !reflect.DeepEqual(*got, tt.want) {
				t.Fatalf("Integration = %+v, %v; want %+v", got, err, tt.want)
			}
			// A dry run moves nothing, so it needs no confirmation.
			if plan, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{DryRun: true}); err != nil || plan.Protected != tt.want.Protected || plan.Untested != tt.want.Untested {
				t.Errorf("dry run = %+v, %v", plan, err)
			}
			if data := hubtest.RecoveryGit(t, f.root, "show", tt.want.Into+":shared"); data != "base" {
				t.Errorf("%s:shared = %q after a dry run", tt.want.Into, data)
			}
			// A failure that was recorded before the branch was protected follows the rails of today.
			failed := tasks.Event{Kind: tasks.DeliveryFailed, Step: task.Step, Data: json.RawMessage(`{"into":"` + tt.want.Into + `","reason":"conflict"}`)}
			if err := f.Intake.Store.RecordTaskEvent(t.Context(), task.ID, failed); err != nil {
				t.Fatal(err)
			}
			if got, err := f.Integration(t.Context(), task); err != nil || got.State != client.IntegrationFailed || got.Protected != tt.want.Protected || got.Untested != tt.want.Untested {
				t.Errorf("Integration after a failure = %+v, %v", got, err)
			}
		})
	}
}

// narrowDuringCheck publishes rails while the project check runs.
func narrowDuringCheck(rails string) func(t *testing.T, f *deliverFixture) {
	return func(t *testing.T, f *deliverFixture) {
		f.check = func(string) int {
			f.publish(t, "", rails)
			return 0
		}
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
		{name: "target protected during the check", rails: integrate, state: client.IntegrationFailed, before: narrowDuringCheck(`"git":{"protected_branches":["develop"]}`)},
		{name: "rule removed during the check", rails: integrate, state: client.IntegrationFailed, before: narrowDuringCheck("")},
		{name: "target dropped from the rule during the check", rails: `"git":{"integrate":{"into":["develop","release"],"method":"squash"}}`, state: client.IntegrationFailed, before: narrowDuringCheck(`"git":{"integrate":{"into":["release"]}}`)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", tt.rails)
			f.check = func(string) int { return tt.check }
			if tt.before != nil {
				tt.before(t, f)
			}
			hubtest.StartHub(t, f.Hub)
			task := f.succeed(t)
			if tt.state == client.IntegrationPending {
				hubtest.AwaitMaintenance()
			} else {
				f.settled(t, task.ID)
			}
			got, err := f.Integration(t.Context(), task)
			if err != nil || got.State != tt.state || got.Into != "develop" {
				t.Fatalf("Integration = %+v, %v; want %s", got, err, tt.state)
			}
			if tt.state != client.IntegrationPending && (got.Actor.Kind != "auto" || got.Method != "squash") {
				t.Errorf("Integration = %+v", got)
			}
			if landed := hubtest.RecoveryGit(t, f.root, "show", "develop:shared") == "work"; landed != (tt.state == client.IntegrationDelivered) {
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
	inner := f.Runner.NewAgent
	f.Runner.NewAgent = func(name string, options agents.Options) (agents.Agent, error) {
		agent, err := inner(name, options)
		if name == checks.Adapter {
			return agent, err
		}
		return hubtest.FuncAgent(func(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
			entered <- struct{}{}
			<-release
			return agent.Run(ctx, step, sink)
		}), err
	}
	hubtest.StartHub(t, f.Hub)
	run := func(meanwhile func()) tasks.Task {
		task, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
		if err != nil {
			t.Fatal(err)
		}
		hubtest.ReceiveParallel(t, entered)
		meanwhile()
		release <- struct{}{}
		task = hubtest.WaitForStatus(t, f.Intake.Store, task.ID, tasks.Succeeded)
		hubtest.AwaitMaintenance()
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

// The rules and autonomy can change after a task succeeded and before its
// delivery starts. A stopped daemon resumes it: TestStartResumesAnAutomaticDelivery.
func TestAnnouncedDeliveryIsNotForgotten(t *testing.T) {
	t.Parallel()
	const integrate = `"git":{"integrate":{"into":["develop"]}}`
	for _, tt := range []struct {
		name string
		// meanwhile runs between the success and the delivery.
		meanwhile func(t *testing.T, f *deliverFixture, id string)
		reason    string
	}{
		{"autonomy paused", func(t *testing.T, f *deliverFixture, id string) {
			if err := f.PauseAutonomy(t.Context(), "stop"); err != nil {
				t.Fatal(err)
			}
			f.AutoDeliver(t.Context(), id)
		}, "autonomy was paused"},
		{"rule removed", func(t *testing.T, f *deliverFixture, id string) {
			f.publish(t, "", "")
			f.AutoDeliver(t.Context(), id)
		}, "integrate was removed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", integrate)
			submitted, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := f.Intake.Store.Claim(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			f.Runner.Run(t.Context(), claimed)
			if last, err := f.LastDelivery(t.Context(), submitted.ID); err != nil || last == nil || last.State != client.IntegrationRunning || last.Into != "develop" || last.Actor.Kind != delivery.DeliveredAuto {
				t.Fatalf("after the success = %+v, %v; want an announced delivery", last, err)
			}
			tt.meanwhile(t, f, submitted.ID)
			last, err := f.LastDelivery(t.Context(), submitted.ID)
			if err != nil || last.State != client.IntegrationFailed || !strings.Contains(last.Reason, tt.reason) {
				t.Fatalf("delivery = %+v, %v; want it failed because %s", last, err, tt.reason)
			}
		})
	}
}

// A person can deliver before the daemon gets to the success of the task.
func TestAutomaticDeliveryLeavesTheOneOfAPerson(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	task := f.succeed(t)
	f.check = func(string) int {
		f.AutoDeliver(t.Context(), task.ID)
		return 0
	}
	if got, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err != nil || got.State != client.IntegrationDelivered {
		t.Fatalf("Deliver = %+v, %v", got, err)
	}
	if failed, err := f.Intake.Store.Events(t.Context(), task.ID, tasks.DeliveryFailed); err != nil || len(failed) != 0 {
		t.Errorf("failures = %+v, %v; want none", failed, err)
	}
}

func TestDeliveryRecoversAfterARestart(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		moved bool
		// deleted says that the task branch was gone too.
		deleted bool
		state   string
	}{
		{"branch had moved", true, false, client.IntegrationDelivered},
		{"task branch was deleted", true, true, client.IntegrationDelivered},
		{"branch had not moved", false, false, client.IntegrationFailed},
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
			d, err := f.PlanDelivery(t.Context(), task, client.DeliverTaskRequest{}, delivery.DeliveredByOperator)
			if err != nil {
				t.Fatal(err)
			}
			tip, merged, err := f.MergeTask(t.Context(), d)
			if err != nil {
				t.Fatal(err)
			}
			d.Commit = merged
			if err := f.RecordDelivery(t.Context(), d, tasks.DeliveryStarted); err != nil {
				t.Fatal(err)
			}
			if err := d.Git.Checkout(t.Context(), f.root, f.Deliverer.Files.Delivery(task.ID), merged, "develop"); err != nil {
				t.Fatal(err)
			}
			if tt.moved {
				if err := d.Git.Land(t.Context(), f.root, "develop", tip, merged); err != nil {
					t.Fatal(err)
				}
			}
			if tt.deleted {
				if err := d.Git.DeleteBranch(t.Context(), f.root, task.Delivery.Branch, task.Delivery.Commit); err != nil {
					t.Fatal(err)
				}
			}
			restarted := hub.New(hub.Deps{Store: f.Intake.Store, StateDir: f.Deliverer.Files.Root, Specs: hubtest.Adapters(), Workspace: gitws.New(), NewAgent: hubtest.FakeFactory})
			hubtest.StartHub(t, restarted)
			got, err := restarted.Integration(t.Context(), task)
			if err != nil || got.State != tt.state || got.Into != "develop" {
				t.Fatalf("Integration = %+v, %v; want %s", got, err, tt.state)
			}
			if f.branchExists(t, task.Delivery.Branch) == tt.moved {
				t.Errorf("task branch exists = %v", !tt.moved)
			}
			if _, err := os.Stat(f.Deliverer.Files.Delivery(task.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("delivery worktree remains: %v", err)
			}
		})
	}
}

func TestDeliverSaysWhyATaskHasNoWork(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	task, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"summary":"Improve it"}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{})
	if want := "task " + task.ID + " is queued and has no work to deliver"; !errors.Is(err, storage.ErrConflict) || err == nil || err.Error() != want {
		t.Fatalf("Deliver = %v, want conflict %q", err, want)
	}
}

func TestHandleDismissesAFailedDelivery(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	task := f.succeed(t)
	f.check = func(string) int { return 1 }
	for _, want := range []tasks.EventKind{tasks.DeliveryFailed, tasks.TaskHandled} {
		if want == tasks.DeliveryFailed {
			if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err == nil {
				t.Fatal("Deliver passed a failing check")
			}
		} else if err := f.Handle(t.Context(), task.ID, "merged by hand"); err != nil {
			t.Fatal(err)
		}
		last, err := f.Intake.Store.Deliveries(t.Context())
		if err != nil || last[task.ID].Kind != want {
			t.Fatalf("Deliveries = %+v, %v; want %s", last, err, want)
		}
	}
	f.check = func(string) int { return 0 }
	if got, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err != nil || got.State != client.IntegrationDelivered {
		t.Fatalf("Deliver after a failure = %+v, %v", got, err)
	}
	if err := f.Handle(t.Context(), task.ID, "too late"); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("Handle after the delivery = %v", err)
	}
}

func TestReadyToDeliver(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		after func(t *testing.T, f *deliverFixture, task tasks.Task)
		ready bool
	}{
		{"nothing happened", func(*testing.T, *deliverFixture, tasks.Task) {}, true},
		{"other commits in the branch", func(t *testing.T, f *deliverFixture, _ tasks.Task) { f.commit(t, "other", "x") }, true},
		{"delivered", func(t *testing.T, f *deliverFixture, task tasks.Task) {
			if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"failed to deliver", func(t *testing.T, f *deliverFixture, task tasks.Task) {
			f.check = func(string) int { return 1 }
			if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err == nil {
				t.Fatal("Deliver passed a failing check")
			}
		}, false},
		{"merged with git", func(t *testing.T, f *deliverFixture, task tasks.Task) {
			hubtest.RecoveryGit(t, f.root, "merge", "-q", task.Delivery.Branch)
		}, false},
		{"branch deleted", func(t *testing.T, f *deliverFixture, task tasks.Task) {
			hubtest.RecoveryGit(t, f.root, "branch", "-D", task.Delivery.Branch)
		}, false},
		{"left where it is", func(t *testing.T, f *deliverFixture, task tasks.Task) {
			if err := f.Handle(t.Context(), task.ID, "only an experiment"); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"project folder gone", func(t *testing.T, f *deliverFixture, _ tasks.Task) {
			if err := os.Rename(f.root, f.root+"-moved"); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", "")
			hubtest.StartHub(t, f.Hub)
			task := f.succeed(t)
			tt.after(t, f, task)
			ready := f.ready(t)
			if got := len(ready) == 1 && ready[0].Task.ID == task.ID && ready[0].Into == "develop"; got != tt.ready || !got && len(ready) > 0 {
				t.Errorf("ready = %+v, want listed %t", ready, tt.ready)
			}
		})
	}
}

// Work that a later task built on arrives with that task.
func TestReadyToDeliverListsTheLastTaskOfAChain(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	alone, first := f.succeed(t), f.succeed(t)
	f.work = "more work"
	last, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", BaseTaskID: first.ID, Inputs: json.RawMessage(`{"summary":"Go on"}`)})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, f.Intake.Store, last.ID, tasks.Succeeded)
	got := make([]string, 0, 2)
	for _, work := range f.ready(t) {
		got = append(got, work.Task.ID)
	}
	if want := []string{last.ID, alone.ID}; !slices.Equal(got, want) {
		t.Errorf("ready = %v, want %v", got, want)
	}
}

func (f *deliverFixture) ready(t *testing.T) []delivery.ReadyWork {
	t.Helper()
	list, err := f.Intake.Store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	last, err := f.Intake.Store.Deliveries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return f.ReadyToDeliver(t.Context(), list, last)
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
		<-f.Deliverer.Stopping.Done()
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

// restart returns a new hub on the state of f, as after the daemon started
// again.
func (f *deliverFixture) restart() *hub.Hub {
	return hub.New(hub.Deps{Store: f.Intake.Store, StateDir: f.Deliverer.Files.Root, Specs: hubtest.Adapters(), Workspace: gitws.New(), NewAgent: f.Runner.NewAgent})
}

// cutDelivery leaves the delivery of a new succeeded task as a crash would. An
// automatic one is announced; if merged, or if a person asked for it, the
// commit of its merge is recorded too, with the delivery workspace of its check.
func (f *deliverFixture) cutDelivery(t *testing.T, actor string, merged bool) (task tasks.Task, commit string) {
	t.Helper()
	submitted, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := f.Intake.Store.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.Runner.Run(t.Context(), claimed)
	if task, err = f.Intake.Store.Get(t.Context(), submitted.ID); err != nil {
		t.Fatal(err)
	}
	if !merged && actor == delivery.DeliveredAuto {
		return task, ""
	}
	d, err := f.PlanDelivery(t.Context(), task, client.DeliverTaskRequest{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if _, d.Commit, err = f.MergeTask(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if err := f.RecordDelivery(t.Context(), d, tasks.DeliveryStarted); err != nil {
		t.Fatal(err)
	}
	if err := d.Git.Checkout(t.Context(), f.root, f.Deliverer.Files.Delivery(task.ID), d.Commit, d.Into); err != nil {
		t.Fatal(err)
	}
	return task, d.Commit
}

func TestStartResumesAnAutomaticDelivery(t *testing.T) {
	t.Parallel()
	const integrate = `"git":{"integrate":{"into":["develop"]}}`
	for _, tt := range []struct {
		name   string
		actor  string
		merged bool
		// before runs between the two runs of the daemon; a delivery that
		// succeeds after it is on the moved target.
		before func(t *testing.T, f *deliverFixture)
		state  string
		// reason is part of the reason of a failure.
		reason string
	}{
		{name: "cut after the success", actor: delivery.DeliveredAuto, state: client.IntegrationDelivered},
		{name: "cut after the merge", actor: delivery.DeliveredAuto, merged: true, state: client.IntegrationDelivered},
		{name: "cut and the target moved", actor: delivery.DeliveredAuto, merged: true, state: client.IntegrationDelivered,
			before: func(t *testing.T, f *deliverFixture) { f.commit(t, "other", "moved") }},
		{name: "asked by a person", actor: delivery.DeliveredByOperator, state: client.IntegrationFailed, reason: "the daemon stopped"},
		{name: "rule removed meanwhile", actor: delivery.DeliveredAuto, merged: true, state: client.IntegrationFailed, reason: "integrate was removed",
			before: func(t *testing.T, f *deliverFixture) { f.publish(t, "", "") }},
		{name: "autonomy paused meanwhile", actor: delivery.DeliveredAuto, merged: true, state: client.IntegrationFailed, reason: "autonomy was paused",
			before: func(t *testing.T, f *deliverFixture) {
				if err := f.PauseAutonomy(t.Context(), "stop"); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", integrate)
			task, cut := f.cutDelivery(t, tt.actor, tt.merged)
			if tt.before != nil {
				tt.before(t, f)
			}
			tip := hubtest.RecoveryGit(t, f.root, "rev-parse", "develop")
			recorded := len(f.deliveryEvents(t, task.ID))
			hubtest.StartHub(t, f.restart())
			last := f.settled(t, task.ID)
			if last.State != tt.state || !strings.Contains(last.Reason, tt.reason) {
				t.Fatalf("delivery = %+v; want %s because %q", last, tt.state, tt.reason)
			}
			if tt.state == client.IntegrationFailed {
				if got := hubtest.RecoveryGit(t, f.root, "rev-parse", "develop"); got != tip {
					t.Errorf("develop = %s, want it untouched at %s", got, tip)
				}
				return
			}
			if got := hubtest.RecoveryGit(t, f.root, "show", "develop:shared"); got != "work" {
				t.Errorf("develop:shared = %q, want the work", got)
			}
			if got := hubtest.RecoveryGit(t, f.root, "rev-list", "--merges", "--count", "develop"); got != "1" {
				t.Errorf("develop has %s merge commits, want 1", got)
			}
			events := f.deliveryEvents(t, task.ID)
			if resumed := events[recorded]; resumed.Kind != tasks.DeliveryStarted {
				t.Errorf("event after the cut = %s, want a new start", resumed.Kind)
			} else if value, err := delivery.ReadIntegration(resumed); err != nil || value.Commit != "" {
				t.Errorf("new start = %+v, %v; want no commit", value, err)
			}
			if tt.before != nil {
				if last.Commit == cut || hubtest.RecoveryGit(t, f.root, "rev-parse", "develop^1") != tip {
					t.Errorf("merge %s on %s, want a new merge on the moved tip %s", last.Commit, cut, tip)
				}
			}
		})
	}
}

// stuckWorkspace cannot remove a workspace.
type stuckWorkspace struct{ *gitws.Workspace }

func (stuckWorkspace) Remove(context.Context, string, string) error { return errors.New("busy") }

func TestDeliveryWithAStuckWorkspaceIsNotResumed(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
	task, _ := f.cutDelivery(t, delivery.DeliveredAuto, true)
	h := f.restart()
	h.Deliverer.Workspaces = stuckWorkspace{gitws.New()}
	if resume := h.RecoverDeliveries(t.Context()); len(resume) != 0 {
		t.Fatalf("resume = %v, want none", resume)
	}
	if last := f.settled(t, task.ID); last.State != client.IntegrationFailed || !strings.Contains(last.Reason, "the daemon stopped") {
		t.Fatalf("delivery = %+v, want it failed", last)
	}
}

// runCut runs h until the check of its automatic delivery stops it, which is
// an orderly stop in the middle of the delivery. afterReady runs once h is
// ready.
func (f *deliverFixture) runCut(t *testing.T, h *hub.Hub, afterReady func()) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	f.check = func(string) int {
		stop()
		<-h.Deliverer.Stopping.Done()
		return 0
	}
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	<-h.Ready()
	if afterReady != nil {
		afterReady()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(hubtest.Wait):
		t.Fatal("the check did not stop the hub")
	}
}

func TestOrderlyStopLeavesAnAutomaticDeliveryToTheNextStart(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
	var task tasks.Task
	f.runCut(t, f.Hub, func() { task = f.succeed(t) })
	events := f.deliveryEvents(t, task.ID)
	if last := events[len(events)-1]; last.Kind != tasks.DeliveryStarted {
		t.Fatalf("last event after the stop = %s, want %s", last.Kind, tasks.DeliveryStarted)
	}
	if got := hubtest.RecoveryGit(t, f.root, "show", "develop:shared"); got != "base" {
		t.Fatalf("develop:shared = %q after the stop", got)
	}
	f.check = func(string) int { return 0 }
	hubtest.StartHub(t, f.restart())
	if last := f.settled(t, task.ID); last.State != client.IntegrationDelivered {
		t.Fatalf("delivery = %+v, want it delivered by the next start", last)
	}
	for _, event := range f.deliveryEvents(t, task.ID) {
		if event.Kind == tasks.DeliveryFailed {
			t.Errorf("a %s event was recorded", event.Kind)
		}
	}
	if got := hubtest.RecoveryGit(t, f.root, "show", "develop:shared"); got != "work" {
		t.Errorf("develop:shared = %q, want the work", got)
	}
}

func TestAnAutomaticDeliveryIsResumedThreeTimes(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
	var task tasks.Task
	f.runCut(t, f.Hub, func() { task = f.succeed(t) })
	// The check stops the daemon each time: three more starts resume it.
	for range delivery.MaxResumes {
		f.runCut(t, f.restart(), nil)
		if last, err := f.LastDelivery(t.Context(), task.ID); err != nil || last.State != client.IntegrationRunning {
			t.Fatalf("delivery = %+v, %v; want it still started", last, err)
		}
	}
	f.check = func(string) int { return 0 }
	hubtest.StartHub(t, f.restart())
	last := f.settled(t, task.ID)
	if want := "the daemon stopped 4 times during this delivery"; last.State != client.IntegrationFailed || !strings.Contains(last.Reason, want) {
		t.Fatalf("delivery = %+v, want it failed with %q", last, want)
	}
	if got := hubtest.RecoveryGit(t, f.root, "show", "develop:shared"); got != "base" {
		t.Errorf("develop:shared = %q, want it untouched", got)
	}
}

// The next task of a project starts from the tip that the resumed delivery
// leaves.
func TestNextTaskWaitsForAResumedDelivery(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
	task, _ := f.cutDelivery(t, delivery.DeliveredAuto, false)
	entered, release, started := make(chan struct{}), make(chan struct{}), make(chan string, 1)
	f.check = func(string) int {
		close(entered)
		<-release
		return 0
	}
	restarted := f.restart()
	restarted.Runner.NewAgent = func(name string, options agents.Options) (agents.Agent, error) {
		if name == checks.Adapter {
			return f.Runner.NewAgent(name, options)
		}
		return hubtest.FuncAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
			data, err := os.ReadFile(filepath.Join(step.Workspace, "shared"))
			started <- string(data)
			return agents.Result{}, err
		}), nil
	}
	hubtest.StartHub(t, restarted)
	<-restarted.Ready()
	hubtest.ReceiveParallel(t, entered)
	// The root is held while the delivery runs, and a new workspace waits.
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if err := restarted.WaitForDelivery(stopped, filepath.Join(t.TempDir(), "new"), f.root); err == nil {
		t.Error("a new workspace would start while the resumed delivery runs")
	}
	if _, _, err := restarted.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if got := hubtest.ReceiveParallel(t, started); got != "work" {
		t.Errorf("the next task started from %q, want the delivered work", got)
	}
	if last := f.settled(t, task.ID); last.State != client.IntegrationDelivered {
		t.Errorf("delivery = %+v", last)
	}
}

// DeliverInto builds a new merge when the commit of a cut attempt did not land.
func TestDeliveryDoesNotReuseTheCommitOfACutAttempt(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
	task, cut := f.cutDelivery(t, delivery.DeliveredAuto, true)
	f.commit(t, "other", "moved")
	got, err := f.DeliverInto(t.Context(), task, client.DeliverTaskRequest{}, delivery.DeliveredAuto)
	if err != nil || got.State != client.IntegrationDelivered || got.Commit == cut {
		t.Fatalf("deliverInto = %+v, %v; want a new merge instead of %s", got, err, cut)
	}
}
