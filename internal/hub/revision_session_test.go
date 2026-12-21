package hub

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

// reviseConfig puts a read-only review step between the implementation and an
// approval whose revise field names the implementation.
func reviseConfig(base string) string {
	config := strings.Replace(base, `"profiles":{`, `"profiles":{"reviewer":{"adapter":"fake","access":"read_only"},`, 1)
	return strings.Replace(config, `{"id":"review","type":"approval","of":["implement"]}`,
		`{"id":"review","type":"agent","profile":"reviewer"},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement"}`, 1)
}

// requestRevision asks for changes at the only pending approval and returns the next one.
func requestRevision(t *testing.T, c *continueHub, feedback string) tasks.Approval {
	t.Helper()
	approval := soleApproval(t, c.db)
	if _, err := c.RequestChanges(t.Context(), approval.ID, approval.Hash, feedback); err != nil {
		t.Fatal(err)
	}
	return nextApproval(t, c.db, approval.ID)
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
	for _, tc := range []struct {
		name   string
		config string
	}{
		{"profile does not persist sessions", reviseConfig(continueConfig(0, ""))},
		{"step declares no handoff output", func() string {
			// A positive max_continues requires the handoff, so only a profile
			// without it can run a step that has none.
			config := reviseConfig(continueConfig(0, ""))
			start := strings.Index(config, `,"output":{"fields"`)
			end := strings.Index(config, `]}},`+"\n\t\t{\"id\":\"review\"")
			if start < 0 || end < 0 {
				t.Fatal("config shape changed")
			}
			return config[:start] + "}," + config[end+len(`]}},`):]
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := startContinueHub(t, tc.config, sequence(
				reply(doneReport, "implementer-session", 1), reply("review done", "reviewer-session", 1),
				reply(doneReport, "implementer-session-2", 1), reply("review done", "reviewer-session-2", 1)))
			task := c.submit(t, "repo")
			if gated := waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval); gated.ReviseSession != "" {
				t.Fatalf("a step that cannot continue stored a checkpoint: %+v", gated)
			}
			requestRevision(t, c, "Rename the helper.")
			calls := c.agent.steps()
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
	for _, tc := range []struct {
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
		t.Run(tc.name, func(t *testing.T) {
			c := startContinueHubOn(t, teamReviseConfig, sequence(
				reply(doneReport, "implementer-session", 1), reply(doneReport, "implementer-session-2", 1)), "original", tc.wrap)
			task := c.submit(t, "repo")
			if gated := waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval); gated.ReviseSession == "" {
				t.Fatalf("the role step stored no checkpoint: %+v", gated)
			}
			requestRevision(t, c, "Add a test.")
			calls := c.agent.steps()
			if len(calls) != 2 {
				t.Fatalf("invocations = %d, want 2", len(calls))
			}
			want := ""
			if tc.resumes {
				want = "implementer-session"
			}
			if calls[1].Session != want || !strings.Contains(calls[1].Prompt, "Add a test.") {
				t.Fatalf("revision session = %q, want %q (%+v)", calls[1].Session, want, calls[1])
			}
		})
	}
}

func resumeAfterQuota(c *continueHub) {
	c.clock.Advance(3 * time.Hour)
	c.notify.signal()
}

func TestQuotaPauseDuringTheRevisedStepRestartsFresh(t *testing.T) {
	quota := reply("paused", "implementer-session", 1)
	quota.Quota = &agents.QuotaError{ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	c := startContinueHub(t, reviseConfig(continueConfig(2, "")), sequence(
		reply(doneReport, "implementer-session", 1), reply("review done", "reviewer-session", 1),
		quota,
		reply(doneReport, "implementer-session-2", 1), reply("review done", "reviewer-session-2", 1)))
	task := c.submit(t, "repo")
	approval := waitForApproval(t, c)
	if _, err := c.RequestChanges(t.Context(), approval.ID, approval.Hash, "Rename the helper."); err != nil {
		t.Fatal(err)
	}
	paused := waitForStatus(t, c.db, task.ID, tasks.PausedQuota)
	if paused.Step != 0 {
		t.Fatalf("paused task = %+v, want the revised step", paused)
	}
	resumeAfterQuota(c)
	waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
	calls := c.agent.steps()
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
	quota := reply("paused", "reviewer-session-2", 1)
	quota.Quota = &agents.QuotaError{ResumeAt: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	c := startContinueHub(t, reviseConfig(continueConfig(2, "")), sequence(
		reply(doneReport, "implementer-session", 1), reply("review done", "reviewer-session", 1),
		reply(doneReport, "implementer-session", 1), quota,
		reply("review done", "reviewer-session-3", 1),
		reply(doneReport, "implementer-session", 1), reply("review done", "reviewer-session-4", 1)))
	task := c.submit(t, "repo")
	first := waitForApproval(t, c)
	checkpoint := waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval).ReviseSession
	if checkpoint == "" {
		t.Fatal("no checkpoint after the implementer finished")
	}
	if _, err := c.RequestChanges(t.Context(), first.ID, first.Hash, "Rename the helper."); err != nil {
		t.Fatal(err)
	}
	paused := waitForStatus(t, c.db, task.ID, tasks.PausedQuota)
	if paused.Step != 1 || paused.ReviseSession != checkpoint {
		t.Fatalf("review pause = %+v, want step 1 holding %q", paused, checkpoint)
	}
	resumeAfterQuota(c)
	second := nextApproval(t, c.db, first.ID)
	if gated := waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval); gated.ReviseSession != checkpoint {
		t.Fatalf("checkpoint after the resumed review = %q, want %q", gated.ReviseSession, checkpoint)
	}
	if _, err := c.RequestChanges(t.Context(), second.ID, second.Hash, "Add a test."); err != nil {
		t.Fatal(err)
	}
	nextApproval(t, c.db, second.ID)
	calls := c.agent.steps()
	if len(calls) != 7 {
		t.Fatalf("invocations = %d, want 7", len(calls))
	}
	for _, i := range []int{2, 5} {
		if calls[i].Session != "implementer-session" {
			t.Errorf("revision invocation %d = %+v", i, calls[i])
		}
	}
}

func waitForApproval(t *testing.T, c *continueHub) tasks.Approval {
	t.Helper()
	return waitForApprovals(t, c.db, 1)[0]
}
