package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

type checkFixWorkspace struct{ stubWorkspace }

func (checkFixWorkspace) Ensure(_ context.Context, _, path string) error {
	return os.MkdirAll(path, 0o700)
}

func (checkFixWorkspace) Evidence(_ context.Context, path, _, _ string) ([]byte, error) {
	return os.ReadFile(filepath.Join(path, "result"))
}

type checkFixAgent struct {
	calls    int
	original string
	fix      string
	entered  chan struct{}
}

func (a *checkFixAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	a.calls++
	message := "broken"
	if a.calls == 1 {
		a.original = step.Prompt
	} else {
		if step.Session != "" {
			return agents.Result{}, fmt.Errorf("fix attempt received session %q", step.Session)
		}
		message = a.fix
		prefix := a.original + "\n\nThe project check failed."
		_, suffix, _ := strings.Cut(step.Prompt, "Check output (JSON string):\n")
		var diagnostic string
		if !strings.HasPrefix(step.Prompt, prefix) || json.Unmarshal([]byte(suffix), &diagnostic) != nil ||
			len(diagnostic) > process.OutputLimit || !strings.Contains(diagnostic, "check: broken") ||
			!strings.Contains(step.Prompt, "without making unrelated changes") {
			return agents.Result{}, fmt.Errorf("unexpected fix prompt: %q", step.Prompt)
		}
		if a.entered != nil {
			close(a.entered)
			return fake.New(fake.Config{Hang: true}).Run(ctx, step, sink)
		}
	}
	if err := os.WriteFile(filepath.Join(step.Workspace, "result"), []byte(message+"\n"), 0o600); err != nil {
		return agents.Result{}, err
	}
	return fake.New(fake.Config{Message: "agent: " + message, SessionID: "fix-session"}).Run(ctx, step, sink)
}

func startCheckFixTask(t *testing.T, agent *checkFixAgent, attempts int, secondApproval bool) (*Hub, storage.Store, tasks.Task) {
	t.Helper()
	db := openTestStore(t)
	h := New(Deps{
		Store: db, Workspace: checkFixWorkspace{}, StateDir: t.TempDir(), Specs: testAdapters(),
		NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
			switch name {
			case agents.Fake:
				return agent, nil
			case checkAdapter:
				return command.New(options.Argv)
			default:
				return nil, fmt.Errorf("unexpected adapter %q", name)
			}
		},
	})
	startHub(t, h)
	cfg := strings.Replace(runConfig, `"profile":"agent"`, fmt.Sprintf(`"profile":"agent","max_fix_attempts":%d`, attempts), 1)
	cfg = strings.Replace(cfg, `"fake-check"`, `"/bin/sh","-c","printf '%04096d\n' 0; printf 'check: '; cat result; test \"$(cat result)\" = fixed"`, 1)
	if secondApproval {
		marker := `{"id":"review","type":"approval","of":["implement","verify"]}`
		cfg = strings.Replace(cfg, marker, marker+`,{"id":"second","type":"approval","of":["verify"]}`, 1)
	}
	if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return h, db, task
}

func TestCheckFixLoopReachesApprovalWithOrderedEvidence(t *testing.T) {
	ctx := t.Context()
	h, db, task := startCheckFixTask(t, &checkFixAgent{fix: "fixed"}, 2, true)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, db)
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(approval.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	wantSteps := []string{"implement", "verify", "implement", "verify"}
	wantOutput := []string{"agent: broken", "check: broken", "agent: fixed", "check: fixed"}
	if len(subject.Evidence) != len(wantSteps) || hashJSON(subject) != approval.Hash {
		t.Fatalf("subject evidence or hash = %+v", approval)
	}
	logs := make(map[string]bool)
	for i, event := range subject.Evidence {
		if event.Step != wantSteps[i] || !strings.Contains(event.Output, wantOutput[i]) || logs[event.Log] {
			t.Fatalf("evidence[%d] = %+v", i, event)
		}
		logs[event.Log] = true
		if filepath.IsAbs(event.Report) || filepath.IsAbs(event.Log) {
			t.Fatalf("evidence[%d] paths must be state-relative: %+v", i, event)
		}
		reportPath, err := h.absState(event.Report)
		if err != nil {
			t.Fatal(err)
		}
		logPath, err := h.absState(event.Log)
		if err != nil {
			t.Fatal(err)
		}
		report, err := os.ReadFile(reportPath)
		want := "broken\n"
		if i >= 2 {
			want = "fixed\n"
		}
		if err != nil || string(report) != want {
			t.Fatalf("evidence[%d] report = %q, %v, want %q", i, report, err, want)
		}
		if _, err := os.Stat(logPath); err != nil {
			t.Fatal(err)
		}
	}
	events, err := db.Events(ctx, task.ID, tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted)
	wantKinds := []tasks.EventKind{tasks.StepCompleted, tasks.CheckFailed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted, tasks.StepCompleted}
	if err != nil || len(events) != len(wantKinds) {
		t.Fatalf("step events = %+v, %v", events, err)
	}
	for i, event := range events {
		if event.Kind != wantKinds[i] || event.Step != []int{0, 1, 0, 0, 1}[i] {
			t.Fatalf("step event[%d] = %+v", i, event)
		}
	}
	if got := string(events[2].Data); got != `{"step":"implement","attempt":1}` {
		t.Fatalf("fix attempt data = %s", got)
	}
	if _, err := h.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	second := soleApproval(t, db)
	if second.ID == approval.ID || second.Hash != approval.Hash || !slices.Equal(second.Subject, approval.Subject) {
		t.Fatalf("restored subject = %s, want %s", second.Subject, approval.Subject)
	}
}

func TestCheckFixLoopExhaustionReportsLastCheck(t *testing.T) {
	_, db, task := startCheckFixTask(t, &checkFixAgent{fix: "still broken"}, 1, false)
	failed := waitForStatus(t, db, task.ID, tasks.Failed)
	if failed.Step != 1 || !strings.HasPrefix(failed.Reason, "check_failed:") ||
		!strings.Contains(failed.Reason, "check: still broken") || strings.Contains(failed.Reason, "check: broken") {
		t.Fatalf("failed task = %+v", failed)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed, tasks.FixAttemptStarted)
	if err != nil || len(events) != 3 || events[0].Kind != tasks.CheckFailed ||
		events[1].Kind != tasks.FixAttemptStarted || events[2].Kind != tasks.CheckFailed {
		t.Fatalf("retry observations = %+v, %v", events, err)
	}
	if approvals, err := db.Approvals(t.Context()); err != nil || len(approvals) != 0 {
		t.Fatalf("approvals = %+v, %v", approvals, err)
	}
}

func TestCancelDuringCheckFixLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	h, db, task := startCheckFixTask(t, &checkFixAgent{entered: entered}, 1, false)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("fix attempt did not start")
	}
	if err := h.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.Cancelled)
	events, err := db.Events(ctx, task.ID, tasks.CheckFailed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted)
	if err != nil || len(events) != 2 || events[0].Kind != tasks.CheckFailed || events[1].Kind != tasks.FixAttemptStarted {
		t.Fatalf("retry observations = %+v, %v", events, err)
	}
}
