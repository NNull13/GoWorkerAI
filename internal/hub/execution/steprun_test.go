package execution_test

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestEmptyEditFailsBeforeApproval(t *testing.T) {
	c := startContinueHubEmptyDiff(t, hubtest.ContinueConfig(0, ""), hubtest.Sequence(hubtest.Reply(hubtest.DoneReport, "s", 1)))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "no_changes: the agent made no changes") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.WantReason(t, task.ID, "no_changes")
}

func TestAllowEmptyLetsAnEmptyEditReachApproval(t *testing.T) {
	config := strings.Replace(hubtest.ContinueConfig(0, ""), `"prompt":"Implement.",`, `"prompt":"Implement.","allow_empty":true,`, 1)
	c := startContinueHubEmptyDiff(t, config, hubtest.Sequence(hubtest.Reply(hubtest.DoneReport, "s", 1)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
}

func TestIncompleteAfterMaxContinuationsRecordsTheReason(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(1, ""), hubtest.Sequence(hubtest.Reply(hubtest.IncompleteReport, "s", 1), hubtest.Reply(hubtest.IncompleteReport, "s", 1)))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.WantReason(t, task.ID, "incomplete")
}

func TestIncompleteHandoffWithoutBudgetFails(t *testing.T) {
	partial := "Partial.\n```json\n{\"status\":\"incomplete\",\"summary\":\"half\"}\n```"
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(0, ""), hubtest.Sequence(hubtest.Reply(partial, "s", 1)))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.WantReason(t, task.ID, "incomplete")
}

func TestEmptyEditFailsWithDirectDelivery(t *testing.T) {
	config := strings.Replace(hubtest.ContinueConfig(0, ""), `,
		{"id":"review","type":"approval","of":["implement"]}`, "", 1)
	if config == hubtest.ContinueConfig(0, "") {
		t.Fatal("approval step not removed")
	}
	c := startContinueHubEmptyDiff(t, config, hubtest.Sequence(hubtest.Reply(hubtest.DoneReport, "s", 1)))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "no_changes:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.WantReason(t, task.ID, "no_changes")
}

func TestNormalEditStillReachesApproval(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(0, ""), hubtest.Sequence(hubtest.Reply(hubtest.DoneReport, "s", 1)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	if got := c.EventCount(t, task.ID, tasks.AgentError); got != 0 {
		t.Errorf("agent_error events = %d, want 0", got)
	}
}

// statusOnly is the documented bare reply of an unfinished step.
const statusOnly = "Not done.\n```json\n{\"status\":\"incomplete\"}\n```"

func TestStatusOnlyIncompleteWithoutBudgetKeepsTheReason(t *testing.T) {
	// The schema also requires summary, which the bare reply does not carry.
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(0, ""), hubtest.Sequence(hubtest.Reply(statusOnly, "s", 1)))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	c.WantReason(t, task.ID, "incomplete")
}

func TestReadOnlyStepKeepsItsOwnIncompleteStatus(t *testing.T) {
	config := strings.Replace(hubtest.ContinueConfig(0, ""), `"access":"edit"`, `"access":"read_only"`, 1)
	if config == hubtest.ContinueConfig(0, "") {
		t.Fatal("access not replaced")
	}
	for name, report := range map[string]string{
		"bare":      statusOnly,
		"with_data": "Findings.\n```json\n{\"status\":\"incomplete\",\"summary\":\"half\"}\n```",
	} {
		t.Run(name, func(t *testing.T) {
			c := startContinueHubEmptyDiff(t, config, hubtest.Sequence(hubtest.Reply(report, "s", 1)))
			task := c.SubmitTask(t, "repo")
			if name == "bare" {
				// Without the completion protocol the schema still decides validity.
				hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
				return
			}
			hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
			if got := c.EventCount(t, task.ID, tasks.AgentError); got != 0 {
				t.Errorf("agent_error events = %d, want 0", got)
			}
		})
	}
}

// partialHandoff is a schema-valid unfinished handoff: status incomplete with
// the required summary.
const partialHandoff = "Partial.\n```json\n{\"status\":\"incomplete\",\"summary\":\"half\"}\n```"

func TestSchemaValidIncompleteHandoffUsesTheContinuationBudget(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), hubtest.Sequence(
		hubtest.Reply(partialHandoff, "s", 1), hubtest.Reply(partialHandoff, "s", 1), hubtest.Reply(partialHandoff, "s", 1)))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	if got := len(c.Agent.Steps()); got != 3 {
		t.Errorf("invocations = %d, want 3", got)
	}
	if got := len(c.Continued(t, task.ID)); got != 2 {
		t.Errorf("step_continued events = %d, want 2", got)
	}
	c.WantReason(t, task.ID, "incomplete")
	if approvals, err := c.Db.Approvals(t.Context()); err != nil || len(approvals) != 0 {
		t.Errorf("approvals = %+v, %v", approvals, err)
	}
}

func TestSchemaValidIncompleteHandoffCanFinishAfterContinuing(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), hubtest.Sequence(hubtest.Reply(partialHandoff, "s", 1), hubtest.Reply(hubtest.DoneReport, "s", 1)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	if got := len(c.Continued(t, task.ID)); got != 1 {
		t.Errorf("step_continued events = %d, want 1", got)
	}
}

