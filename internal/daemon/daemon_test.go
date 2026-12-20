package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	gitworkspace "github.com/NNull13/GoWorkerAI/internal/workspaces/git"
)

func TestDaemonRunsInOrderAcrossApproval(t *testing.T) {
	d := startDaemonTest(t)
	revision := d.publish(t, "none", "demo", "Implement the request.")
	first := d.submit(t, "first", "first request")
	first = d.awaitTask(t, first.ID, tasks.AwaitingApproval)
	pending := d.pendingApproval(t, first.ID)
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(pending.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	if len(subject.Evidence) != 2 || subject.Evidence[0].Step != "implement" || subject.Evidence[1].Step != "check" {
		t.Fatalf("approval evidence = %+v", subject.Evidence)
	}
	if first.AttemptID != "" || first.Revision != revision.ID || pending.Hash == "" || subject.Snapshot == "" {
		t.Fatalf("task at gate = %+v, approval = %+v", first, pending)
	}

	second := d.submit(t, "second", "second request")
	if second.Seq <= first.Seq {
		t.Fatalf("first seq = %d, second seq = %d", first.Seq, second.Seq)
	}
	d.awaitTask(t, second.ID, tasks.Queued)
	events := d.events(t, second.ID)
	if len(events) != 1 || events[0].Kind != "queued" {
		t.Fatalf("events for blocked task = %+v", events)
	}

	d.call(t, http.MethodPost, "/approvals/"+pending.ID,
		decisionRequest{Approve: true, Hash: pending.Hash}, http.StatusOK, nil)
	done := d.awaitTask(t, first.ID, tasks.Succeeded)
	if done.Delivery != nil || done.Reason != "no changes to deliver" {
		t.Fatalf("unchanged task = %+v", done)
	}
	d.awaitTask(t, second.ID, tasks.AwaitingApproval)
	events = d.events(t, first.ID)
	var firstSucceeded int64
	var firstAttempts int
	for _, event := range events {
		switch event.Kind {
		case "succeeded":
			firstSucceeded = event.Seq
		case "running":
			firstAttempts++
		}
	}
	if firstSucceeded == 0 || firstAttempts != 2 {
		t.Fatalf("events for approved task = %+v", events)
	}
	var secondStarted int64
	for _, event := range d.events(t, second.ID) {
		if event.Kind == "running" {
			secondStarted = event.Seq
			break
		}
	}
	if secondStarted <= firstSucceeded {
		t.Fatalf("second task started at event %d, first task completed at event %d", secondStarted, firstSucceeded)
	}
	workspace := filepath.Join(d.state, "workspaces", first.ID)
	if _, err := os.Stat(workspace); !os.IsNotExist(err) {
		t.Fatalf("completed task workspace still exists: %v", err)
	}
}

func TestDaemonPublishCASAndIdempotency(t *testing.T) {
	d := startDaemonTest(t)
	var problem apiError
	d.call(t, http.MethodPost, "/tasks", submitRequest{
		Workflow: "demo", Project: "sandbox", Inputs: json.RawMessage(`{"issue":"original"}`), Key: "stable",
	}, http.StatusBadRequest, &problem)
	if problem.Code != "NO_ACTIVE_CONFIG" {
		t.Fatalf("missing config code = %q", problem.Code)
	}
	initial := d.publish(t, "none", "demo", "Initial instructions.")
	first := d.submit(t, "stable", "original")
	d.awaitTask(t, first.ID, tasks.AwaitingApproval)
	next := d.publish(t, initial.ID, "replacement", "Updated instructions.")
	if next.ID == initial.ID {
		t.Fatalf("publishing different configuration retained revision %q", next.ID)
	}
	d.call(t, http.MethodPost, "/config", publishRequest{
		Expected: initial.ID, Confirm: true, Config: d.manifest(t, "replacement", "Obsolete draft."),
	}, http.StatusConflict, &problem)
	if problem.Code != "REVISION_CONFLICT" {
		t.Fatalf("stale apply code = %q", problem.Code)
	}
	var active tasks.Revision
	d.call(t, http.MethodGet, "/config", nil, http.StatusOK, &active)
	if active.ID != next.ID {
		t.Fatalf("active revision = %q, want %q", active.ID, next.ID)
	}
	duplicate := d.submit(t, "stable", "original")
	if duplicate.ID != first.ID || duplicate.Seq != first.Seq || duplicate.Revision != initial.ID || !duplicate.Deduplicated {
		t.Fatalf("deduplicated task = %+v, original = %+v", duplicate, first)
	}
	d.call(t, http.MethodPost, "/tasks", submitRequest{
		Workflow: "demo", Project: "sandbox", Inputs: json.RawMessage(`{"issue":"changed"}`), Key: "stable",
	}, http.StatusConflict, &problem)
	if problem.Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("changed request code = %q", problem.Code)
	}
	var listed []tasks.Task
	d.call(t, http.MethodGet, "/tasks", nil, http.StatusOK, &listed)
	if len(listed) != 1 || listed[0].ID != first.ID {
		t.Fatalf("admitted listed = %+v", listed)
	}
}

