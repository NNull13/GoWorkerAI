package execution_test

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
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// reviseConfig puts a read-only review step between the implementation and an
// approval whose revise field names the implementation.
func reviseConfig(base string) string {
	config := strings.Replace(base, `"profiles":{`, `"profiles":{"reviewer":{"adapter":"fake","access":"read_only"},`, 1)
	return strings.Replace(config, `{"id":"review","type":"approval","of":["implement"]}`,
		`{"id":"review","type":"agent","profile":"reviewer"},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement"}`, 1)
}

// requestRevision asks for changes at the only pending approval and waits for the next one.
func requestRevision(t *testing.T, c *hubtest.ContinueHub, feedback string) {
	t.Helper()
	approval := hubtest.SoleApproval(t, c.Db)
	if _, err := c.RequestChanges(t.Context(), approval.ID, approval.Hash, feedback); err != nil {
		t.Fatal(err)
	}
	hubtest.NextApproval(t, c.Db, approval.ID)
}

func assertNeverReviewerSession(t *testing.T, calls []agents.Step) {
	t.Helper()
	for i, call := range calls {
		if strings.HasPrefix(call.Session, "reviewer") {
			t.Errorf("invocation %d continued the reviewer's session %q", i, call.Session)
		}
	}
}

func TestRevisionStartsFreshWhenTheStepCannotKeepASession(t *testing.T) {
	for _, tt := range []struct {
		name   string
		config string
	}{
		{"profile does not persist sessions", reviseConfig(hubtest.ContinueConfig(0, ""))},
		{"step declares no handoff output", func() string {
			// A positive max_continues requires the handoff, so only a profile
			// without it can run a step that has none.
			config := reviseConfig(hubtest.ContinueConfig(0, ""))
			start := strings.Index(config, `,"output":{"fields"`)
			end := strings.Index(config, `]}},`+"\n\t\t{\"id\":\"review\"")
			if start < 0 || end < 0 {
				t.Fatal("config shape changed")
			}
			return config[:start] + "}," + config[end+len(`]}},`):]
		}()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := hubtest.StartContinueHub(t, tt.config, hubtest.Sequence(
				hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), hubtest.Reply("review done", "reviewer-session", 1),
				hubtest.Reply(hubtest.DoneReport, "implementer-session-2", 1), hubtest.Reply("review done", "reviewer-session-2", 1)))
			task := c.SubmitTask(t, "repo")
			if gated := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval); gated.ReviseSession != "" {
				t.Fatalf("a step that cannot continue stored a checkpoint: %+v", gated)
			}
			requestRevision(t, c, "Rename the helper.")
			calls := c.Agent.Steps()
			if len(calls) != 4 {
				t.Fatalf("invocations = %d, want 4", len(calls))
			}
			if !strings.Contains(calls[2].Prompt, "Rename the helper.") || calls[2].Session != "" {
				t.Fatalf("revision = %+v, want a fresh conversation", calls[2])
			}
			assertNeverReviewerSession(t, calls)
		})
	}
}

// rewriteCheckpoint changes one segment of the stored "<profile>:<member>:<id>"
// checkpoint, as if another profile or member had produced it.
type rewriteCheckpoint struct {
	storage.Store
	segment int
	value   string
}

// The hub configures the store through these optional hooks, so forward them.
func (r rewriteCheckpoint) SetClock(now func() time.Time) {
	r.Store.(interface{ SetClock(func() time.Time) }).SetClock(now)
}

func (r rewriteCheckpoint) SetScopedCommitNotifier(notify func([]string)) {
	r.Store.(interface{ SetScopedCommitNotifier(func([]string)) }).SetScopedCommitNotifier(notify)
}

func (r rewriteCheckpoint) Advance(ctx context.Context, id, attempt string, completion storage.StepCompletion, usage ...storage.StepUsage) error {
	if completion.ReviseSession != nil && *completion.ReviseSession != "" {
		parts := strings.SplitN(*completion.ReviseSession, ":", 3)
		parts[r.segment] = r.value
		rewritten := strings.Join(parts, ":")
		completion.ReviseSession = &rewritten
	}
	return r.Store.Advance(ctx, id, attempt, completion, usage...)
}