func TestStatusOnlyShortcutKeepsHandoffLimitsAndStrictParsing(t *testing.T) {
	padded := "```json\n{\"status\":\"incomplete\"" + strings.Repeat(" ", workflows.DefaultHandoffBytes) + "}\n```"
	duplicate := "```json\n{\"status\":\"incomplete\",\"status\":\"incomplete\"}\n```"
	for _, budget := range []int{0, 2} {
		for name, tt := range map[string]struct{ report, reason string }{
			"oversized": {padded, "handoff exceeds"},
			"duplicate": {duplicate, "handoff invalid"},
		} {
			t.Run(fmt.Sprintf("%s/budget %d", name, budget), func(t *testing.T) {
				c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(budget, ""), hubtest.Sequence(hubtest.Reply(tt.report, "s", 1), hubtest.Reply(tt.report, "other", 1)))
				task := c.SubmitTask(t, "repo")
				failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
				if !strings.HasPrefix(failed.Reason, tt.reason) {
					t.Fatalf("reason = %q, want prefix %q", failed.Reason, tt.reason)
				}
				if got := len(c.Continued(t, task.ID)); got != 0 {
					t.Errorf("step_continued events = %d, want 0", got)
				}
			})
		}
	}
}

func TestProjectWithoutACheckLeavesItOut(t *testing.T) {
	t.Parallel()
	p := newSetupProject(t, "edit_and_run", "true")
	docs := t.TempDir()
	hubtest.RecoveryGit(t, docs, "init", "-q", "-b", "develop")
	hubtest.RecoveryGit(t, docs, "-c", "user.name=Docs Test", "-c", "user.email=docs@example.test", "commit", "-q", "--allow-empty", "-m", "start")
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":%q,"check":{"argv":["sh","-c",%q]}},"docs":{"root":%q}},
		"profiles":{"agent":{"adapter":"fake","access":"edit_and_run"}},
		"workflows":{"demo":{"projects":["repo","docs"],"steps":[{"id":"write","type":"agent","profile":"agent","check":true},{"id":"gate","type":"approval","of":["write"]}]}}}`,
		p.root, "echo check >> '"+p.runs+"'", docs)
	active, err := p.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(t.Context(), []byte(config), active.ID, true); err != nil {
		t.Fatal(err)
	}
	task, _, err := p.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	gate := hubtest.WaitForApprovals(t, p.db, 1)[0]
	p.wantRuns(t, "agent")
	hubtest.WaitForEvents(t, p.db, task.ID, tasks.StepSkipped, 1)
	if passed, err := p.db.Events(t.Context(), task.ID, tasks.CheckPassed); err != nil || len(passed) != 0 {
		t.Fatalf("check_passed events = %v, %v; nothing was checked", passed, err)
	}
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(gate.Subject, &subject); err != nil || len(subject.Evidence) != 1 || subject.Evidence[0].Step != "write" {
		t.Fatalf("evidence = %+v, %v; want only the agent step", subject.Evidence, err)
	}
	if !strings.Contains(string(subject.Risk), "no check") {
		t.Errorf("risk = %s; want that no check passed", subject.Risk)
	}
	// The next round leaves the check out too.
	if _, err := p.RequestChanges(t.Context(), gate.ID, gate.Hash, "again"); err != nil {
		t.Fatal(err)
	}
	gate = hubtest.NextApproval(t, p.db, gate.ID)
	p.wantRuns(t, "agent,agent")
	if _, err := p.Decide(t.Context(), gate.ID, gate.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, p.db, task.ID, tasks.Succeeded)

	if _, _, err := p.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForApprovals(t, p.db, 1)
	p.wantRuns(t, "agent,agent,agent,check")
}

// TestLegacyReservedToolEnvironment covers an upgrade from a release that let
// tool environments name GOWORKER_STATE_DIR: the stored revision stays
// readable, the runtime withholds the reserved entries, and the operator can
// publish a corrected revision over it.
func TestLegacyReservedToolEnvironment(t *testing.T) {
	ctx := t.Context()
	stateDir := t.TempDir()
	t.Setenv("GOWORKER_STATE_DIR", stateDir)
	t.Setenv("GOWORKER_TEST_KEEP", "kept-value")
	tool := func(env string) string {
		return strings.Replace(hubtest.RunConfig, `"projects":`, `"tools":[{"name":"legacy","kind":"mcp","command":"/bin/server","protocol_version":"2025-06-18","mode":"direct","expose":["read"],"effect":false,"env":{`+env+`}}],
	"projects":`, 1)
	}
	legacy := strings.Replace(tool(`"TOKEN":"env:GOWORKER_STATE_DIR","GOWORKER_STATE_DIR":"env:HOME","KEEP":"env:GOWORKER_TEST_KEEP"`), `{"adapter":"fake"}`, `{"adapter":"fake","tools":["legacy"]}`, 1)
	corrected := strings.Replace(tool(`"KEEP":"env:GOWORKER_TEST_KEEP"`), `{"adapter":"fake"}`, `{"adapter":"fake","tools":["legacy"]}`, 1)

	db := hubtest.OpenStore(t)
	capture := &mcpCaptureAgent{}
	h := hub.New(hub.Deps{Store: db, StateDir: stateDir, Specs: hubtest.Adapters(), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})

	// New publications may not name the reserved variable.
	var failure *fault.Error
	if _, err := h.Publish(ctx, []byte(legacy), "none", true); !errors.As(err, &failure) || failure.Kind != fault.ConfigInvalid || !strings.Contains(err.Error(), "GOWORKER_STATE_DIR is reserved") {
		t.Fatalf("publishing the reserved variable: %v", err)
	}
	// A revision stored by an earlier release bypassed that rule.
	if _, err := manifest.Parse([]byte(legacy), hubtest.Adapters()); err != nil {
		t.Fatalf("stored legacy revision is unreadable: %v", err)
	}
	active, err := db.Publish(ctx, "none", []byte(legacy), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := h.Catalog(active)
	if err != nil {
		t.Fatalf("load legacy revision: %v", err)
	}

	stream := &output.Step{Attempt: &output.Attempt{Recorder: h.Runner.Recorder}}
	if _, err := hubtest.RunAgentStep(t, h, cfg, workflows.Step{ID: "implement", Kind: workflows.StepAgent, Profile: "agent"}, stream); err == nil {
		t.Fatal("expected capture error")
	}
	want := []agents.MCPServer{{Name: "legacy", Command: "/bin/server", Env: []string{"KEEP=kept-value"}}}
	if !reflect.DeepEqual(capture.step.MCPServers, want) {
		t.Fatalf("servers = %#v, want %#v", capture.step.MCPServers, want)
	}

	revision, err := h.Publish(ctx, []byte(corrected), active.ID, false)
	if errors.As(err, &failure) && failure.Kind == fault.AuthorityConfirmation {
		revision, err = h.Publish(ctx, []byte(corrected), active.ID, true)
	}
	if err != nil {
		t.Fatalf("publish corrected revision: %v", err)
	}
	if current, err := db.Active(ctx); err != nil || current.ID != revision.ID || current.ID == active.ID {
		t.Fatalf("active = %+v, %v; want %s", current, err, revision.ID)
	}
}

// startContinueHubEmptyDiff is StartContinueHub with an empty workspace diff.
func startContinueHubEmptyDiff(t *testing.T, config string, script hubtest.InvocationScript) *hubtest.ContinueHub {
	t.Helper()
	return hubtest.StartContinueHubOn(t, config, script, "", func(db storage.Store) storage.Store { return db })
}

func TestIncompleteReportContinuesTheSameSessionUntilDone(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), hubtest.Sequence(
		hubtest.Reply(hubtest.IncompleteReport, "sess-a", 1), hubtest.Reply(hubtest.IncompleteReport, "sess-a", 10), hubtest.Reply(hubtest.DoneReport, "sess-a", 100)))
	task := c.SubmitTask(t, "repo")
	approval := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 3 {
		t.Fatalf("invocations = %d, want 3", len(calls))
	}
	if !strings.Contains(calls[0].Prompt, `"status":"done"`) || calls[0].Session != "" || !calls[0].PersistSession {
		t.Fatalf("first invocation = %+v", calls[0])
	}
	for i, call := range calls[1:] {
		if call.Prompt != prompts.Continuation || call.Session != "sess-a" || !call.PersistSession || call.Workspace != calls[0].Workspace {
			t.Fatalf("continuation %d = %+v", i+1, call)
		}
	}
	for i, name := range []string{"implement.log", "implement.2.log", "implement.3.log"} {
		if filepath.Base(calls[i].LogPath) != name {
			t.Errorf("log %d = %s, want %s", i, calls[i].LogPath, name)
		}
		if _, err := os.Stat(calls[i].LogPath); err != nil {
			t.Error(err)
		}
	}
	if approval.SessionID != "" {
		t.Errorf("continuation session leaked into the task: %q", approval.SessionID)
	}
	if got := c.EventCount(t, task.ID, tasks.StepCompleted); got != 1 {
		t.Errorf("step_completed events = %d, want 1", got)
	}
	events := c.Continued(t, task.ID)
	if len(events) != 2 {
		t.Fatalf("step_continued events = %+v", events)
	}
	want := `{"step":"implement","profile":"dev","provider":"fake","ordinal":2,"fix_attempt":0,"previous_log":"artifacts/` + task.ID + `/implement.2.log"}`
	if string(events[1].Data) != want || strings.Contains(string(events[0].Data), "sess-a") {
		t.Errorf("second event = %s, want %s", events[1].Data, want)
	}
	if got := c.Tokens(t, task.ID); got != 111 {
		t.Errorf("tokens in = %d, want 111 (one usage row per invocation)", got)
	}
	if got := soleApprovalSubject(t, c.Db); !strings.Contains(got, `"handoff":true`) {
		t.Errorf("approval evidence = %s", got)
	}
}

func soleApprovalSubject(t *testing.T, db storage.Reader) string {
	t.Helper()
	return string(hubtest.SoleApproval(t, db).Subject)
}

func TestContinuationBudgetExhaustionFailsWithUsage(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(1, ""), hubtest.Sequence(hubtest.Reply(hubtest.IncompleteReport, "s", 1), hubtest.Reply(hubtest.IncompleteReport, "s", 10)))
	task := c.SubmitTask(t, "repo")
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") {
		t.Fatalf("reason = %q", failed.Reason)
	}
	if got := len(c.Agent.Steps()); got != 2 {
		t.Errorf("invocations = %d, want 2", got)
	}
	if got := len(c.Continued(t, task.ID)); got != 1 {
		t.Errorf("step_continued events = %d, want 1", got)
	}
	if got := c.Tokens(t, task.ID); got != 11 {
		t.Errorf("tokens in = %d, want 11 (the final invocation reaches Finish)", got)
	}
	if approvals, err := c.Db.Approvals(t.Context()); err != nil || len(approvals) != 0 || c.EventCount(t, task.ID, tasks.StepCompleted) != 0 {
		t.Errorf("approvals = %+v, %v", approvals, err)
	}
}

func TestInvalidReportsNeverContinue(t *testing.T) {
	for name, report := range map[string]string{
		"incomplete with undeclared field": "```json\n{\"status\":\"incomplete\",\"note\":\"x\"}\n```",
		"no json":                          "all done, trust me",
		"done without required field":      "```json\n{\"status\":\"done\"}\n```",
		"unknown status":                   "```json\n{\"status\":\"later\",\"summary\":\"x\"}\n```",
	} {
		t.Run(name, func(t *testing.T) {
			c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), hubtest.Sequence(hubtest.Reply(report, "s", 1), hubtest.Reply(report, "other", 1)))
			task := c.SubmitTask(t, "repo")
			failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
			if !strings.HasPrefix(failed.Reason, "handoff invalid") {
				t.Fatalf("reason = %q", failed.Reason)
			}
			// The agent is asked for its answer once more, and no more than once.
			if len(c.Agent.Steps()) != 2 || len(c.Continued(t, task.ID)) != 0 || c.Tokens(t, task.ID) != 2 {
				t.Fatalf("invocations = %d, continued = %d, tokens = %d", len(c.Agent.Steps()), len(c.Continued(t, task.ID)), c.Tokens(t, task.ID))
			}
		})
	}
}

