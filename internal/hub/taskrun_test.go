package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type checkFixWorkspace struct{ stubWorkspace }

func (checkFixWorkspace) Ensure(_ context.Context, _, path, _, _ string) (string, error) {
	return "", os.MkdirAll(path, 0o700)
}

func (checkFixWorkspace) Evidence(_ context.Context, _, path, _, _ string) ([]byte, error) {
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
	cfg := strings.Replace(runConfig, `"profile":"agent"`, fmt.Sprintf(`"profile":"agent","max_fix_attempts":%d`, attempts), 1)
	if secondApproval {
		marker := `{"id":"review","type":"approval","of":["implement","verify"]}`
		cfg = strings.Replace(cfg, marker, marker+`,{"id":"second","type":"approval","of":["verify"]}`, 1)
	}
	return startCheckFixManifest(t, agent, cfg)
}

func startCheckFixManifest(t *testing.T, agent *checkFixAgent, cfg string) (*Hub, storage.Store, tasks.Task) {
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
	cfg = strings.Replace(cfg, `"fake-check"`, `"/bin/sh","-c","printf '%04096d\n' 0; printf 'check: '; cat result; test \"$(cat result)\" = fixed"`, 1)
	if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return h, db, task
}

func TestImplicitCheckRepairsAndReachesApproval(t *testing.T) {
	const config = `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
		"profiles":{"agent":{"adapter":"fake","access":"edit"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"implement","type":"agent","profile":"agent","check":true,"max_fix_attempts":1},
			{"id":"review","type":"approval","of":["implement"]}
		]}}
	}`
	_, db, task := startCheckFixManifest(t, &checkFixAgent{fix: "fixed"}, config)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(soleApproval(t, db).Subject, &subject); err != nil {
		t.Fatal(err)
	}
	wantSteps := []string{"implement", "implement.check", "implement", "implement.check"}
	wantOutput := []string{"agent: broken", "check: broken", "agent: fixed", "check: fixed"}
	if len(subject.Evidence) != len(wantSteps) {
		t.Fatalf("evidence = %+v", subject.Evidence)
	}
	for i, step := range subject.Evidence {
		if step.Step != wantSteps[i] || !strings.Contains(step.Output, wantOutput[i]) {
			t.Fatalf("evidence[%d] = %+v", i, step)
		}
	}
}

func TestRoleStepWithoutMemberFailsBeforeResolvingProfile(t *testing.T) {
	h := New(Deps{NewAgent: func(string, agents.Options) (agents.Agent, error) {
		t.Fatal("role step reached adapter creation")
		return nil, nil
	}})
	step := workflows.Step{ID: "implement", Kind: workflows.StepAgent, Role: "editor"}
	run := stepRun{taskRun: &taskRun{hub: h}, step: step}
	_, err := run.run(t.Context())
	if err == nil || err.Error() != `step implement: no team member is assigned to role "editor"` {
		t.Fatalf("role step error = %v", err)
	}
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
		reportPath, err := h.files.Absolute(event.Report)
		if err != nil {
			t.Fatal(err)
		}
		logPath, err := h.files.Absolute(event.Log)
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
	case <-time.After(testWait):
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

const (
	incompleteReport = "Still working.\n```json\n{\"status\":\"incomplete\"}\n```"
	doneReport       = "Finished.\n```json\n{\"status\":\"done\",\"summary\":\"ok\"}\n```"
)

func TestFakeTypedReviewReachesApproval(t *testing.T) {
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reviewer":{"adapter":"fake"}},"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer","output":{"fields":[{"name":"verdict","type":"string","required":true,"max_bytes":8,"enum":["ok","fail"]},{"name":"count","type":"integer","required":true},{"name":"passed","type":"boolean","required":true}]}},{"id":"approval","type":"approval","of":["review"]}]}},"approvals":{"timeout":"1h"}}`
	db := openTestStore(t)
	h := New(Deps{Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("diff")}}, StateDir: t.TempDir(), Specs: testAdapters(), NewAgent: fakeFactory})
	startHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
}