const teamReviseConfig = `{
	"apiVersion":"goworker/v1","max_slots":2,
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"tools":[{"name":"task.submit","kind":"hub","workflows":["demo"]}],
	"profiles":{
		"coord":{"adapter":"fake","tools":["task.submit"]},
		"impl-a":{"adapter":"fake","model":"ada","access":"edit","max_continues":2},
		"impl-b":{"adapter":"fake","model":"bob","access":"edit","max_continues":2}
	},
	"team":{
		"pilot":{"profile":"coord","role":"coordinator","description":"Queues work."},
		"ada":{"profile":"impl-a","role":"implementer","description":"Implements."},
		"bob":{"profile":"impl-b","role":"implementer","description":"Implements."}
	},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","role":"implementer","prompt":"Implement.","output":{"fields":[
			{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]},
			{"name":"summary","type":"string","required":true,"max_bytes":40}]}},
		{"id":"gate","type":"approval","of":["implement"],"revise":"implement"}
	]}},
	"approvals":{"timeout":"1h"}
}`

func TestRoleRevisionResumesOnlyTheMemberThatWroteTheCheckpoint(t *testing.T) {
	for _, tt := range []struct {
		name    string
		wrap    func(storage.Store) storage.Store
		resumes bool
	}{
		{"same profile and member", func(db storage.Store) storage.Store { return db }, true},
		{"different member", func(db storage.Store) storage.Store {
			return rewriteCheckpoint{Store: db, segment: 1, value: "other-member"}
		}, false},
		{"different profile", func(db storage.Store) storage.Store {
			return rewriteCheckpoint{Store: db, segment: 0, value: "other-profile"}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := hubtest.StartContinueHubOn(t, teamReviseConfig, hubtest.Sequence(
				hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), hubtest.Reply(hubtest.DoneReport, "implementer-session-2", 1)), "original", tt.wrap)
			task := c.SubmitTask(t, "repo")
			if gated := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval); gated.ReviseSession == "" {
				t.Fatalf("the role step stored no checkpoint: %+v", gated)
			}
			requestRevision(t, c, "Add a test.")
			calls := c.Agent.Steps()
			if len(calls) != 2 {
				t.Fatalf("invocations = %d, want 2", len(calls))
			}
			want := ""
			if tt.resumes {
				want = "implementer-session"
			}
			if calls[1].Session != want || !strings.Contains(calls[1].Prompt, "Add a test.") {
				t.Fatalf("revision session = %q, want %q (%+v)", calls[1].Session, want, calls[1])
			}
		})
	}
}

func resumeAfterQuota(c *hubtest.ContinueHub) {
	c.Clock.Advance(3 * time.Hour)
	c.Intake.Notify.Signal()
}

func TestQuotaPauseDuringTheRevisedStepRestartsFresh(t *testing.T) {
	quota := hubtest.Reply("paused", "implementer-session", 1)
	quota.Quota = &agents.QuotaError{ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	c := hubtest.StartContinueHub(t, reviseConfig(hubtest.ContinueConfig(2, "")), hubtest.Sequence(
		hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), hubtest.Reply("review done", "reviewer-session", 1),
		quota,
		hubtest.Reply(hubtest.DoneReport, "implementer-session-2", 1), hubtest.Reply("review done", "reviewer-session-2", 1)))
	task := c.SubmitTask(t, "repo")
	approval := waitForApproval(t, c)
	if _, err := c.RequestChanges(t.Context(), approval.ID, approval.Hash, "Rename the helper."); err != nil {
		t.Fatal(err)
	}
	paused := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if paused.Step != 0 {
		t.Fatalf("paused task = %+v, want the revised step", paused)
	}
	resumeAfterQuota(c)
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 5 {
		t.Fatalf("invocations = %d, want 5", len(calls))
	}
	if calls[2].Session != "implementer-session" {
		t.Fatalf("the revision did not resume the implementer: %+v", calls[2])
	}
	// The restart is a new conversation: neither the checkpoint, the paused
	// attempt's session nor the reviewer's is passed on.
	if calls[3].Session != "" || !calls[3].PersistSession {
		t.Fatalf("restarted step = %+v, want a fresh persisted conversation", calls[3])
	}
	assertNeverReviewerSession(t, calls)
}

