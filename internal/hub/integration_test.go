package hub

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
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

const runConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"agent"},
		{"id":"verify","type":"check"},
		{"id":"review","type":"approval","of":["implement","verify"]}
	]}},
	"approvals":{"timeout":"1h"}
}`

type deliveryWorkspace struct{ stubWorkspace }

func (deliveryWorkspace) Deliver(_ context.Context, _, _, _, base, branch, _ string) (name, commit string, err error) {
	if base != "0123abc" || !strings.HasPrefix(branch, "goworker/") {
		return "", "", fmt.Errorf("unexpected delivery base %q or branch %q", base, branch)
	}
	return branch, "delivered-commit", nil
}

func TestHubRunsThroughApprovalAndRecordsDelivery(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	dir := t.TempDir()
	artifacts := filepath.Join(dir, "test-artifacts")
	ws := deliveryWorkspace{stubWorkspace{diff: []byte("workspace changed")}}
	h := New(Deps{
		Store: db, Workspace: ws, StateDir: dir, ArtifactsDir: artifacts, Specs: testAdapters(),
		Now: func() time.Time { return now },
		NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
			switch {
			case name == agents.Fake:
				return fake.New(fake.Config{Message: "implemented"}), nil
			case name == checkAdapter && slices.Equal(options.Argv, []string{"fake-check"}):
				return fake.New(fake.Config{Message: "check passed"}), nil
			default:
				return nil, fmt.Errorf("unexpected agent %q with options %+v", name, options)
			}
		},
	})
	startHub(t, h)
	if _, err := h.Publish(ctx, []byte(runConfig), "none", false); err != nil {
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
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	item := soleApproval(t, db)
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
	finished := waitForStatus(t, db, task.ID, tasks.Succeeded)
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
	ctx, cancel := context.WithTimeout(t.Context(), testWait)
	defer cancel()
	db := openTestStore(t)
	ws := stubWorkspace{diff: []byte("original workspace")}
	h := New(Deps{Store: db, Workspace: ws, NewAgent: fakeFactory, Specs: testAdapters(), StateDir: t.TempDir()})
	revision, err := h.Publish(ctx, []byte(runConfig), "none", false)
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
	h.run(ctx, task)
	item := soleApproval(t, db)

	blocked := blockedEvidenceWorkspace{Workspace: ws, entered: make(chan struct{}), release: make(chan struct{})}
	h.ws = blocked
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

	changed := strings.Replace(runConfig, `"root":"/repo"`, `"root":"/moved"`, 1)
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
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != PolicyChanged {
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
	db := openTestStore(t)
	rec := recordingAgent{steps: make(chan agents.Step, 4)}
	h := New(Deps{
		Store: db, Workspace: &acceptanceWorkspace{diff: []byte("original")}, StateDir: t.TempDir(), Specs: testAdapters(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == agents.Fake || name == checkAdapter {
				return rec, nil
			}
			return nil, fmt.Errorf("unexpected agent %q", name)
		},
	})
	startHub(t, h)
	config := strings.Replace(runConfig, `"profiles":{"agent":{"adapter":"fake"}}`,
		`"profiles":{"agent":{"adapter":"fake","access":"edit_and_run","network":true}}`, 1)
	if _, err := h.Publish(ctx, []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(ctx, storage.Request{Workflow: "demo", Project: "repo", Key: "policy"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	agent, check := <-rec.steps, <-rec.steps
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
			if _, err = db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: testSignature}); err != nil {
				t.Fatal(err)
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			ws := &completionWorkspace{}
			s := New(Deps{Store: db, Workspace: ws, StateDir: t.TempDir()})
			s.complete(task, "project", status, errors.New("test failure"))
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