func TestMalformedAnswerIsAskedForAgain(t *testing.T) {
	t.Parallel()
	report := "The work is done.\n```json\n{\"status\":\"done\",\"summary\":\"ok}\n```"
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), hubtest.Sequence(hubtest.Reply(report, "s", 1), hubtest.Reply(hubtest.DoneReport, "other", 1)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	steps := c.Agent.Steps()
	if len(steps) != 2 || c.Tokens(t, task.ID) != 2 {
		t.Fatalf("invocations = %d, tokens = %d", len(steps), c.Tokens(t, task.ID))
	}
	again := steps[1]
	if !strings.Contains(again.Prompt, "The work is done.") || !strings.Contains(again.Prompt, "handoff invalid") || again.Session != "" || again.PersistSession || len(again.Env) != 0 {
		t.Fatalf("second step = %+v", again)
	}
	if steps[0].Rules != "use tabs" || again.Rules != "" {
		t.Errorf("project rules = %q, then %q: only the work needs them", steps[0].Rules, again.Rules)
	}
}

func TestContinuationNeedsTheReportedSession(t *testing.T) {
	for name, tt := range map[string]struct {
		script hubtest.InvocationScript
		calls  int
	}{
		"missing":  {hubtest.Sequence(hubtest.Reply(hubtest.IncompleteReport, "", 1)), 1},
		"replaced": {hubtest.Sequence(hubtest.Reply(hubtest.IncompleteReport, "sess-a", 1), hubtest.Reply(hubtest.IncompleteReport, "sess-b", 10)), 2},
	} {
		t.Run(name, func(t *testing.T) {
			c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(3, ""), tt.script)
			task := c.SubmitTask(t, "repo")
			failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
			if !strings.HasPrefix(failed.Reason, "continuation_session_unavailable:") || len(c.Agent.Steps()) != tt.calls {
				t.Fatalf("reason = %q after %d invocations", failed.Reason, len(c.Agent.Steps()))
			}
			if got := len(c.Continued(t, task.ID)); got != tt.calls-1 {
				t.Errorf("step_continued events = %d", got)
			}
		})
	}
}