func TestQuotaPauseOnTheReviewStepKeepsTheCheckpoint(t *testing.T) {
	quota := hubtest.Reply("paused", "reviewer-session-2", 1)
	quota.Quota = &agents.QuotaError{ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	c := hubtest.StartContinueHub(t, reviseConfig(hubtest.ContinueConfig(2, "")), hubtest.Sequence(
		hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), hubtest.Reply("review done", "reviewer-session", 1),
		hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), quota,
		hubtest.Reply("review done", "reviewer-session-3", 1),
		hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), hubtest.Reply("review done", "reviewer-session-4", 1)))
	task := c.SubmitTask(t, "repo")
	first := waitForApproval(t, c)
	checkpoint := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval).ReviseSession
	if checkpoint == "" {
		t.Fatal("no checkpoint after the implementer finished")
	}
	if _, err := c.RequestChanges(t.Context(), first.ID, first.Hash, "Rename the helper."); err != nil {
		t.Fatal(err)
	}
	paused := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.Paused)
	if paused.Step != 1 || paused.ReviseSession != checkpoint {
		t.Fatalf("review pause = %+v, want step 1 holding %q", paused, checkpoint)
	}
	resumeAfterQuota(c)
	second := hubtest.NextApproval(t, c.Db, first.ID)
	if gated := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval); gated.ReviseSession != checkpoint {
		t.Fatalf("checkpoint after the resumed review = %q, want %q", gated.ReviseSession, checkpoint)
	}
	if _, err := c.RequestChanges(t.Context(), second.ID, second.Hash, "Add a test."); err != nil {
		t.Fatal(err)
	}
	hubtest.NextApproval(t, c.Db, second.ID)
	calls := c.Agent.Steps()
	if len(calls) != 7 {
		t.Fatalf("invocations = %d, want 7", len(calls))
	}
	for _, i := range []int{2, 5} {
		if calls[i].Session != "implementer-session" {
			t.Errorf("revision invocation %d = %+v", i, calls[i])
		}
	}
}

func waitForApproval(t *testing.T, c *hubtest.ContinueHub) tasks.Approval {
	t.Helper()
	return hubtest.WaitForApprovals(t, c.Db, 1)[0]
}

type reviewRound struct {
	Step      string `json:"step"`
	Target    string `json:"target"`
	Round     int    `json:"round"`
	MaxRounds int    `json:"max_rounds"`
	Verdict   string `json:"verdict"`
	Findings  string `json:"findings"`
}

func reviewRounds(t *testing.T, db storage.Reader, id string) []reviewRound {
	t.Helper()
	events, err := db.Events(t.Context(), id, tasks.ReviewRevise)
	if err != nil {
		t.Fatal(err)
	}
	rounds := make([]reviewRound, len(events))
	for i, event := range events {
		if event.Step != 2 {
			t.Errorf("review_revise step = %d, want the review step", event.Step)
		}
		if err := json.Unmarshal(event.Data, &rounds[i]); err != nil {
			t.Fatal(err)
		}
	}
	return rounds
}