func TestScopedCheckFixReplay(t *testing.T) {
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		data, err := testdata.ReadFile("testdata/scoped-check/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	original := []string{read("check.log"), read("fix-1-check.log"), read("fix-2-check.log")}
	direct := slices.Clone(original)
	wrapper := slices.Clone(original)
	const wrapperHeader = `argv: ["<HOME>/Documents/GoWorkerAI/.dev/agents/check.sh"]`
	for i, log := range original {
		wrapper[i] = strings.Replace(log, wrapperHeader, `argv: ["/bin/sh" "check.sh"]`, 1)
		log = strings.Replace(log, wrapperHeader, fmt.Sprintf("argv: %q", []string{goPath, "test", "-race", "./internal/agents"}), 1)
		direct[i] = strings.Replace(log, "CHECK FAILED: go test -race\n", "", 1)
	}
	changed := strings.Fields(read("changed-paths.txt"))
	for _, tt := range []struct {
		name, configArgv, context, scope string
		format                           string
		logs                             []string
		repairs                          int
		status                           tasks.Status
	}{
		{"direct replay", `"go","test","-race","./internal/agents"`, `"touches":["internal/hub/"]`, checks.ScopeOut, "", direct, 0, tasks.Failed},
		{"wrapper with automatic detection", `"/bin/sh","check.sh"`, `"touches":["internal/hub/"]`, checks.ScopeUnknown, "", wrapper, 2, tasks.Failed},
		{"wrapper with go_test and dynamic scope", `"/bin/sh","check.sh"`, `"touches_input":"paths"`, checks.ScopeUnknown, workflows.CheckFormatGoTest, wrapper, 2, tasks.Failed},
		{"scoped repair reaches approval", `"go","test","-race","./internal/agents"`, `"touches":["internal/agents/"]`, checks.ScopeIn, "", direct[:1], 1, tasks.AwaitingApproval},
	} {
		t.Run(tt.name, func(t *testing.T) {
			check := &replayCheck{logs: tt.logs}
			agent := &continueAgent{counts: make(map[string]int), script: func(_ string, n int, step agents.Step) (fake.Config, error) {
				if tt.scope == checks.ScopeIn && n > 0 && (!strings.Contains(step.Prompt, `"touches":["internal/agents/"]`) ||
					!strings.Contains(step.Prompt, "TestProbeArgv/codex") ||
					!strings.Contains(step.Prompt, "excerpt without test names")) {
					return fake.Config{}, fmt.Errorf("missing scoped repair data: %s", step.Prompt)
				}
				return fake.Config{Message: "agent report"}, nil
			}}
			db := openTestStore(t)
			h := New(Deps{
				Store: db, Workspace: scopeTestWorkspace{paths: changed}, StateDir: t.TempDir(), Specs: testAdapters(),
				NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
					if name == checkAdapter {
						return check, nil
					}
					return agent, nil
				},
			})
			startHub(t, h)
			cfg := strings.Replace(runConfig, `"fake-check"`, tt.configArgv, 1)
			cfg = strings.Replace(cfg, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":2,"context":{`+tt.context+`}`, 1)
			req := storage.Request{Workflow: "demo", Project: "repo"}
			if tt.format != "" {
				cfg = strings.Replace(cfg, `"check":{"argv":`, fmt.Sprintf(`"check":{"format":%q,"argv":`, tt.format), 1)
				cfg = strings.Replace(cfg, `"demo":{"projects":`, `"demo":{"inputs":{"paths":{"type":"string","required":true,"max_bytes":8192}},"projects":`, 1)
				req.Inputs = json.RawMessage(`{"paths":"internal/hub/\n"}`)
			}
			if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			task = waitForStatus(t, db, task.ID, tt.status)
			events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted, tasks.StepCompleted)
			if err != nil || int(check.calls.Load()) != 1+tt.repairs || len(agent.steps()) != 1+tt.repairs {
				t.Fatalf("unexpected replay: %+v, check calls %d, %v", task, check.calls.Load(), err)
			}
			if len(events) < 2 || events[0].Kind != tasks.StepCompleted || events[1].Kind != tasks.CheckFailed {
				t.Fatalf("unexpected event order: %+v", events)
			}
			var failure checkError
			if err := json.Unmarshal(events[1].Data, &failure); err != nil || failure.ScopeResult != tt.scope || failure.Report == "" {
				t.Fatalf("failure event = %+v, %v", failure, err)
			}
			switch tt.scope {
			case checks.ScopeOut:
				if len(events) != 2 || task.Step != 1 || !strings.Contains(task.Reason, "check_failed_out_of_scope: step verify; see "+failure.Log) ||
					len(failure.Failures) != 1 || !slices.Contains(failure.Failures[0].Tests, "TestProbeAntigravityHelpOnStderr") ||
					!slices.Contains(failure.Failures[0].Tests, "TestProbeArgv") {
					t.Fatalf("out-of-scope replay = %+v, %+v, %+v", task, events, failure)
				}
			case checks.ScopeIn:
				if len(events) != 5 || events[2].Kind != tasks.FixAttemptStarted || events[3].Kind != tasks.FixAttemptCompleted ||
					events[4].Kind != tasks.StepCompleted || events[4].Step != 1 {
					t.Fatalf("repair event order = %+v", events)
				}
				approval := soleApproval(t, db)
				if strings.Contains(string(approval.Subject), "scope_result") || strings.Contains(string(approval.Subject), "TestProbeArgv") {
					t.Fatalf("structured diagnostics reached approval: %s", approval.Subject)
				}
			case checks.ScopeUnknown:
				if tt.format == workflows.CheckFormatGoTest && len(failure.Failures) != 1 {
					t.Fatalf("wrapper diagnostics = %+v", failure.Failures)
				}
				last := events[len(events)-1]
				var exhausted checkError
				if last.Kind != tasks.CheckFailed || json.Unmarshal(last.Data, &exhausted) != nil || exhausted.ScopeResult != checks.ScopeUnknown {
					t.Fatalf("last event after retry exhaustion = %+v", last)
				}
			}
		})
	}
}