func TestResumeWithoutReportedSessionKeepsTheExplicitID(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), hubtest.Sequence(
		hubtest.Reply(hubtest.IncompleteReport, "sess-a", 1), hubtest.Reply(hubtest.IncompleteReport, "", 10), hubtest.Reply(hubtest.DoneReport, "", 100)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 3 || calls[1].Session != "sess-a" || calls[2].Session != "sess-a" {
		t.Fatalf("sessions = %+v", calls)
	}
}

func TestOrdinaryFailuresDoNotContinue(t *testing.T) {
	for name, tt := range map[string]struct {
		config string
		script hubtest.InvocationScript
		reason string
	}{
		"nonzero exit": {hubtest.ContinueConfig(2, ""), func(string, int, agents.Step) (fake.Config, error) {
			cfg := hubtest.Reply(hubtest.IncompleteReport, "s", 1)
			cfg.ExitCode, cfg.Failure = 3, "API Error: overloaded"
			return cfg, nil
		}, "step implement failed with exit status 3; see artifacts/t_0001/implement.log\nAPI Error: overloaded"},
		"turn limit": {hubtest.ContinueConfig(2, `,"max_turns":2`), func(string, int, agents.Step) (fake.Config, error) {
			return fake.Config{}, errors.New("claude: maximum number of turns reached")
		}, "maximum number of turns"},
		"output cap": {hubtest.ContinueConfig(2, `,"max_output_bytes":1024`), func(string, int, agents.Step) (fake.Config, error) {
			cfg := hubtest.Reply(hubtest.IncompleteReport, "s", 1)
			cfg.Events = []agents.Event{{Kind: agents.EventMessage, Text: strings.Repeat("x", 2048)}}
			return cfg, nil
		}, "output limit reached"},
	} {
		t.Run(name, func(t *testing.T) {
			c := hubtest.StartContinueHub(t, tt.config, tt.script)
			task := c.SubmitTask(t, "repo")
			failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
			if !strings.Contains(failed.Reason, tt.reason) || len(c.Agent.Steps()) != 1 || len(c.Continued(t, task.ID)) != 0 {
				t.Fatalf("reason = %q, invocations = %d", failed.Reason, len(c.Agent.Steps()))
			}
		})
	}
}