// approvalReview reads the verdict and findings the pending approval shows.
func approvalReview(t *testing.T, approval tasks.Approval) (string, string) {
	t.Helper()
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(approval.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	got, findings, ok := workflows.LatestReview(subject.Evidence)
	if !ok {
		t.Fatalf("approval subject has no review: %s", approval.Subject)
	}
	return got, findings
}

func TestReviewVerdictSendsTheWorkBack(t *testing.T) {
	for _, tt := range []struct {
		name         string
		maxRounds    int
		script       []fake.Config
		wantRounds   int
		wantVerdict  string
		wantFindings string
	}{
		{"changes then approve", 2, []fake.Config{
			hubtest.Implemented(), hubtest.Verdict("changes", "Add a test for the parser."),
			hubtest.Implemented(), hubtest.Verdict("approve", "Looks good."),
		}, 1, "approve", "Looks good."},
		{"changes after the last round reach the approval", 1, []fake.Config{
			hubtest.Implemented(), hubtest.Verdict("changes", "Add a test for the parser."),
			hubtest.Implemented(), hubtest.Verdict("changes", "The test is still missing."),
		}, 1, "changes", "The test is still missing."},
		{"approve at once", 2, []fake.Config{hubtest.Implemented(), hubtest.Verdict("approve", "")}, 0, "approve", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := hubtest.StartContinueHub(t, hubtest.ReworkConfig(tt.maxRounds), hubtest.Sequence(tt.script...))
			task := c.SubmitTask(t, "repo")
			gated := hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
			if gated.Step != 3 {
				t.Fatalf("gated step = %d, want the approval", gated.Step)
			}
			calls := c.Agent.Steps()
			if len(calls) != len(tt.script) {
				t.Fatalf("invocations = %d, want %d", len(calls), len(tt.script))
			}
			if tt.wantRounds > 0 {
				prompt := calls[2].Prompt
				if !strings.Contains(prompt, "Implement.") || !strings.Contains(prompt, "Reviewer feedback (JSON string):\n\"Add a test for the parser.\"") {
					t.Fatalf("revised implement prompt = %q", prompt)
				}
			}
			for i, call := range calls {
				if i%2 == 1 && !strings.Contains(call.Prompt, `"step":"implement","snapshot"`) {
					t.Errorf("review prompt %d lacks the implementer's report: %q", i, call.Prompt)
				}
				if got, want := strings.Contains(call.Prompt, "Your earlier findings (JSON string):\n\"Add a test for the parser.\""), i == 3; got != want {
					t.Errorf("invocation %d carries the earlier findings = %t, want %t", i, got, want)
				}
			}
			if strings.Contains(calls[0].Prompt, "Reviewer feedback") {
				t.Fatalf("first implement prompt carries feedback: %q", calls[0].Prompt)
			}
			rounds := reviewRounds(t, c.Db, task.ID)
			if len(rounds) != tt.wantRounds {
				t.Fatalf("review rounds = %+v, want %d", rounds, tt.wantRounds)
			}
			for i, round := range rounds {
				want := reviewRound{Step: "review", Target: "implement", Round: i + 1, MaxRounds: tt.maxRounds, Verdict: "changes", Findings: "Add a test for the parser."}
				if round != want {
					t.Errorf("round %d = %+v, want %+v", i, round, want)
				}
			}
			approval := hubtest.SoleApproval(t, c.Db)
			if got, findings := approvalReview(t, approval); got != tt.wantVerdict || findings != tt.wantFindings {
				t.Fatalf("approval review = %q, %q; want %q, %q", got, findings, tt.wantVerdict, tt.wantFindings)
			}
			// The approval reviews only the last round: one implement, one check and one review.
			var subject tasks.Subject[workflows.StepEvidence]
			if err := json.Unmarshal(approval.Subject, &subject); err != nil || len(subject.Evidence) != 3 {
				t.Fatalf("approval evidence = %s, %v", approval.Subject, err)
			}
		})
	}
}

