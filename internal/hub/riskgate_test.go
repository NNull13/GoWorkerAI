package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

func patchOf(name string, added ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1,%d @@\n-old\n", name, name, name, name, len(added))
	for _, line := range added {
		b.WriteString("+" + line + "\n")
	}
	return b.String()
}

const cleanPatch = "diff --git a/internal/app/app.go b/internal/app/app.go\n--- a/internal/app/app.go\n+++ b/internal/app/app.go\n@@ -1 +1 @@\n-old\n+new\n"

func TestParsePatch(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, diff  string
		wantPaths   []string
		wantDeleted []string
		wantAdded   int
		wantUnread  bool
	}{
		{"modified", cleanPatch, []string{"internal/app/app.go"}, nil, 1, false},
		{"deleted", "diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-gone\n", []string{"old.go"}, []string{"old.go"}, 0, false},
		{"renamed", "diff --git a/a.go b/b.go\nsimilarity index 100%\nrename from a.go\nrename to b.go\n", []string{"a.go", "b.go"}, []string{"a.go"}, 0, false},
		{"quoted", "diff --git \"a/sp ace.go\" \"b/sp ace.go\"\n--- \"a/sp ace.go\"\n+++ \"b/sp ace.go\"\n@@ -0,0 +1 @@\n+x\n", []string{"sp ace.go"}, nil, 1, false},
		{"directory named with a b/ part", "diff --git a/sub b/f.go b/sub b/f.go\n--- a/sub b/f.go\n+++ b/sub b/f.go\n@@ -1 +1 @@\n-a\n+b\n", []string{"sub b/f.go"}, nil, 1, false},
		{"added line that looks like a header", patchOf("a.go", "++ b/x"), []string{"a.go"}, nil, 1, false},
		{"empty", "", nil, nil, 0, false},
		{"not a patch", "changed", nil, nil, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := parsePatch([]byte(tt.diff))
			var deleted []string
			for _, f := range got.files {
				if f.deleted {
					deleted = append(deleted, f.path)
				}
			}
			paths := got.paths()
			if len(paths) == 0 {
				paths = nil
			}
			if !slices.Equal(paths, tt.wantPaths) || !slices.Equal(deleted, tt.wantDeleted) || got.added != tt.wantAdded || got.unread != tt.wantUnread {
				t.Fatalf("parsePatch = %+v, want paths %q deleted %q added %d unread %v", got, tt.wantPaths, tt.wantDeleted, tt.wantAdded, tt.wantUnread)
			}
		})
	}
}

func renamePatch(from, to string) string {
	return "diff --git a/" + from + " b/" + to + "\nsimilarity index 100%\nrename from " + from + "\nrename to " + to + "\n"
}

