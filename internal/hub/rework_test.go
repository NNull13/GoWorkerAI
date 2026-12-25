package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// reworkConfig is implement (with its check), a read-only review whose
// verdict "changes" sends the work back, and an approval of both.
func reworkConfig(maxRounds int) string {
	return fmt.Sprintf(`{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"dev":{"adapter":"fake","access":"edit"},"reviewer":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","check":true},
		{"id":"review","type":"agent","profile":"reviewer","prompt":"Review.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":10,"enum":["approve","changes"]},
			{"name":"findings","type":"string","max_bytes":200}]},
			"rework":{"step":"implement","when":{"field":"verdict","equals":"changes"},"max_rounds":%d}},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement"}
	]}},
	"approvals":{"timeout":"1h"}
}`, maxRounds)
}

func implemented() fake.Config { return reply("Implemented.", "", 1) }

func verdict(value, findings string) fake.Config {
	return reply(fmt.Sprintf("Reviewed.\n```json\n{\"verdict\":%q,\"findings\":%q}\n```", value, findings), "", 1)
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
			implemented(), verdict("changes", "Add a test for the parser."),
			implemented(), verdict("approve", "Looks good."),
		}, 1, "approve", "Looks good."},
		{"changes after the last round reach the approval", 1, []fake.Config{
			implemented(), verdict("changes", "Add a test for the parser."),
			implemented(), verdict("changes", "The test is still missing."),
		}, 1, "changes", "The test is still missing."},
		{"approve at once", 2, []fake.Config{implemented(), verdict("approve", "")}, 0, "approve", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := startContinueHub(t, reworkConfig(tt.maxRounds), sequence(tt.script...))
			task := c.submit(t, "repo")
			gated := waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
			if gated.Step != 3 {
				t.Fatalf("gated step = %d, want the approval", gated.Step)
			}
			calls := c.agent.steps()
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
			rounds := reviewRounds(t, c.db, task.ID)
			if len(rounds) != tt.wantRounds {
				t.Fatalf("review rounds = %+v, want %d", rounds, tt.wantRounds)
			}
			for i, round := range rounds {
				want := reviewRound{Step: "review", Target: "implement", Round: i + 1, MaxRounds: tt.maxRounds, Verdict: "changes", Findings: "Add a test for the parser."}
				if round != want {
					t.Errorf("round %d = %+v, want %+v", i, round, want)
				}
			}
			approval := soleApproval(t, c.db)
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
func reworkHub(t *testing.T, path, dir string, agent *continueAgent, clock *testClock) (*Hub, *sqlite.Store, func()) {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{
		Store: db, Workspace: &acceptanceWorkspace{diff: []byte("original")}, StateDir: dir, Now: clock.Now,
		Specs: manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checkAdapter {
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
	quota := reply("paused", "", 1)
	quota.Quota = &agents.QuotaError{ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	agent := &continueAgent{counts: map[string]int{}, script: sequence(
		implemented(), verdict("changes", "First findings."),
		quota,
		implemented(), verdict("changes", "Second findings."),
		implemented(), verdict("changes", "Third findings."))}
	clock := &testClock{now: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")

	h, db, stop := reworkHub(t, path, dir, agent, clock)
	if _, err := h.Publish(t.Context(), []byte(reworkConfig(2)), "none", true); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	if paused := waitForStatus(t, db, task.ID, tasks.Paused); paused.Step != 0 {
		t.Fatalf("paused task = %+v, want the implement step", paused)
	}
	stop()

	clock.Advance(3 * time.Hour)
	h, db, _ = reworkHub(t, path, dir, agent, clock)
	h.notify.signal()
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	calls := agent.steps()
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
	if got, findings := approvalReview(t, soleApproval(t, db)); got != "changes" || findings != "Third findings." {
		t.Fatalf("approval review = %q, %q", got, findings)
	}
}

func TestReviewRoundResumesTheImplementerCheckpoint(t *testing.T) {
	config := strings.Replace(reworkConfig(2), `"dev":{"adapter":"fake","access":"edit"}`, `"dev":{"adapter":"fake","access":"edit","max_continues":1}`, 1)
	config = strings.Replace(config, `"prompt":"Implement.","check":true}`, `"prompt":"Implement.","check":true,"output":{"fields":[
		{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]},
		{"name":"summary","type":"string","required":true,"max_bytes":40}]}}`, 1)
	c := startContinueHub(t, config, sequence(
		reply(doneReport, "implementer-session", 1), verdict("changes", "Add a test."),
		reply(doneReport, "implementer-session", 1), verdict("approve", "")))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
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
	c := startContinueHubOn(t, reworkConfig(1), sequence(
		implemented(), verdict("changes", "Add a test."), implemented(), verdict("approve", ""),
	), patch, func(db storage.Store) storage.Store { return db })
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	const want = `"changes":{"files":[{"path":"internal/fresh.go","status":"added","added":2,"removed":0}]}`
	for i, call := range c.agent.steps() {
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
			c := startContinueHub(t, reworkConfig(2), sequence(
				implemented(), verdict("approve", ""), implemented(), verdict("changes", "Fix the typo."), implemented(), verdict("approve", ""),
			))
			task := c.submit(t, "repo")
			waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
			gate := soleApproval(t, c.db)
			ctx := tasks.WithActor(t.Context(), tasks.Actor{Kind: tt.actor, Name: "x"})
			if _, err := c.RequestChanges(ctx, gate.ID, gate.Hash, "Keep the month."); err != nil {
				t.Fatal(err)
			}
			waitForEvents(t, c.db, task.ID, tasks.EventKind(tasks.AwaitingApproval), 2)
			const asked = "What the person asked for (JSON list, oldest first):\n[\"Keep the month.\"]"
			for i, call := range c.agent.steps() {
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
	config := strings.Replace(reworkConfig(2), `{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","check":true}`,
		`{"id":"implement","type":"agent","profile":"reviewer","prompt":"Write a draft."},{"id":"tests","type":"check"}`, 1)
	c := startContinueHub(t, config, sequence(
		reply("A draft.", "", 1), verdict("changes", "Too long."),
		reply("A short draft.", "", 1), verdict("approve", ""),
	))
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
	if len(calls) != 4 || !strings.Contains(calls[2].Prompt, "Reviewer feedback (JSON string):\n\"Too long.\"") {
		t.Fatalf("invocations = %d, want the draft again with the findings", len(calls))
	}
	if rounds := reviewRounds(t, c.db, task.ID); len(rounds) != 1 || rounds[0].Target != "implement" {
		t.Fatalf("rounds = %+v, want one back to the draft", rounds)
	}
}
