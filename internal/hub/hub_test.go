package hub_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

func TestInvalidRequestsFailBeforeStorage(t *testing.T) {
	ctx := t.Context()
	h := hub.New(hub.Deps{})
	_, missingExpect := h.Publish(ctx, nil, "", false)
	_, badConfig := h.Publish(ctx, []byte("{"), "none", false)
	_, _, missingWorkflow := h.Submit(ctx, storage.Request{Project: "repo"})
	_, _, badInputs := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo", Inputs: []byte("[]")})
	_, missingReason := h.Decide(ctx, "approval", "hash", tasks.Reject, " ")
	for _, tt := range []struct {
		err  error
		kind fault.ErrorKind
	}{
		{missingExpect, fault.ExpectRequired},
		{badConfig, fault.ConfigInvalid},
		{missingWorkflow, fault.InputInvalid},
		{badInputs, fault.InputInvalid},
		{missingReason, fault.ReasonRequired},
	} {
		var failure *fault.Error
		if !errors.As(tt.err, &failure) || failure.Kind != tt.kind {
			t.Errorf("error = %v, want kind %d", tt.err, tt.kind)
		}
	}
}

func TestPublishDispatchConfirmation(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Specs: hubtest.Adapters()})
	withSlots := strings.Replace(hubtest.RunConfig, `"apiVersion"`, `"max_slots":2,"apiVersion"`, 1)
	withProject := strings.Replace(hubtest.RunConfig, `"root"`, `"max_parallel":2,"root"`, 1)
	withBoth := strings.Replace(withSlots, `"root"`, `"max_parallel":2,"root"`, 1)
	expectConfirmation := func(config, expected, changes string) {
		t.Helper()
		_, err := h.Publish(ctx, []byte(config), expected, false)
		var failure *fault.Error
		if !errors.As(err, &failure) || failure.Kind != fault.AuthorityConfirmation ||
			!strings.Contains(err.Error(), "authority changed in "+changes+";") {
			t.Fatalf("Publish = %v, want confirmation for %s", err, changes)
		}
		select {
		case <-h.Intake.Notify.Wake:
			t.Fatal("rejected publish signalled the scheduler")
		default:
		}
	}

	expectConfirmation(withSlots, "none", "dispatch/max_slots")
	expectConfirmation(withProject, "none", "dispatch/project/repo")
	expectConfirmation(withBoth, "none", "dispatch/max_slots, dispatch/project/repo")
	active, err := h.Publish(ctx, []byte(hubtest.RunConfig), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Intake.Notify.Wake:
	default:
		t.Fatal("initial publish did not signal the scheduler")
	}
	expectConfirmation(withBoth, active.ID, "dispatch/max_slots, dispatch/project/repo")
	raised, err := h.Publish(ctx, []byte(withBoth), active.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Intake.Notify.Wake:
	default:
		t.Fatal("successful publish did not signal the scheduler")
	}

	for range 2 {
		if _, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := db.Claim(ctx); err != nil {
			t.Fatalf("claim with raised limits: %v", err)
		}
	}
	if _, err := h.Publish(ctx, []byte(hubtest.RunConfig), raised.ID, true); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("confirmed shrink with live leases = %v", err)
	}
	if _, err := h.Publish(ctx, []byte(withBoth), raised.ID, false); err != nil {
		t.Fatalf("unchanged limits required confirmation: %v", err)
	}
}

func TestPublishDispatchDecreaseWithoutConfirmation(t *testing.T) {
	ctx := t.Context()
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Specs: hubtest.Adapters()})
	config := strings.Replace(hubtest.RunConfig, `"apiVersion"`, `"max_slots":2,"apiVersion"`, 1)
	config = strings.Replace(config, `"root"`, `"max_parallel":2,"root"`, 1)
	active, err := h.Publish(ctx, []byte(config), "none", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Publish(ctx, []byte(hubtest.RunConfig), active.ID, false); err != nil {
		t.Fatalf("decreasing unused limits: %v", err)
	}
}