func TestCancellationDuringContinuationStopsTheTask(t *testing.T) {
	entered := make(chan struct{})
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n == 0 {
			return hubtest.Reply(hubtest.IncompleteReport, "s", 1), nil
		}
		close(entered)
		cfg := hubtest.Reply(hubtest.IncompleteReport, "s", 10)
		cfg.Hang = true
		return cfg, nil
	})
	task := c.SubmitTask(t, "repo")
	select {
	case <-entered:
	case <-time.After(hubtest.Wait):
		t.Fatal("continuation never started")
	}
	if err := c.Cancel(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Cancelled)
	if got := len(c.Agent.Steps()); got != 2 || c.EventCount(t, task.ID, tasks.StepCompleted) != 0 {
		t.Fatalf("invocations = %d", got)
	}
}

func TestCancelRequestedBetweenInvocationsBlocksTheContinuation(t *testing.T) {
	var c *hubtest.ContinueHub
	c = hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), func(id string, _ int, _ agents.Step) (fake.Config, error) {
		if err := c.Db.Cancel(context.Background(), id); err != nil {
			return fake.Config{}, err
		}
		return hubtest.Reply(hubtest.IncompleteReport, "s", 1), nil
	})
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Cancelled)
	if len(c.Agent.Steps()) != 1 || len(c.Continued(t, task.ID)) != 0 || c.Tokens(t, task.ID) != 1 {
		t.Fatalf("invocations = %d, continued = %d", len(c.Agent.Steps()), len(c.Continued(t, task.ID)))
	}
}

func TestPolicyChangeBetweenInvocationsHoldsTheContinuation(t *testing.T) {
	var c *hubtest.ContinueHub
	c = hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), func(string, int, agents.Step) (fake.Config, error) {
		active, err := c.Db.Active(context.Background())
		if err != nil {
			return fake.Config{}, err
		}
		changed := strings.Replace(hubtest.ContinueConfig(2, ""), `"root":"/repo"`, `"root":"/moved"`, 1)
		if _, err := c.Publish(context.Background(), []byte(changed), active.ID, true); err != nil {
			return fake.Config{}, err
		}
		return hubtest.Reply(hubtest.IncompleteReport, "s", 1), nil
	})
	task := c.SubmitTask(t, "repo")
	held := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if held.Reason != tasks.PauseConfigChanged || len(c.Agent.Steps()) != 1 || len(c.Continued(t, task.ID)) != 0 {
		t.Fatalf("reason = %q, invocations = %d", held.Reason, len(c.Agent.Steps()))
	}
}

func TestQuotaDuringContinuationRestartsFreshFromTheCursor(t *testing.T) {
	resumeAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(1, ""), hubtest.Sequence(
		hubtest.Reply(hubtest.IncompleteReport, "sess-a", 1),
		func() fake.Config {
			cfg := hubtest.Reply(hubtest.IncompleteReport, "sess-a", 10)
			cfg.Quota = &agents.QuotaError{ResumeAt: resumeAt, Message: "weekly limit"}
			return cfg
		}(),
		hubtest.Reply(hubtest.DoneReport, "sess-b", 100)))
	task := c.SubmitTask(t, "repo")
	paused := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if paused.SessionID != "" || len(c.Continued(t, task.ID)) != 1 {
		t.Fatalf("paused = %+v, continued = %d", paused, len(c.Continued(t, task.ID)))
	}
	c.Clock.Advance(3 * time.Hour)
	c.Intake.Notify.Signal()
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 3 || calls[2].Prompt != prompts.ModelFallbackPreamble+calls[0].Prompt || calls[2].Session != "" || !calls[2].PersistSession {
		t.Fatalf("restart = %+v", calls)
	}
	if got := len(c.Continued(t, task.ID)); got != 1 {
		t.Errorf("step_continued events = %d, want 1", got)
	}
	if got := c.Tokens(t, task.ID); got != 111 {
		t.Errorf("tokens in = %d, want 111", got)
	}
}

