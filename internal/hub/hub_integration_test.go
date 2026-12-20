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

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	"github.com/NNull13/GoWorkerAI/internal/workspaces"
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

func (deliveryWorkspace) Deliver(_ context.Context, _, _, _, base, branch string) (string, error) {
	if base != "0123abc" || !strings.HasPrefix(branch, "goworker/") {
		return "", fmt.Errorf("unexpected delivery base %q or branch %q", base, branch)
	}
	return "delivered-commit", nil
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

func (w blockedEvidenceWorkspace) Evidence(ctx context.Context, _, _, _ string) ([]byte, error) {
	close(w.entered)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.release:
		return []byte("different workspace"), nil
	}
}

func TestApprovalChecksPolicyAfterWorkspaceIO(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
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

	changed := strings.Replace(runConfig, "fake-check", "changed-check", 1)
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

func openTestStore(t *testing.T) *sqlite.Store {
	t.Helper()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func startHub(t *testing.T, h *Hub) {
	t.Helper()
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
		case <-time.After(5 * time.Second):
			t.Error("hub did not stop after cancellation")
		}
	})
	select {
	case <-h.Ready():
	case <-done:
		t.Fatalf("hub stopped before recovery: %v", runErr)
	case <-time.After(5 * time.Second):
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

func waitForStatus(t *testing.T, reader storage.Reader, id string, status tasks.Status) tasks.Task {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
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

func TestExecutorPassesTheProfilePolicyToTheAgent(t *testing.T) {
	ctx := t.Context()
	db := openTestStore(t)
	rec := recordingAgent{steps: make(chan agents.Step, 4)}
	h := New(Deps{
		Store: db, Workspace: stubWorkspace{}, StateDir: t.TempDir(), Specs: testAdapters(),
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