func TestDaemonDeniesApprovalAfterWorkspaceChanges(t *testing.T) {
	d := startDaemonTest(t)
	d.publish(t, "none", "demo", "Implement the request.")
	task := d.submit(t, "evidence", "review this work")
	d.awaitTask(t, task.ID, tasks.AwaitingApproval)
	approval := d.pendingApproval(t, task.ID)
	path := filepath.Join(d.state, "workspaces", task.ID, "README.md")
	if err := os.WriteFile(path, []byte("changed after review\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var problem apiError
	d.call(t, http.MethodPost, "/approvals/"+approval.ID,
		decisionRequest{Approve: true, Hash: approval.Hash}, http.StatusConflict, &problem)
	if problem.Code != "EVIDENCE_CHANGED" {
		t.Fatalf("changed evidence code = %q", problem.Code)
	}
	var stored tasks.Approval
	d.call(t, http.MethodGet, "/approvals/"+approval.ID, nil, http.StatusOK, &stored)
	if stored.State == "approved" {
		t.Fatalf("stale approval accepted: %+v", stored)
	}
	for _, event := range d.events(t, task.ID) {
		if event.Kind == "approval_approved" || event.Kind == "succeeded" {
			t.Fatalf("task progressed after denial: %+v", event)
		}
	}
}

type daemonTestClient struct {
	*http.Client
	state string
	repo  string
	check []string
	stop  func()
}

func startDaemonTest(t *testing.T) *daemonTestClient {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := t.TempDir()
	// Use a short socket path on platforms with small Unix address limits.
	state, err := os.MkdirTemp("/tmp", "gw-daemon-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(state); err != nil {
			t.Errorf("remove test directory: %v", err)
		}
	})
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	git("init", "--quiet")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("initial contents\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "README.md")
	git("-c", "user.name=Test Operator", "-c", "user.email=operator@example.test",
		"-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Initial fixture")

	d := &daemonTestClient{state: state, repo: repo, check: []string{"/bin/test", "-f", "README.md"}}
	d.start(t)
	t.Cleanup(func() { d.stop() })
	return d
}

// start serves the state directory and waits until the control socket answers.
func (d *daemonTestClient) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var serveErr error
	go func() {
		serveErr = Serve(ctx, testDeps(d.state))
		close(done)
	}()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", SocketPath(d.state))
	}}
	d.Client = &http.Client{Transport: transport, Timeout: 5 * time.Second}
	d.stop = func() {
		cancel()
		transport.CloseIdleConnections()
		select {
		case <-done:
			if serveErr != nil {
				t.Errorf("serve: %v", serveErr)
			}
		case <-time.After(10 * time.Second):
			t.Error("daemon did not shut down")
		}
		d.stop = func() {}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			t.Fatalf("daemon stopped at startup: %v", serveErr)
		default:
		}
		response, err := d.Get("http://daemon/tasks")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("daemon never became ready")
}

// restart stops the daemon and serves the same state directory again.
func (d *daemonTestClient) restart(t *testing.T) {
	t.Helper()
	d.stop()
	d.start(t)
}