func TestBudgetSurvivesAQuotaPauseAcrossAttempts(t *testing.T) {
	resumeAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	quota := hubtest.Reply(hubtest.IncompleteReport, "s", 10)
	quota.Quota = &agents.QuotaError{ResumeAt: resumeAt, Message: "weekly limit"}
	// The first attempt spends the only continuation, then hits the limit.
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(1, ""), hubtest.Sequence(
		hubtest.Reply(hubtest.IncompleteReport, "a", 1), quota, hubtest.Reply(hubtest.IncompleteReport, "b", 100)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	c.Clock.Advance(3 * time.Hour)
	c.Intake.Notify.Signal()
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	if !strings.HasPrefix(failed.Reason, "incomplete:") || len(c.Continued(t, task.ID)) != 1 {
		t.Fatalf("reason = %q, continued = %d", failed.Reason, len(c.Continued(t, task.ID)))
	}
}

const fixConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"dev":{"adapter":"fake","access":"edit","max_continues":2}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","max_fix_attempts":1,"output":{"fields":[
			{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]},
			{"name":"summary","type":"string","required":true,"max_bytes":40}]}},
		{"id":"verify","type":"check"},
		{"id":"review","type":"approval","of":["implement","verify"]}
	]}},
	"approvals":{"timeout":"1h"}
}`

func TestContinuationInsideAFixSharesTheStepBudget(t *testing.T) {
	db := hubtest.OpenStore(t)
	var mu sync.Mutex
	checkCount := 0
	agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: hubtest.Sequence(
		hubtest.Reply(hubtest.DoneReport, "s-first", 1), hubtest.Reply(hubtest.IncompleteReport, "s-fix", 10), hubtest.Reply(hubtest.DoneReport, "s-fix", 100))}
	h := hub.New(hub.Deps{
		Store: db, Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("original")}, StateDir: t.TempDir(),
		Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name != checks.Adapter {
				return agent, nil
			}
			mu.Lock()
			defer mu.Unlock()
			checkCount++
			cfg := fake.Config{Message: "check: broken", ExitCode: 1}
			if checkCount > 1 {
				cfg = fake.Config{Message: "check: fixed"}
			}
			return fake.New(cfg), nil
		},
	})
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(fixConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	calls := agent.Steps()
	if len(calls) != 3 || calls[1].Session != "" || !strings.Contains(calls[1].Prompt, "The project check failed") ||
		calls[2].Prompt != prompts.Continuation || calls[2].Session != "s-fix" {
		t.Fatalf("invocations = %+v", calls)
	}
	if filepath.Base(filepath.Dir(calls[1].LogPath)) != ".fix-1" || filepath.Base(calls[1].LogPath) != "implement.log" ||
		filepath.Dir(calls[2].LogPath) != filepath.Dir(calls[1].LogPath) || filepath.Base(calls[2].LogPath) != "implement.2.log" {
		t.Errorf("fix logs = %s, %s", calls[1].LogPath, calls[2].LogPath)
	}
	events, err := db.Events(t.Context(), task.ID, tasks.StepContinued)
	if err != nil || len(events) != 1 || events[0].Step != 0 ||
		!strings.Contains(string(events[0].Data), `"ordinal":1,"fix_attempt":1,"previous_log":"artifacts/`+task.ID+`/.fix-1/implement.log"`) {
		t.Fatalf("events = %+v, %v", events, err)
	}
}

func TestReviewRevisionsShareTheStepBudget(t *testing.T) {
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), hubtest.Sequence(
		hubtest.Reply(hubtest.IncompleteReport, "s1", 1), hubtest.Reply(hubtest.DoneReport, "s1", 10),
		hubtest.Reply(hubtest.IncompleteReport, "s2", 100), hubtest.Reply(hubtest.IncompleteReport, "s2", 1000), hubtest.Reply(hubtest.DoneReport, "s2", 10000)))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	first := hubtest.SoleApproval(t, c.Db)
	if _, err := c.RequestChanges(t.Context(), first.ID, first.Hash, "Rename the helper."); err != nil {
		t.Fatal(err)
	}
	// The revision starts a new conversation, then needs two continuations but only one is left.
	failed := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Failed)
	calls := c.Agent.Steps()
	if !strings.HasPrefix(failed.Reason, "incomplete:") || len(calls) != 4 {
		t.Fatalf("reason = %q, invocations = %d", failed.Reason, len(calls))
	}
	if !strings.Contains(calls[2].Prompt, "Reviewer feedback") || calls[2].Session != "" || calls[3].Prompt != prompts.Continuation || calls[3].Session != "s2" {
		t.Fatalf("revision invocations = %+v", calls[2:])
	}
	events := c.Continued(t, task.ID)
	if len(events) != 2 || !strings.Contains(string(events[1].Data), `"ordinal":2`) {
		t.Fatalf("events = %+v", events)
	}
	if got := c.Tokens(t, task.ID); got != 1111 {
		t.Errorf("tokens in = %d, want 1111", got)
	}
}

func TestConcurrentTasksKeepSeparateSessionsAndBudgets(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
		gate sync.WaitGroup
	)
	gate.Add(2)
	c := hubtest.StartContinueHub(t, hubtest.ContinueConfig(2, ""), func(id string, n int, _ agents.Step) (fake.Config, error) {
		mu.Lock()
		if !slices.Contains(seen, id) {
			seen = append(seen, id)
			gate.Done()
		}
		mu.Unlock()
		gate.Wait() // both tasks hold an invocation at the same time
		mu.Lock()
		heavy := slices.Min(seen)
		mu.Unlock()
		// One task needs two continuations and the other one: a shared budget of two would fail.
		session := "sess-" + id
		if (id == heavy && n < 2) || (id != heavy && n < 1) {
			return hubtest.Reply(hubtest.IncompleteReport, session, 1), nil
		}
		return hubtest.Reply(hubtest.DoneReport, session, 1), nil
	})
	first, second := c.SubmitTask(t, "repo"), c.SubmitTask(t, "other")
	hubtest.WaitForStatus(t, c.Db, first.ID, tasks.AwaitingApproval)
	hubtest.WaitForStatus(t, c.Db, second.ID, tasks.AwaitingApproval)
	for _, call := range c.Agent.Steps() {
		id := filepath.Base(call.Workspace)
		if call.Session != "" && call.Session != "sess-"+id {
			t.Errorf("task %s received session %q", id, call.Session)
		}
	}
	if a, b := len(c.Continued(t, first.ID)), len(c.Continued(t, second.ID)); a != 2 || b != 1 {
		t.Errorf("continuations = %d and %d, want 2 and 1", a, b)
	}
}

type mcpCaptureAgent struct{ step agents.Step }

func (a *mcpCaptureAgent) Run(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
	a.step = step
	return agents.Result{}, errors.New("stop after capture")
}

func TestExecuteStepDirectMCPGrants(t *testing.T) {
	t.Setenv("GOWORKER_TEST_MCP_SOURCE", "secret-value")
	for _, grant := range []string{"direct", "direct.*", "direct.read"} {
		t.Run(grant, func(t *testing.T) {
			capture := &mcpCaptureAgent{}
			h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})
			cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": {Adapter: "fake", Tools: []string{grant, "broker"}}}, Tools: []workflows.Tool{
				{Name: "direct", Kind: "mcp", Mode: "direct", Command: "/bin/server", Args: []string{"arg"}, Env: map[string]string{"TOKEN": "env:GOWORKER_TEST_MCP_SOURCE"}, Expose: []string{"read"}},
				{Name: "ungranted", Kind: "mcp", Mode: "direct", Command: "/bin/other"},
				{Name: "broker", Kind: "mcp", Mode: "brokered", Command: "/bin/broker"},
			}}
			stream := &output.Step{Attempt: &output.Attempt{Recorder: h.Runner.Recorder}}
			_, err := hubtest.RunAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, stream)
			if err == nil {
				t.Fatal("expected capture error")
			}
			want := []agents.MCPServer{{Name: "direct", Command: "/bin/server", Args: []string{"arg"}, Env: []string{"TOKEN=secret-value"}}}
			if !reflect.DeepEqual(capture.step.MCPServers, want) {
				t.Fatalf("servers = %#v, want %#v", capture.step.MCPServers, want)
			}
		})
	}
}

func TestExecuteStepDirectMCPMissingEnvironment(t *testing.T) {
	const source = "GOWORKER_TEST_MCP_MISSING_SOURCE"
	t.Setenv(source, "temporary")
	if err := os.Unsetenv(source); err != nil {
		t.Fatal(err)
	}
	cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": {Tools: []string{"direct"}}}, Tools: []workflows.Tool{{Name: "direct", Kind: "mcp", Mode: "direct", Env: map[string]string{"TOKEN": "env:" + source}}}}
	h := hub.New(hub.Deps{})
	_, err := hubtest.RunAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, &output.Step{Attempt: &output.Attempt{}})
	if err == nil || !strings.Contains(err.Error(), source) || strings.Contains(err.Error(), "temporary") {
		t.Fatalf("error = %v", err)
	}
}

func TestExecuteStepSkillsResolution(t *testing.T) {
	for _, withSkill := range []bool{false, true} {
		capture := &mcpCaptureAgent{}
		h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), NewAgent: func(string, agents.Options) (agents.Agent, error) { return capture, nil }})
		profile := workflows.Profile{Adapter: "fake"}
		if withSkill {
			profile.Skills = []skills.Skill{{Name: "review"}}
		}
		cfg := workflows.Catalog{Profiles: map[string]workflows.Profile{"p": profile}}
		_, _ = hubtest.RunAgentStep(t, h, cfg, workflows.Step{ID: "step", Kind: workflows.StepAgent, Profile: "p"}, &output.Step{Attempt: &output.Attempt{Recorder: h.Runner.Recorder}})
		if !reflect.DeepEqual(capture.step.Skills, profile.Skills) {
			t.Fatalf("skills: %#v", capture.step.Skills)
		}
	}
}

const handoffConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{
		"dev":{"adapter":"fake","access":"edit"},
		"reviewer":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":8,"enum":["ok","fail"]}]}},
		{"id":"review","type":"agent","profile":"reviewer","prompt":"Review.","from":["implement"]}
	]}}
}`