func TestPublishReturnsSortedAuthorityChanges(t *testing.T) {
	dir := t.TempDir()
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Workspace: &hubtest.StubWorkspace{}, StateDir: dir, Specs: hubtest.Adapters(), NewAgent: hubtest.FakeFactory})
	first, err := h.Publish(t.Context(), []byte(hubtest.RunConfig), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	widened := strings.Replace(hubtest.RunConfig, `"profiles":{"agent":{"adapter":"fake"}}`, `"profiles":{"agent":{"adapter":"fake","access":"edit_and_run"}}`, 1)
	_, err = h.Publish(t.Context(), []byte(widened), first.ID, false)
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Kind != fault.AuthorityConfirmation {
		t.Fatalf("want authority confirmation, got %v", err)
	}
	if len(failure.Changes) == 0 || !slices.IsSorted(failure.Changes) || !slices.Contains(failure.Changes, "profile/agent") {
		t.Fatalf("changes %q", failure.Changes)
	}
	if !strings.Contains(failure.Error(), "--yes") {
		t.Fatalf("CLI message changed: %v", failure)
	}
}

// The three hashes below are the policy contract: approvals and pinned
// authority stored by one build must keep matching in the next. A change to
// any golden file is a deliberate, changelogged behavior change.

func goldenConfig(t *testing.T) workflows.Catalog {
	t.Helper()
	data, err := hubtest.Testdata.ReadFile("testdata/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := manifest.Parse(data, hubtest.Adapters())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestGoldenAuthorityHash(t *testing.T) {
	got, ok := authority.Of(goldenConfig(t), "sandbox", "demo")
	if !ok {
		t.Fatal("authority absent for the fixture task")
	}
	hubtest.CheckGolden(t, "authority.golden", got)
}

func fixtureSubject(snapshot string) tasks.Subject[workflows.StepEvidence] {
	return tasks.Subject[workflows.StepEvidence]{
		Policy:   "policy-fixture",
		Snapshot: snapshot,
		Evidence: []workflows.StepEvidence{
			{Step: "implement", Snapshot: "snap-1", Report: "artifacts/t1/implement.diff", Log: "artifacts/t1/implement.log", Output: "done"},
			{Step: "check", Snapshot: snapshot, Report: "artifacts/t1/check.diff", Log: "artifacts/t1/check.log"},
		},
	}
}

func TestGoldenApprovalSubject(t *testing.T) {
	subject := fixtureSubject("snap-2")
	value, err := json.Marshal(subject)
	if err != nil {
		t.Fatal(err)
	}
	hubtest.CheckGolden(t, "subject.golden.json", string(value))
	hubtest.CheckGolden(t, "subject.hash.golden", evidence.Digest(subject))
}

func TestGoldenSnapshotHash(t *testing.T) {
	ws := hubtest.StubWorkspace{Diff: []byte("diff --git a/README.md b/README.md\n+changed\n")}
	snapshot, diff, err := evidence.Worktree{Workspaces: ws, Project: "/repo", Path: "/ws", Artifacts: "/art", Base: "0123abc"}.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) == 0 {
		t.Fatal("empty diff")
	}
	hubtest.CheckGolden(t, "snapshot.golden", snapshot)
}