func (d *daemonTestClient) manifest(t *testing.T, workflow, instructions string) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"apiVersion": "goworker/v1",
		"projects": map[string]any{"sandbox": map[string]any{
			"root": d.repo, "check": map[string]any{"argv": d.check, "timeout": "20s"},
		}},
		"profiles": map[string]any{"fake": map[string]any{
			"adapter": "fake", "instructions": instructions, "isolation": "none", "timeout": "30s",
			"access": "read_only", "native": map[string]any{"mcp": []string{}},
		}},
		"workflows": map[string]any{workflow: map[string]any{
			"projects": []string{"sandbox"},
			"inputs":   map[string]any{"issue": map[string]any{"type": "string", "required": true, "max_bytes": 1000}},
			"steps": []map[string]any{
				{"id": "implement", "type": "agent", "profile": "fake"},
				{"id": "check", "type": "check"},
				{"id": "review", "type": "approval", "of": []string{"implement", "check"}},
			},
		}},
		"approvals": map[string]any{"timeout": "1h"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (d *daemonTestClient) publish(t *testing.T, expected, workflow, instructions string) tasks.Revision {
	t.Helper()
	var revision tasks.Revision
	d.call(t, http.MethodPost, "/config",
		publishRequest{Expected: expected, Confirm: true, Config: d.manifest(t, workflow, instructions)},
		http.StatusOK, &revision)
	if revision.ID == "" {
		t.Fatal("publication returned an empty revision")
	}
	return revision
}

func (d *daemonTestClient) submit(t *testing.T, key, issue string) tasks.Task {
	t.Helper()
	inputs, err := json.Marshal(map[string]string{"issue": issue})
	if err != nil {
		t.Fatal(err)
	}
	var task tasks.Task
	d.call(t, http.MethodPost, "/tasks", submitRequest{Workflow: "demo", Project: "sandbox", Key: key, Inputs: inputs},
		http.StatusOK, &task)
	if task.ID == "" {
		t.Fatal("submission returned an empty task ID")
	}
	return task
}

func (d *daemonTestClient) awaitTask(t *testing.T, id string, status tasks.Status) tasks.Task {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var task tasks.Task
	for time.Now().Before(deadline) {
		task = tasks.Task{}
		d.call(t, http.MethodGet, "/tasks/"+id, nil, http.StatusOK, &task)
		if task.Status == status {
			return task
		}
		switch task.Status {
		case tasks.Succeeded, tasks.Failed, tasks.Cancelled, tasks.Interrupted:
			t.Fatalf("task %s terminated as %s while waiting for %s: %s", id, task.Status, status, task.Reason)
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("task %s reached %s, want %s: %s", id, task.Status, status, task.Reason)
	return task
}

func (d *daemonTestClient) pendingApproval(t *testing.T, id string) tasks.Approval {
	t.Helper()
	var approvals []tasks.Approval
	d.call(t, http.MethodGet, "/approvals", nil, http.StatusOK, &approvals)
	if len(approvals) != 1 || approvals[0].TaskID != id || approvals[0].State != "pending" {
		t.Fatalf("pending approvals for %s = %+v", id, approvals)
	}
	return approvals[0]
}

func (d *daemonTestClient) events(t *testing.T, id string) []tasks.Event {
	t.Helper()
	var events []tasks.Event
	d.call(t, http.MethodGet, "/tasks/"+id+"/events", nil, http.StatusOK, &events)
	return events
}

func (d *daemonTestClient) call(t *testing.T, method, path string, body any, status int, result any) {
	t.Helper()
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		input = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, "http://daemon"+path, input)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := d.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s %s: status %d, want %d\n%s", method, path, response.StatusCode, status, payload)
	}
	if result != nil {
		if err := json.Unmarshal(payload, result); err != nil {
			t.Fatalf("decode %s %s: %v\n%s", method, path, err, payload)
		}
	}
}

// testDeps wires the daemon to the real adapters, as cmd/goworker does.
func testDeps(dir string) Deps {
	return Deps{
		Dir: dir,
		OpenStore: func(path string) (Store, error) {
			store, err := sqlite.Open(path)
			if err != nil {
				return nil, err
			}
			return store, nil
		},
		Workspace: gitworkspace.New(),
		NewAgent:  testRegistry().New,
		Specs:     testAdapters(),
	}
}

func TestServeRequiresDependencies(t *testing.T) {
	deps := testDeps(t.TempDir())
	deps.NewAgent = nil
	if err := Serve(context.Background(), deps); err == nil {
		t.Fatal("Serve accepted missing dependencies")
	}
}