// handoffAgent answers the implement step with report and records every prompt.
type handoffAgent struct {
	report  string
	prompts chan string
}

func (a handoffAgent) Run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	a.prompts <- step.Prompt
	message := "review done"
	if strings.Contains(step.Prompt, "Implement.") || strings.HasPrefix(step.Prompt, "You ended this step") {
		message = a.report
	}
	return fake.New(fake.Config{Message: message}).Run(ctx, step, sink)
}

func runHandoff(t *testing.T, report string) (storage.Store, tasks.Task, chan string) {
	t.Helper()
	db := hubtest.OpenStore(t)
	agent := handoffAgent{report: report, prompts: make(chan string, 4)}
	h := hub.New(hub.Deps{
		Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("diff")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name != agents.Fake {
				return nil, fmt.Errorf("unexpected adapter %q", name)
			}
			return agent, nil
		},
	})
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(handoffConfig), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return db, task, agent.prompts
}

func TestReviewStepReceivesTypedHandoff(t *testing.T) {
	db, task, asked := runHandoff(t, "Done.\n```json\n{\"verdict\": \"ok\"}\n```")
	hubtest.WaitForStatus(t, db, task.ID, tasks.Succeeded)
	implement, review := <-asked, <-asked
	if !strings.Contains(implement, "End your final reply with a ```json block") {
		t.Errorf("implement prompt lacks the handoff instruction: %s", implement)
	}
	if !strings.Contains(review, `"handoff":{"verdict":"ok"}`) || strings.Contains(review, "Done.") {
		t.Errorf("review prompt = %s", review)
	}
}