func TestUngrantedToolChangeLeavesApprovalValid(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Workspace: hubtest.StubWorkspace{Diff: []byte("original workspace")}, NewAgent: hubtest.FakeFactory, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
	initial := strings.Replace(hubtest.RunConfig, `"projects":`, `"tools":[{"name":"task.status","kind":"hub"}], "projects":`, 1)
	revision, err := h.Publish(ctx, []byte(initial), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.Runner.Run(ctx, task)
	approval := hubtest.SoleApproval(t, db)
	changed := strings.Replace(initial, "task.status", "task.note", 1)
	if _, err := h.Publish(ctx, []byte(changed), revision.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
		t.Fatalf("decision: %v", err)
	}
	stored, err := db.Approval(ctx, approval.ID)
	if err != nil || stored.State != tasks.Approved {
		t.Fatalf("approval: %+v, %v", stored, err)
	}
}

func TestHubRunsThroughApprovalAndRecordsDelivery(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	dir := t.TempDir()
	artifacts := filepath.Join(dir, "test-artifacts")
	ws := hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("workspace changed")}}
	h := hub.New(hub.Deps{
		Store: db, Workspace: ws, StateDir: dir, ArtifactsDir: artifacts, Specs: hubtest.Adapters(),
		Now: func() time.Time { return now },
		NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
			switch {
			case name == agents.Fake:
				return fake.New(fake.Config{Message: "implemented"}), nil
			case name == checks.Adapter && slices.Equal(options.Argv, []string{"fake-check"}):
				return fake.New(fake.Config{Message: "check passed"}), nil
			default:
				return nil, fmt.Errorf("unexpected agent %q with options %+v", name, options)
			}
		},
	})
	hubtest.StartHub(t, h)
	if _, err := h.Publish(ctx, []byte(hubtest.RunConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	req := storage.Request{Workflow: "demo", Project: "repo", Key: "once"}
	task, duplicate, err := h.Submit(ctx, req)
	if err != nil || duplicate {
		t.Fatalf("submit = %+v, duplicate %v, %v", task, duplicate, err)
	}
	retry, duplicate, err := h.Submit(ctx, req)
	if err != nil || !duplicate || retry.ID != task.ID {
		t.Fatalf("retry = %+v, duplicate %v, %v", retry, duplicate, err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, db)
	if !item.Expires.Equal(now.Add(time.Hour)) {
		t.Fatalf("approval expiry = %v", item.Expires)
	}
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(item.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	if len(subject.Evidence) != 2 || subject.Evidence[0].Output != "implemented" ||
		subject.Evidence[1].Output != "check passed" ||
		subject.Evidence[1].Report != "test-artifacts/"+task.ID+"/verify.diff" {
		t.Fatalf("approval subject = %+v", subject)
	}
	if strings.Contains(string(item.Subject), dir) {
		t.Fatalf("approval subject contains absolute state dir %q: %s", dir, item.Subject)
	}
	for _, ev := range subject.Evidence {
		if filepath.IsAbs(ev.Log) || filepath.IsAbs(ev.Report) {
			t.Fatalf("evidence paths must be state-relative: %+v", ev)
		}
	}
	decided, err := h.Decide(ctx, item.ID, item.Hash, tasks.Approve, "")
	if err != nil || decided.ID != item.ID || decided.State != tasks.Approved {
		t.Fatalf("decision = %+v, %v", decided, err)
	}
	finished := hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
	if strings.Contains(finished.Reason, dir) {
		t.Fatalf("task reason contains absolute state dir %q: %s", dir, finished.Reason)
	}
	allEvents, err := db.Events(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range allEvents {
		if strings.Contains(string(ev.Data), dir) {
			t.Fatalf("event %s contains absolute state dir %q: %s", ev.Kind, dir, ev.Data)
		}
	}
	want := tasks.Delivery{Branch: "goworker/" + task.ID, Commit: "delivered-commit"}
	if finished.Delivery == nil || *finished.Delivery != want {
		t.Fatalf("delivery = %+v, want %+v", finished.Delivery, want)
	}
	events, err := db.Events(ctx, task.ID, tasks.StepCompleted, tasks.ApprovalApproved)
	if err != nil || len(events) != 3 || events[0].Kind != tasks.StepCompleted ||
		events[1].Kind != tasks.StepCompleted || events[2].Kind != tasks.ApprovalApproved {
		t.Fatalf("filtered events = %+v, %v", events, err)
	}
}

type blockedEvidenceWorkspace struct {
	workspaces.Workspace
	entered chan struct{}
	release chan struct{}
}

func (w blockedEvidenceWorkspace) Evidence(ctx context.Context, _, _, _, _ string) ([]byte, error) {
	close(w.entered)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.release:
		return []byte("different workspace"), nil
	}
}

func TestApprovalChecksPolicyAfterWorkspaceIO(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hubtest.Wait)
	defer cancel()
	db := hubtest.OpenStore(t)
	ws := hubtest.StubWorkspace{Diff: []byte("original workspace")}
	h := hub.New(hub.Deps{Store: db, Workspace: ws, NewAgent: hubtest.FakeFactory, Specs: hubtest.Adapters(), StateDir: t.TempDir()})
	revision, err := h.Publish(ctx, []byte(hubtest.RunConfig), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h.Runner.Run(ctx, task)
	item := hubtest.SoleApproval(t, db)

	blocked := blockedEvidenceWorkspace{Workspace: ws, entered: make(chan struct{}), release: make(chan struct{})}
	h.Approvals.Workspaces = blocked
	decision := make(chan error, 1)
	go func() {
		_, err := h.Decide(ctx, item.ID, item.Hash, tasks.Approve, "")
		decision <- err
	}()
	select {
	case <-blocked.entered:
	case <-ctx.Done():
		t.Fatal("approval did not reach workspace evidence")
	}

	changed := strings.Replace(hubtest.RunConfig, `"root":"/repo"`, `"root":"/moved"`, 1)
	published := make(chan error, 1)
	go func() {
		_, err := h.Publish(ctx, []byte(changed), revision.ID, true)
		published <- err
	}()
	select {
	case err := <-published:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("publication was blocked by workspace evidence")
	}
	close(blocked.release)
	select {
	case err := <-decision:
		var failure *fault.Error
		if !errors.As(err, &failure) || failure.Kind != fault.PolicyChanged {
			t.Fatalf("decision error = %v, want changed policy", err)
		}
	case <-ctx.Done():
		t.Fatal("approval did not finish")
	}
	stored, err := db.Approval(ctx, item.ID)
	if err != nil || stored.State != tasks.Superseded {
		t.Fatalf("approval = %+v, %v", stored, err)
	}
}

func TestExecutorPassesTheProfilePolicyToTheAgent(t *testing.T) {
	ctx := t.Context()
	db := hubtest.OpenStore(t)
	rec := hubtest.RecordingAgent{Steps: make(chan agents.Step, 4)}
	h := hub.New(hub.Deps{
		Store: db, Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("original")}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == agents.Fake || name == checks.Adapter {
				return rec, nil
			}
			return nil, fmt.Errorf("unexpected agent %q", name)
		},
	})
	hubtest.StartHub(t, h)
	config := strings.Replace(hubtest.RunConfig, `"profiles":{"agent":{"adapter":"fake"}}`,
		`"profiles":{"agent":{"adapter":"fake","access":"edit_and_run","network":true}}`, 1)
	if _, err := h.Publish(ctx, []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo", Key: "policy"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	agent, check := <-rec.Steps, <-rec.Steps
	if agent.Access != workflows.AccessEditAndRun || !agent.Network {
		t.Errorf("agent step = access %q network %t, want edit_and_run with network", agent.Access, agent.Network)
	}
	if check.Access != "" || check.Network {
		t.Errorf("check step carries a policy: %+v", check)
	}
}

type completionWorkspace struct {
	workspaces.Workspace
	removed bool
}

func (w *completionWorkspace) Remove(context.Context, string, string) error {
	w.removed = true
	return nil
}

func TestCompleteUnsuccessfulTasksSkipsDelivery(t *testing.T) {
	for _, status := range []tasks.Status{tasks.Failed, tasks.Cancelled, tasks.Interrupted} {
		t.Run(string(status), func(t *testing.T) {
			ctx := context.Background()
			db, err := sqlite.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: hubtest.Signature}); err != nil {
				t.Fatal(err)
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			ws := &completionWorkspace{}
			s := hub.New(hub.Deps{Store: db, Workspace: ws, StateDir: t.TempDir()})
			s.Complete(task, "project", status, errors.New("test failure"))
			if want := status != tasks.Interrupted; ws.removed != want {
				t.Errorf("removed worktree = %v, want %v", ws.removed, want)
			}
			finished, err := db.Get(ctx, task.ID)
			if err != nil || finished.Status != status || finished.Delivery != nil || finished.Reason != "test failure" {
				t.Fatalf("finished task = %+v, %v", finished, err)
			}
		})
	}
}