// reworkHub runs a hub on the database at path until stop is called.
func reworkHub(t *testing.T, path, dir string, agent *hubtest.ContinueAgent, clock *hubtest.Clock) (*hub.Hub, *sqlite.Store, func()) {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := hub.New(hub.Deps{
		Store: db, Workspace: &hubtest.AcceptanceWorkspace{Diff: []byte("original")}, StateDir: dir, Now: clock.Now,
		Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checks.Adapter {
				return fake.New(fake.Config{Message: "check ok"}), nil
			}
			return agent, nil
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	select {
	case <-h.Ready():
	case err := <-done:
		t.Fatalf("hub stopped before recovery: %v", err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run hub: %v", err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return h, db, stop
}

func TestReviewRoundsSurviveARestart(t *testing.T) {
	quota := hubtest.Reply("paused", "", 1)
	quota.Quota = &agents.QuotaError{ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	agent := &hubtest.ContinueAgent{Counts: map[string]int{}, Script: hubtest.Sequence(
		hubtest.Implemented(), hubtest.Verdict("changes", "First findings."),
		quota,
		hubtest.Implemented(), hubtest.Verdict("changes", "Second findings."),
		hubtest.Implemented(), hubtest.Verdict("changes", "Third findings."))}
	clock := &hubtest.Clock{At: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")

	h, db, stop := reworkHub(t, path, dir, agent, clock)
	if _, err := h.Publish(t.Context(), []byte(hubtest.ReworkConfig(2)), "none", true); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	if paused := hubtest.WaitForStatus(t, db, task.ID, tasks.Paused); paused.Step != 0 {
		t.Fatalf("paused task = %+v, want the implement step", paused)
	}
	stop()

	clock.Advance(3 * time.Hour)
	h, db, _ = reworkHub(t, path, dir, agent, clock)
	h.Intake.Notify.Signal()
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	calls := agent.Steps()
	if len(calls) != 7 {
		t.Fatalf("invocations = %d, want 7", len(calls))
	}
	for i, want := range map[int]string{2: "First findings.", 3: "First findings.", 5: "Second findings."} {
		if !strings.Contains(calls[i].Prompt, want) {
			t.Errorf("implement invocation %d prompt = %q, want %q", i, calls[i].Prompt, want)
		}
	}
	rounds := reviewRounds(t, db, task.ID)
	if len(rounds) != 2 || rounds[0].Round != 1 || rounds[1].Round != 2 || rounds[1].Findings != "Second findings." {
		t.Fatalf("review rounds = %+v", rounds)
	}
	if got, findings := approvalReview(t, hubtest.SoleApproval(t, db)); got != "changes" || findings != "Third findings." {
		t.Fatalf("approval review = %q, %q", got, findings)
	}
}

func TestReviewRoundResumesTheImplementerCheckpoint(t *testing.T) {
	config := strings.Replace(hubtest.ReworkConfig(2), `"dev":{"adapter":"fake","access":"edit"}`, `"dev":{"adapter":"fake","access":"edit","max_continues":1}`, 1)
	config = strings.Replace(config, `"prompt":"Implement.","check":true}`, `"prompt":"Implement.","check":true,"output":{"fields":[
		{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]},
		{"name":"summary","type":"string","required":true,"max_bytes":40}]}}`, 1)
	c := hubtest.StartContinueHub(t, config, hubtest.Sequence(
		hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), hubtest.Verdict("changes", "Add a test."),
		hubtest.Reply(hubtest.DoneReport, "implementer-session", 1), hubtest.Verdict("approve", "")))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 4 {
		t.Fatalf("invocations = %d, want 4", len(calls))
	}
	if calls[0].Session != "" || calls[2].Session != "implementer-session" || !calls[2].PersistSession || !strings.Contains(calls[2].Prompt, "Add a test.") {
		t.Fatalf("review round = %+v, want the implementer's conversation with the findings", calls[2])
	}
	assertNeverReviewerSession(t, calls)
}

func TestReviewPromptListsNewFiles(t *testing.T) {
	const patch = "diff --git a/internal/fresh.go b/internal/fresh.go\nnew file mode 100644\n--- /dev/null\n+++ b/internal/fresh.go\n@@ -0,0 +1,2 @@\n+package fresh\n+\n"
	c := hubtest.StartContinueHubOn(t, hubtest.ReworkConfig(1), hubtest.Sequence(
		hubtest.Implemented(), hubtest.Verdict("changes", "Add a test."), hubtest.Implemented(), hubtest.Verdict("approve", ""),
	), patch, func(db storage.Store) storage.Store { return db })
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	const want = `"changes":{"files":[{"path":"internal/fresh.go","status":"added","added":2,"removed":0}]}`
	for i, call := range c.Agent.Steps() {
		if got, reviewing := strings.Contains(call.Prompt, want), i%2 == 1; got != reviewing {
			t.Errorf("invocation %d lists the new file = %t, want %t: %q", i, got, reviewing, call.Prompt)
		}
	}
}

// The reviewer learns what a person asked for, so it does not ask again. The
// words of a token's holder reach only the step that they send back.
func TestReviewerSeesWhatThePersonAskedFor(t *testing.T) {
	for _, tt := range []struct {
		actor string
		want  bool
	}{{tasks.ActorOperator, true}, {tasks.ActorToken, false}} {
		t.Run(tt.actor, func(t *testing.T) {
			c := hubtest.StartContinueHub(t, hubtest.ReworkConfig(2), hubtest.Sequence(
				hubtest.Implemented(), hubtest.Verdict("approve", ""), hubtest.Implemented(), hubtest.Verdict("changes", "Fix the typo."), hubtest.Implemented(), hubtest.Verdict("approve", ""),
			))
			task := c.SubmitTask(t, "repo")
			hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
			gate := hubtest.SoleApproval(t, c.Db)
			ctx := tasks.WithActor(t.Context(), tasks.Actor{Kind: tt.actor, Name: "x"})
			if _, err := c.RequestChanges(ctx, gate.ID, gate.Hash, "Keep the month."); err != nil {
				t.Fatal(err)
			}
			hubtest.WaitForEvents(t, c.Db, task.ID, tasks.EventKind(tasks.AwaitingApproval), 2)
			const asked = "What the person asked for (JSON list, oldest first):\n[\"Keep the month.\"]"
			for i, call := range c.Agent.Steps() {
				if got, want := strings.Contains(call.Prompt, asked), tt.want && i > 2; got != want {
					t.Errorf("invocation %d carries the person's words = %t, want %t", i, got, want)
				}
				if got := strings.Contains(call.Prompt, "Reviewer feedback (JSON string):\n\"Keep the month.\""); got != (i == 2) {
					t.Errorf("invocation %d carries the feedback = %t", i, got)
				}
			}
		})
	}
}

// A step that edits nothing, such as a draft, is written again until the next one accepts it.
func TestReadOnlyStepRunsAgain(t *testing.T) {
	config := strings.Replace(hubtest.ReworkConfig(2), `{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","check":true}`,
		`{"id":"implement","type":"agent","profile":"reviewer","prompt":"Write a draft."},{"id":"tests","type":"check"}`, 1)
	c := hubtest.StartContinueHub(t, config, hubtest.Sequence(
		hubtest.Reply("A draft.", "", 1), hubtest.Verdict("changes", "Too long."),
		hubtest.Reply("A short draft.", "", 1), hubtest.Verdict("approve", ""),
	))
	task := c.SubmitTask(t, "repo")
	hubtest.WaitForStatus(t, c.Db, task.ID, tasks.AwaitingApproval)
	calls := c.Agent.Steps()
	if len(calls) != 4 || !strings.Contains(calls[2].Prompt, "Reviewer feedback (JSON string):\n\"Too long.\"") {
		t.Fatalf("invocations = %d, want the draft again with the findings", len(calls))
	}
	if rounds := reviewRounds(t, c.Db, task.ID); len(rounds) != 1 || rounds[0].Target != "implement" {
		t.Fatalf("rounds = %+v, want one back to the draft", rounds)
	}
}

func startCheckFixTask(t *testing.T, agent *hubtest.CheckFixAgent, attempts int, secondApproval bool) (*hub.Hub, storage.Store, tasks.Task) {
	t.Helper()
	cfg := strings.Replace(hubtest.RunConfig, `"profile":"agent"`, fmt.Sprintf(`"profile":"agent","max_fix_attempts":%d`, attempts), 1)
	if secondApproval {
		marker := `{"id":"review","type":"approval","of":["implement","verify"]}`
		cfg = strings.Replace(cfg, marker, marker+`,{"id":"second","type":"approval","of":["verify"]}`, 1)
	}
	return hubtest.StartCheckFixManifest(t, agent, cfg)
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
	_, db, task := hubtest.StartCheckFixManifest(t, &hubtest.CheckFixAgent{Fix: "fixed"}, config)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(hubtest.SoleApproval(t, db).Subject, &subject); err != nil {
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
	h := hub.New(hub.Deps{NewAgent: func(string, agents.Options) (agents.Agent, error) {
		t.Fatal("role step reached adapter creation")
		return nil, nil
	}})
	step := workflows.Step{ID: "implement", Kind: workflows.StepAgent, Role: "editor"}
	run := execution.StepRun{TaskRun: &execution.TaskRun{Runner: h.Runner}, Step: step}
	_, err := run.Run(t.Context())
	if err == nil || err.Error() != `step implement: no team member is assigned to role "editor"` {
		t.Fatalf("role step error = %v", err)
	}
}

func TestCheckFixLoopReachesApprovalWithOrderedEvidence(t *testing.T) {
	ctx := t.Context()
	h, db, task := startCheckFixTask(t, &hubtest.CheckFixAgent{Fix: "fixed"}, 2, true)
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	approval := hubtest.SoleApproval(t, db)
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(approval.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	wantSteps := []string{"implement", "verify", "implement", "verify"}
	wantOutput := []string{"agent: broken", "check: broken", "agent: fixed", "check: fixed"}
	if len(subject.Evidence) != len(wantSteps) || evidence.Digest(subject) != approval.Hash {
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
		reportPath, err := h.Deliverer.Files.Absolute(event.Report)
		if err != nil {
			t.Fatal(err)
		}
		logPath, err := h.Deliverer.Files.Absolute(event.Log)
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
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	second := hubtest.SoleApproval(t, db)
	if second.ID == approval.ID || second.Hash != approval.Hash || !slices.Equal(second.Subject, approval.Subject) {
		t.Fatalf("restored subject = %s, want %s", second.Subject, approval.Subject)
	}
}

func TestCheckFixLoopExhaustionReportsLastCheck(t *testing.T) {
	_, db, task := startCheckFixTask(t, &hubtest.CheckFixAgent{Fix: "still broken"}, 1, false)
	failed := hubtest.WaitForStatus(t, db, task.ID, tasks.Failed)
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
	h, db, task := startCheckFixTask(t, &hubtest.CheckFixAgent{Entered: entered}, 1, false)
	select {
	case <-entered:
	case <-time.After(hubtest.Wait):
		t.Fatal("fix attempt did not start")
	}
	if err := h.Cancel(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.Cancelled)
	events, err := db.Events(ctx, task.ID, tasks.CheckFailed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted)
	if err != nil || len(events) != 2 || events[0].Kind != tasks.CheckFailed || events[1].Kind != tasks.FixAttemptStarted {
		t.Fatalf("retry observations = %+v, %v", events, err)
	}
}

func TestFakeTypedReviewReachesApproval(t *testing.T) {
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reviewer":{"adapter":"fake"}},"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer","output":{"fields":[{"name":"verdict","type":"string","required":true,"max_bytes":8,"enum":["ok","fail"]},{"name":"count","type":"integer","required":true},{"name":"passed","type":"boolean","required":true}]}},{"id":"approval","type":"approval","of":["review"]}]}},"approvals":{"timeout":"1h"}}`
	db := hubtest.OpenStore(t)
	h := hub.New(hub.Deps{Store: db, Workspace: hubtest.DeliveryWorkspace{StubWorkspace: hubtest.StubWorkspace{Diff: []byte("diff")}}, StateDir: t.TempDir(), Specs: hubtest.Adapters(), NewAgent: hubtest.FakeFactory})
	hubtest.StartHub(t, h)
	if _, err := h.Publish(t.Context(), []byte(config), "none", false); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, db, task.ID, tasks.AwaitingApproval)
}

func TestScopedCheckFixReplay(t *testing.T) {
	goPath, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		data, err := hubtest.Testdata.ReadFile("testdata/scoped-check/" + name)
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
			agent := &hubtest.ContinueAgent{Counts: make(map[string]int), Script: func(_ string, n int, step agents.Step) (fake.Config, error) {
				if tt.scope == checks.ScopeIn && n > 0 && (!strings.Contains(step.Prompt, `"touches":["internal/agents/"]`) ||
					!strings.Contains(step.Prompt, "TestProbeArgv/codex") ||
					!strings.Contains(step.Prompt, "excerpt without test names")) {
					return fake.Config{}, fmt.Errorf("missing scoped repair data: %s", step.Prompt)
				}
				return fake.Config{Message: "agent report"}, nil
			}}
			db := hubtest.OpenStore(t)
			h := hub.New(hub.Deps{
				Store: db, Workspace: scopeTestWorkspace{paths: changed}, StateDir: t.TempDir(), Specs: hubtest.Adapters(),
				NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
					if name == checks.Adapter {
						return check, nil
					}
					return agent, nil
				},
			})
			hubtest.StartHub(t, h)
			cfg := strings.Replace(hubtest.RunConfig, `"fake-check"`, tt.configArgv, 1)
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
			task = hubtest.WaitForStatus(t, db, task.ID, tt.status)
			events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed, tasks.FixAttemptStarted, tasks.FixAttemptCompleted, tasks.StepCompleted)
			if err != nil || int(check.calls.Load()) != 1+tt.repairs || len(agent.Steps()) != 1+tt.repairs {
				t.Fatalf("unexpected replay: %+v, check calls %d, %v", task, check.calls.Load(), err)
			}
			if len(events) < 2 || events[0].Kind != tasks.StepCompleted || events[1].Kind != tasks.CheckFailed {
				t.Fatalf("unexpected event order: %+v", events)
			}
			var failure execution.CheckError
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
				approval := hubtest.SoleApproval(t, db)
				if strings.Contains(string(approval.Subject), "scope_result") || strings.Contains(string(approval.Subject), "TestProbeArgv") {
					t.Fatalf("structured diagnostics reached approval: %s", approval.Subject)
				}
			case checks.ScopeUnknown:
				if tt.format == workflows.CheckFormatGoTest && len(failure.Failures) != 1 {
					t.Fatalf("wrapper diagnostics = %+v", failure.Failures)
				}
				last := events[len(events)-1]
				var exhausted execution.CheckError
				if last.Kind != tasks.CheckFailed || json.Unmarshal(last.Data, &exhausted) != nil || exhausted.ScopeResult != checks.ScopeUnknown {
					t.Fatalf("last event after retry exhaustion = %+v", last)
				}
			}
		})
	}
}