// TestRailFactsAtTheLimits checks that a limit allows what is exactly at it
// and acts on one more.
func TestRailFactsAtTheLimits(t *testing.T) {
	t.Parallel()
	rails := workflows.ResolveRails(workflows.Rails{
		Diff: workflows.DiffRails{MaxLines: 4, RequireApprovalOverLines: 2, MaxDeletedFiles: 1},
	})
	deleted := func(names ...string) string {
		var b strings.Builder
		for _, name := range names {
			b.WriteString("diff --git a/" + name + " b/" + name + "\ndeleted file mode 100644\n--- a/" + name + "\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n")
		}
		return b.String()
	}
	for _, tt := range []struct {
		name, diff string
		want       []string
	}{
		{"at the approval limit", patchOf("a.go", "x"), nil},
		{"over the approval limit", patchOf("a.go", "x", "y"), []string{"require diff.require_approval_over_lines: 3 changed lines, more than 2"}},
		{"at the line limit", patchOf("a.go", "x", "y", "z"), []string{"require diff.require_approval_over_lines: 4 changed lines, more than 2"}},
		{"over the line limit", patchOf("a.go", "x", "y", "z", "w"), []string{
			"block diff.max_lines: 5 changed lines, more than 4",
			"require diff.require_approval_over_lines: 5 changed lines, more than 2"}},
		{"at the deleted files limit", deleted("a.go"), nil},
		{"moved files are not deleted", renamePatch("a.go", "x/a.go") + renamePatch("b.go", "x/b.go") + deleted("c.go"), nil},
		{"over the deleted files limit", deleted("a.go", "b.go"), []string{"block diff.max_deleted_files: 2 deleted files, more than 1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, f := range railFacts(rails, parsePatch([]byte(tt.diff))) {
				got = append(got, f.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("facts = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMatchPath(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		pattern, name string
		want          bool
	}{
		{".github/workflows/**", ".github/workflows/ci.yml", true},
		{".github/workflows/**", ".github/dependabot.yml", false},
		{"**/*.pem", "certs/dev/key.pem", true},
		{"**/*.pem", "key.pem", true},
		{".env*", ".env.local", true},
		{".env*", "config/.env", true},
		{"internal/storage/**", "internal/storage/sqlite/store.go", true},
		{"internal/storage/**", "internal/storagex/a.go", false},
		{"go.mod", "tools/go.mod", true},
		{"docs/*.md", "docs/sub/a.md", false},
	} {
		if got := matchPath(tt.pattern, tt.name); got != tt.want {
			t.Errorf("matchPath(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestRailFacts(t *testing.T) {
	t.Parallel()
	limits := workflows.ResolveRails(workflows.Rails{
		Paths:   workflows.PathRails{RequireApproval: []string{"internal/storage/**"}},
		Diff:    workflows.DiffRails{MaxLines: 3, RequireApprovalOverLines: 1, MaxDeletedFiles: 1},
		Secrets: workflows.SecretRails{Patterns: []string{`internal-[0-9]{6}`}},
	})
	accented := workflows.ResolveRails(workflows.Rails{Paths: workflows.PathRails{RequireApproval: []string{"docs/caf\u00e9.md"}}})
	for _, tt := range []struct {
		name, diff string
		rails      workflows.Rails
		want       []string
	}{
		{"clean", cleanPatch, workflows.DefaultRails(), nil},
		{"empty", "", workflows.DefaultRails(), []string{"elevated diff: the change is empty"}},
		{"unreadable", "changed", workflows.DefaultRails(), []string{"require diff: the change could not be read as a patch"}},
		{"denied path", patchOf(".github/workflows/ci.yml", "x"), workflows.DefaultRails(),
			[]string{"block paths.deny: .github/workflows/ci.yml matches .github/workflows/**"}},
		{"builtin secret", patchOf("a.go", `key := "AKIAABCDEFGHIJKLMNOP"`), workflows.DefaultRails(),
			[]string{"block secrets: AWS access key in a.go"}},
		{"private key", patchOf("a.txt", "-----BEGIN RSA PRIVATE KEY-----"), workflows.DefaultRails(),
			[]string{"block secrets: private key in a.txt"}},
		{"rename out of a denied path", renamePatch(".github/workflows/ci.yml", "ci.yml"), workflows.DefaultRails(),
			[]string{"block paths.deny: .github/workflows/ci.yml matches .github/workflows/**"}},
		{"rename into a denied path", renamePatch("ci.yml", ".github/workflows/ci.yml"), workflows.DefaultRails(),
			[]string{"block paths.deny: .github/workflows/ci.yml matches .github/workflows/**"}},
		{"quoted path with an accent", "diff --git \"a/docs/caf\\303\\251.md\" \"b/docs/caf\\303\\251.md\"\n--- \"a/docs/caf\\303\\251.md\"\n+++ \"b/docs/caf\\303\\251.md\"\n@@ -1 +1 @@\n-a\n+b\n", accented,
			[]string{"require paths.require_approval: docs/caf\u00e9.md matches docs/caf\u00e9.md"}},
		{"mode change only", "diff --git a/internal/storage/run.sh b/internal/storage/run.sh\nold mode 100644\nnew mode 100755\n", limits,
			[]string{"require paths.require_approval: internal/storage/run.sh matches internal/storage/**"}},
		{"dependency manifest", patchOf("go.mod", "require x v1"), workflows.DefaultRails(),
			[]string{"elevated dependencies: go.mod"}},
		{"limits and custom secret", patchOf("internal/storage/db.go", "a", "b", "token internal-123456"), limits, []string{
			"block secrets: secret pattern \"internal-[0-9]{6}\" in internal/storage/db.go",
			"block diff.max_lines: 4 changed lines, more than 3",
			"require paths.require_approval: internal/storage/db.go matches internal/storage/**",
			"require diff.require_approval_over_lines: 4 changed lines, more than 1",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, f := range railFacts(tt.rails, parsePatch([]byte(tt.diff))) {
				got = append(got, f.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("facts = %q, want %q", got, tt.want)
			}
		})
	}
}

// judgeConfig is implement (with its check), a read-only review whose handoff
// the approval reads as its judge, and the approval. gate adds fields to the
// approval step; rails adds workflow rails.
func judgeConfig(gate, rails string) string {
	return `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"dev":{"adapter":"fake","access":"edit"},"reviewer":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],` + rails + `"steps":[
		{"id":"implement","type":"agent","profile":"dev","prompt":"Implement.","check":true},
		{"id":"review","type":"agent","profile":"reviewer","prompt":"Review.","output":{"fields":[
			{"name":"verdict","type":"string","required":true,"max_bytes":10,"enum":["approve","changes"]},
			{"name":"needs_human","type":"boolean"},
			{"name":"risk_reasons","type":"string","max_bytes":200}]}},
		{"id":"gate","type":"approval","of":["implement","review"],"revise":"implement","judge":"review"` + gate + `}
	]}},
	"approvals":{"timeout":"1h"}
}`
}

func judged(verdict string, needsHuman bool, reasons string) fake.Config {
	return reply(fmt.Sprintf("Reviewed.\n```json\n{\"verdict\":%q,\"needs_human\":%v,\"risk_reasons\":%q}\n```", verdict, needsHuman, reasons), "", 1)
}

// alternate answers implement and review in turn, for any number of rounds.
func alternate(review fake.Config) invocationScript {
	return func(_ string, n int, _ agents.Step) (fake.Config, error) {
		if n%2 == 0 {
			return implemented(), nil
		}
		return review, nil
	}
}

type gateEvent struct {
	ApprovalID string               `json:"approval_id"`
	Policy     string               `json:"policy"`
	Outcome    string               `json:"outcome"`
	Facts      []string             `json:"facts"`
	Judge      *workflows.Judgement `json:"judge"`
	Reason     string               `json:"reason"`
	Actor      tasks.Actor          `json:"actor"`
}

func gateEvents(t *testing.T, db storage.Reader, id string, kind tasks.EventKind) []gateEvent {
	t.Helper()
	events, err := db.Events(t.Context(), id, kind)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]gateEvent, len(events))
	for i, event := range events {
		if len(event.Data) > maxRiskEventBytes {
			t.Fatalf("%s event is %d bytes", kind, len(event.Data))
		}
		if err := json.Unmarshal(event.Data, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func approvalRisk(t *testing.T, approval tasks.Approval) riskReport {
	t.Helper()
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(approval.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	var report riskReport
	if err := json.Unmarshal(subject.Risk, &report); err != nil {
		t.Fatalf("approval subject risk = %s: %v", subject.Risk, err)
	}
	return report
}

func TestRiskGateApprovesWithoutAPerson(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		script       invocationScript
		wantPolicy   string
		wantJudge    bool
	}{
		{"judge approves a clean checked change", judgeConfig("", ""), alternate(judged("approve", false, "")), workflows.ApprovalByRisk, true},
		{"never approves what by_risk would ask about", judgeConfig(`,"policy":"never"`, ""), alternate(judged("approve", false, "")), workflows.ApprovalNever, true},
		{"confined run without a judge", strings.Replace(strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1),
			`"check":true`, `"check":true,"context":{"touches":["internal/app/"]}`, 1), alternate(judged("approve", false, "")), workflows.ApprovalByRisk, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := startContinueHubOn(t, tt.config, tt.script, cleanPatch, func(db storage.Store) storage.Store { return db })
			task := c.submit(t, "repo")
			done := waitForStatus(t, c.db, task.ID, tasks.Succeeded)
			if done.Delivery == nil || done.Delivery.Branch != "goworker/"+task.ID {
				t.Fatalf("delivery = %+v, want branch goworker/%s", done.Delivery, task.ID)
			}
			auto := gateEvents(t, c.db, task.ID, tasks.ApprovalAuto)
			if len(auto) != 1 || auto[0].Outcome != workflows.GateApprove || auto[0].Policy != tt.wantPolicy || auto[0].ApprovalID == "" || auto[0].Actor.Kind != tasks.ActorAuto || len(auto[0].Facts) != 0 {
				t.Fatalf("approval_auto = %+v", auto)
			}
			if (auto[0].Judge != nil) != tt.wantJudge || (tt.wantJudge && auto[0].Judge.Verdict != "approve") {
				t.Fatalf("approval_auto judge = %+v", auto[0].Judge)
			}
			approval, err := c.db.Approval(t.Context(), auto[0].ApprovalID)
			if err != nil || approval.State != tasks.Approved {
				t.Fatalf("approval = %+v, %v", approval, err)
			}
			approved, err := c.db.Events(t.Context(), task.ID, tasks.ApprovalApproved)
			if err != nil || len(approved) != 1 || !strings.Contains(string(approved[0].Data), `"reason":"auto:`+tt.wantPolicy+`"`) {
				t.Fatalf("approval_approved = %+v, %v", approved, err)
			}
		})
	}
}

// listingStore lists the pending approvals while an automatic decision is
// being taken, as a client that polls would.
type listingStore struct {
	*sqlite.Store
	list   func() ([]tasks.Approval, error)
	listed chan []tasks.Approval
}

func (s *listingStore) RecordTaskEvent(ctx context.Context, id string, event tasks.Event) error {
	if event.Kind == tasks.ApprovalAuto {
		go func() {
			approvals, err := s.list()
			if err != nil {
				approvals = []tasks.Approval{{ID: err.Error()}}
			}
			s.listed <- approvals
		}()
		// A listing that does not wait for the decision ends well before this.
		time.Sleep(50 * time.Millisecond)
	}
	return s.Store.RecordTaskEvent(ctx, id, event)
}

func TestPendingApprovalsLeaveOutAnAutomaticDecision(t *testing.T) {
	store := &listingStore{listed: make(chan []tasks.Approval, 1)}
	c := startContinueHubOn(t, judgeConfig("", ""), alternate(judged("approve", false, "")), cleanPatch, func(db storage.Store) storage.Store {
		store.Store = db.(*sqlite.Store)
		return store
	})
	store.list = func() ([]tasks.Approval, error) { return c.PendingApprovals(context.Background()) }
	task := c.submit(t, "repo")
	waitForStatus(t, c.db, task.ID, tasks.Succeeded)
	if listed := <-store.listed; len(listed) != 0 {
		t.Fatalf("pending approvals during the automatic decision = %+v, want none", listed)
	}
}

func TestRiskGateAsksAPerson(t *testing.T) {
	// A confined run whose approval names no judge.
	undeclared := strings.Replace(strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1),
		`"check":true`, `"check":true,"context":{"touches":["internal/app/"]}`, 1)
	for _, tt := range []struct {
		name, config, diff string
		script             invocationScript
		wantWhy            []string
	}{
		{"rails require a person", judgeConfig("", `"rails":{"paths":{"require_approval":["internal/storage/**"]}},`),
			patchOf("internal/storage/db.go", "x"), alternate(judged("approve", false, "")),
			[]string{"require paths.require_approval: internal/storage/db.go matches internal/storage/**"}},
		{"judge asks for a person", judgeConfig("", ""), cleanPatch, alternate(judged("approve", true, "touches sign-in")),
			[]string{"the judge asks for a person: touches sign-in"}},
		{"judge asks for changes", judgeConfig("", ""), cleanPatch, alternate(judged("changes", false, "")),
			[]string{`the judge verdict is "changes"`}},
		{"policy always behaves as before", judgeConfig(`,"policy":"always"`, ""), cleanPatch, alternate(judged("approve", false, "")),
			[]string{"the approval policy is always"}},
		{"no judge and not confined", strings.Replace(judgeConfig("", ""), `,"judge":"review"`, "", 1), cleanPatch, alternate(judged("approve", false, "")),
			[]string{"no judge, and the run was not confined"}},
		{"undeclared reviewer asks for changes", undeclared, cleanPatch, alternate(judged("changes", false, "")),
			[]string{`the judge verdict is "changes"`}},
		{"undeclared reviewer asks for a person", undeclared, cleanPatch, alternate(judged("approve", true, "touches sign-in")),
			[]string{"the judge asks for a person: touches sign-in"}},
		{"undeclared reviewer objects under never", strings.Replace(undeclared, `"type":"approval"`, `"type":"approval","policy":"never"`, 1), cleanPatch, alternate(judged("changes", false, "")),
			[]string{`the judge verdict is "changes"`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := startContinueHubOn(t, tt.config, tt.script, tt.diff, func(db storage.Store) storage.Store { return db })
			task := c.submit(t, "repo")
			waitForStatus(t, c.db, task.ID, tasks.AwaitingApproval)
			approval := soleApproval(t, c.db)
			report := approvalRisk(t, approval)
			if report.Outcome != workflows.GateHuman || !slices.Equal(report.Why, tt.wantWhy) {
				t.Fatalf("risk = %+v, want why %q", report, tt.wantWhy)
			}
			if auto := gateEvents(t, c.db, task.ID, tasks.ApprovalAuto); len(auto) != 0 {
				t.Fatalf("approval_auto = %+v, want none", auto)
			}
		})
	}
}

// humanApproval waits for the task's pending approval that follows the
// given number of revisions.
func humanApproval(t *testing.T, db storage.Reader, id string, revisions int) tasks.Approval {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		items, err := db.Approvals(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		task, err := db.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && items[0].Revisions == revisions && task.Status == tasks.AwaitingApproval {
			return items[0]
		}
		if task.Status.Terminal() || time.Now().After(deadline) {
			t.Fatalf("task = %+v, approvals = %+v, want one after %d revisions", task, items, revisions)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRiskGateSendsABlockedChangeBackThenWaitsForAForcedApproval(t *testing.T) {
	secret := patchOf("internal/app/app.go", `key := "AKIAABCDEFGHIJKLMNOP"`)
	c := startContinueHubOn(t, judgeConfig(`,"policy":"never","max_revisions":1`, ""), alternate(judged("approve", false, "")), secret,
		func(db storage.Store) storage.Store { return db })
	task := c.submit(t, "repo")
	// The first approval went back to the work; the second waits for a person.
	approval := humanApproval(t, c.db, task.ID, 1)
	calls := c.agent.steps()
	if len(calls) != 4 || !strings.Contains(calls[2].Prompt, "The hub's rails block this change") || strings.Contains(calls[2].Prompt, "AKIA") {
		t.Fatalf("invocations = %d, revised prompt = %q", len(calls), calls[min(2, len(calls)-1)].Prompt)
	}
	report := approvalRisk(t, approval)
	if !report.blocked() || report.Outcome != workflows.GateHuman ||
		!slices.Equal(report.Why, []string{"block secrets: AWS access key in internal/app/app.go"}) {
		t.Fatalf("risk = %+v", report)
	}
	auto := gateEvents(t, c.db, task.ID, tasks.ApprovalAuto)
	if len(auto) != 1 || auto[0].Outcome != workflows.GateRequestChanges || auto[0].ApprovalID == "" || auto[0].Actor.Kind != tasks.ActorAuto || len(auto[0].Facts) != 1 {
		t.Fatalf("approval_auto = %+v, want only the automatic revision", auto)
	}

	ctx := tasks.WithActor(t.Context(), tasks.Actor{Kind: tasks.ActorOperator})
	_, err := c.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, "  ")
	var hubErr *Error
	if !errors.As(err, &hubErr) || hubErr.Kind != ReasonRequired {
		t.Fatalf("approve without a reason = %v, want %v", err, ReasonRequired)
	}
	if forced := gateEvents(t, c.db, task.ID, tasks.ApprovalForced); len(forced) != 0 {
		t.Fatalf("approval_forced before the decision = %+v", forced)
	}
	if _, err := c.Decide(ctx, approval.ID, approval.Hash, tasks.Approve, "test fixture key"); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, c.db, task.ID, tasks.Succeeded)
	forced := gateEvents(t, c.db, task.ID, tasks.ApprovalForced)
	if len(forced) != 1 || forced[0].ApprovalID != approval.ID || forced[0].Reason != "test fixture key" || forced[0].Actor.Kind != tasks.ActorOperator ||
		!slices.Equal(forced[0].Facts, []string{"block secrets: AWS access key in internal/app/app.go"}) {
		t.Fatalf("approval_forced = %+v", forced)
	}
}

func TestRiskGateAppliesRailsNarrowedAfterAdmission(t *testing.T) {
	for _, tt := range []struct {
		name, rails   string
		wantRevisions int
		wantWhy       []string
	}{
		{"require", `"rails":{"paths":{"require_approval":["internal/storage/**"]}},`, 0,
			[]string{"require paths.require_approval: internal/storage/db.go matches internal/storage/**"}},
		{"block", `"rails":{"diff":{"max_lines":1}},`, 1,
			[]string{"block diff.max_lines: 2 changed lines, more than 1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			release := make(chan struct{})
			script := func(_ string, n int, _ agents.Step) (fake.Config, error) {
				if n == 0 {
					<-release
				}
				return alternate(judged("approve", false, ""))("", n, agents.Step{})
			}
			config := judgeConfig(`,"max_revisions":1`, "")
			c := startContinueHubOn(t, config, script, patchOf("internal/storage/db.go", "x"), func(db storage.Store) storage.Store { return db })
			task := c.submit(t, "repo")
			waitForStatus(t, c.db, task.ID, tasks.Running)
			active, err := c.db.Active(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// Narrowing rails needs no confirmation and keeps the running task.
			if _, err := c.Publish(t.Context(), []byte(judgeConfig(`,"max_revisions":1`, tt.rails)), active.ID, false); err != nil {
				t.Fatal(err)
			}
			close(release)
			report := approvalRisk(t, humanApproval(t, c.db, task.ID, tt.wantRevisions))
			if report.Outcome != workflows.GateHuman || !slices.Equal(report.Why, tt.wantWhy) {
				t.Fatalf("risk = %+v, want why %q", report, tt.wantWhy)
			}
		})
	}
}

func TestPatchChangedFiles(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, diff string
		want       []workflows.ChangedFile
	}{
		{"added", "diff --git a/new.go b/new.go\nnew file mode 100644\n--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+a\n+b\n",
			[]workflows.ChangedFile{{Path: "new.go", Status: workflows.ChangeAdded, Added: 2}}},
		{"modified", cleanPatch,
			[]workflows.ChangedFile{{Path: "internal/app/app.go", Status: workflows.ChangeModified, Added: 1, Removed: 1}}},
		{"deleted", "diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-x\n-y\n",
			[]workflows.ChangedFile{{Path: "old.go", Status: workflows.ChangeDeleted, Removed: 2}}},
		{"renamed", "diff --git a/a.go b/b.go\nsimilarity index 90%\nrename from a.go\nrename to b.go\n--- a/a.go\n+++ b/b.go\n@@ -1 +1 @@\n-old\n+new\n",
			[]workflows.ChangedFile{{Path: "b.go", Status: workflows.ChangeRenamed, From: "a.go", Added: 1, Removed: 1}}},
		{"quoted path", "diff --git \"a/sp ace.go\" \"b/sp ace.go\"\nnew file mode 100644\n--- /dev/null\n+++ \"b/sp ace.go\"\n@@ -0,0 +1 @@\n+x\n",
			[]workflows.ChangedFile{{Path: "sp ace.go", Status: workflows.ChangeAdded, Added: 1}}},
		{"empty", "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := parsePatch([]byte(tt.diff)).changedFiles(); !slices.Equal(got, tt.want) {
				t.Fatalf("changedFiles = %+v, want %+v", got, tt.want)
			}
		})
	}
}