func TestBadHandoffFailsTheTask(t *testing.T) {
	for _, tt := range []struct{ name, report, reason string }{
		{"invalid", "```json\n{\"verdict\":\"maybe\"}\n```", "handoff invalid: handoff.verdict: must be one of"},
		{"oversize", "```json\n{\"verdict\":\"ok\",\"pad\":\"" + strings.Repeat("x", 17000) + "\"}\n```", "handoff exceeds 16384 bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, task, asked := runHandoff(t, tt.report)
			failed := hubtest.WaitForStatus(t, db, task.ID, tasks.Failed)
			<-asked // the implement step
			if failed.Step != 0 || !strings.HasPrefix(failed.Reason, tt.reason) {
				t.Fatalf("task = %+v, want reason %q", failed, tt.reason)
			}
			for len(asked) > 0 {
				if p := <-asked; !strings.HasPrefix(p, "You ended this step") {
					t.Fatalf("review step ran after a failed handoff: %s", p)
				}
			}
		})
	}
}

func TestPublishDuringContinuation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	cfg := strings.Replace(hubtest.ContinueConfig(1, ""), `"profiles":{`, `"profiles":{"rev":{"adapter":"fake"},`, 1)
	cfg = strings.Replace(cfg, `"of":["implement"]}`, `"of":["implement"]},{"id":"last","type":"agent","profile":"rev"}`, 1)
	c := hubtest.StartContinueHub(t, cfg, func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n == 0 {
			close(started)
			<-release
			return hubtest.Reply(hubtest.IncompleteReport, "s", 1), nil
		}
		return hubtest.Reply(hubtest.DoneReport, "s", 1), nil
	})
	task := c.SubmitTask(t, "repo")
	select {
	case <-started:
	case <-time.After(hubtest.Wait):
		close(release)
		t.Fatal("agent did not start")
	}
	changed := strings.Replace(cfg, `"rev":{"adapter":"fake"}`, `"rev":{"adapter":"fake","max_turns":5}`, 1)
	moved, err := c.Apply(t.Context(), []byte(changed), task.Revision, true, true)
	close(release)
	if err != nil || len(moved.Repinned) != 1 {
		t.Fatalf("move = %+v, %v", moved, err)
	}
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 2 || calls[1].Session != "s" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestPublishLetsTheFixOfACheckFinish(t *testing.T) {
	for _, during := range []string{"check", "fix"} {
		t.Run(during, func(t *testing.T) {
			t.Parallel()
			started, release := make(chan struct{}), make(chan struct{})
			cfg := strings.Replace(hubtest.RunConfig, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
			changed := strings.Replace(cfg, `{"id":"review","type":"approval"`, `{"id":"review","type":"approval","max_revisions":1`, 1)
			block := func() {
				close(started)
				<-release
			}
			var runs, checked atomic.Int32
			db := hubtest.OpenStore(t)
			h := hub.New(hub.Deps{Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(), NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
				if name == checks.Adapter {
					if checked.Add(1) == 1 {
						if during == "check" {
							block()
						}
						return fake.New(fake.Config{ExitCode: 1, Message: "failed"}), nil
					}
					return fake.New(fake.Config{Message: "ok"}), nil
				}
				if runs.Add(1) == 2 && during == "fix" {
					block()
				}
				return fake.New(fake.Config{Message: "done"}), nil
			}})
			hubtest.StartHub(t, h)
			hubtest.PublishConfig(t, h, cfg)
			task := hubtest.SubmitDemo(t, h)
			select {
			case <-started:
			case <-time.After(hubtest.Wait):
				close(release)
				t.Fatal("step did not start")
			}
			moved, err := h.Apply(t.Context(), []byte(changed), task.Revision, true, true)
			close(release)
			if err != nil || len(moved.Repinned) != 1 {
				t.Fatalf("move = %+v, %v", moved, err)
			}
			got := hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			fixes, err := db.Events(t.Context(), task.ID, tasks.FixAttemptCompleted)
			if err != nil || len(fixes) != 1 || runs.Load() != 2 || got.Revision != moved.ID {
				t.Fatalf("task = %+v, fixes = %d, runs = %d, %v", got, len(fixes), runs.Load(), err)
			}
		})
	}
}
