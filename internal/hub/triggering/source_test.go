package triggering_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

const commitTrigger = `{"source":"git","project":"repo","branch":"develop",
	"target":{"workflow":"demo","inputs":{"brief":"{{.count}} on {{.branch}}: {{.title}} ({{.author}})"}}}`

type commitFixture struct {
	*hub.Hub
	t    *testing.T
	db   *sqlite.Store
	repo string
	now  time.Time
}

func newCommitFixture(t *testing.T, definition string) *commitFixture {
	t.Helper()
	f := &commitFixture{t: t, db: hubtest.OpenStore(t), repo: t.TempDir(), now: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	hubtest.FailureGit(t, f.repo, "init", "-q", "-b", "develop")
	f.commit("first")
	f.Hub = hub.New(hub.Deps{Store: f.db, Specs: hubtest.Adapters(), Workspace: gitws.New(), Now: func() time.Time { return f.now }})
	config := strings.Replace(string(hubtest.TriggerConfig(definition)), `"root":"/repo"`, `"root":`+string(hubtest.MustJSON(t, f.repo)), 1)
	if _, err := f.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *commitFixture) commit(title string) string {
	f.t.Helper()
	hubtest.FailureGit(f.t, f.repo, "commit", "-q", "--allow-empty", "-m", title)
	return hubtest.RecoveryGit(f.t, f.repo, "rev-parse", "HEAD")
}

// nextPoll polls a minute later and returns the inputs of the tasks so far.
func (f *commitFixture) nextPoll() []string {
	f.t.Helper()
	f.now = f.now.Add(time.Minute)
	hubtest.PollTimes(f.t, f.Hub, 2)
	inputs := hubtest.TaskInputs(f.t, f.db)
	slices.Sort(inputs)
	return inputs
}

func (f *commitFixture) want(got []string, want ...string) {
	f.t.Helper()
	for i := range want {
		want[i] = `{"brief":"` + want[i] + `"}`
	}
	if !slices.Equal(got, want) {
		f.t.Fatalf("tasks = %q, want %q", got, want)
	}
}

func TestCommitTriggerStartsOneTaskPerArrival(t *testing.T) {
	f := newCommitFixture(t, commitTrigger)
	f.want(f.nextPoll())
	f.commit("second")
	f.commit("third")
	f.want(f.nextPoll(), "2 on develop: third (test)")
	f.want(f.nextPoll(), "2 on develop: third (test)")

	hubtest.FailureGit(t, f.repo, "checkout", "-q", "-b", "other")
	f.commit("elsewhere")
	f.want(f.nextPoll(), "2 on develop: third (test)")

	// Going back brings no commit, and the next one counts from there.
	hubtest.FailureGit(t, f.repo, "checkout", "-q", "develop")
	hubtest.FailureGit(t, f.repo, "reset", "-q", "--hard", "HEAD~1")
	f.want(f.nextPoll(), "2 on develop: third (test)")
	f.commit("another")
	f.want(f.nextPoll(), "1 on develop: another (test)", "2 on develop: third (test)")
}

func withConditions(definition, conditions string) string {
	return strings.Replace(definition, `"target"`, `"conditions":`+conditions+`,"target"`, 1)
}

func (f *commitFixture) commitFile(name, title string) {
	f.t.Helper()
	path := filepath.Join(f.repo, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(title), 0o600); err != nil {
		f.t.Fatal(err)
	}
	hubtest.FailureGit(f.t, f.repo, "add", "--all")
	f.commit(title)
}

func TestCommitTriggerStartsOnlyWhenItsConditionsAreMet(t *testing.T) {
	f := newCommitFixture(t, withConditions(commitTrigger, `{"rules":[{"field":"title","is":"starts_with","value":"release"}]}`))
	f.nextPoll()
	f.commit("fix")
	f.want(f.nextPoll())
	events, err := f.db.TriggerEvents(t.Context(), "intake", 1)
	if err != nil || len(events) != 1 || events[0].Kind != tasks.TriggerSkipped || !strings.Contains(string(events[0].Data), `"conditions"`) {
		t.Fatalf("events = %+v, %v", events, err)
	}

	// The task speaks of the commit that met them, though a newer one came with it.
	f.commit("Release 2")
	f.commit("typo")
	f.want(f.nextPoll(), "2 on develop: Release 2 (test)")
	f.want(f.nextPoll(), "2 on develop: Release 2 (test)")
}

func TestCommitTriggerReadsTheFilesOfACommit(t *testing.T) {
	f := newCommitFixture(t, withConditions(commitTrigger, `{"rules":[{"field":"files","is":"starts_with","value":"docs/"}]}`))
	f.nextPoll()
	f.commitFile("main.go", "code")
	f.want(f.nextPoll())
	f.commitFile("docs/guía de uso.md", "guide")
	f.commitFile("other.go", "more code")
	f.commit("empty")
	f.want(f.nextPoll(), "3 on develop: guide (test)")

	// A merge brings the files of its branch.
	hubtest.FailureGit(t, f.repo, "checkout", "-q", "-b", "side")
	f.commitFile("docs/b.md", "side")
	hubtest.FailureGit(t, f.repo, "checkout", "-q", "develop")
	hubtest.FailureGit(t, f.repo, "merge", "-q", "--no-ff", "-m", "merged", "side")
	f.want(f.nextPoll(), "1 on develop: merged (test)", "3 on develop: guide (test)")
}

func TestCommitTriggerLeavesOutTheWorkOfTriggers(t *testing.T) {
	f := newCommitFixture(t, commitTrigger)
	f.nextPoll()
	f.commit("by a person")
	f.want(f.nextPoll(), "1 on develop: by a person (test)")
	started, err := f.db.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	deliver := func(id, title string) {
		t.Helper()
		data := []byte(`{"commit":"` + f.commit(title) + `"}`)
		if err := f.db.RecordTaskEvent(t.Context(), id, tasks.Event{Kind: tasks.DeliveryStarted, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	child, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"brief":"child"}`),
		ParentTaskID: started[0].ID, Source: "agent/" + started[0].ID, Key: "child"})
	if err != nil {
		t.Fatal(err)
	}
	own, _, err := f.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"brief":"own"}`)})
	if err != nil {
		t.Fatal(err)
	}
	before := []string{"1 on develop: by a person (test)", "child", "own"}

	deliver(started[0].ID, "of the trigger")
	deliver(child.ID, "of its child")
	f.want(f.nextPoll(), slices.Clone(before)...)

	deliver(own.ID, "asked by a person")
	f.want(f.nextPoll(), slices.Insert(slices.Clone(before), 0, "1 on develop: asked by a person (test)")...)
}

func TestCommitTriggerKeepsCommitsThatWaitForALimit(t *testing.T) {
	f := newCommitFixture(t, strings.Replace(commitTrigger, `"target"`, `"limits":{"max_per_hour":1},"target"`, 1))
	f.nextPoll()
	f.commit("second")
	f.want(f.nextPoll(), "1 on develop: second (test)")
	f.commit("third")
	f.nextPoll()
	f.commit("fourth")
	f.want(f.nextPoll(), "1 on develop: second (test)")
	f.now = f.now.Add(time.Hour)
	f.want(f.nextPoll(), "1 on develop: second (test)", "1 on develop: third (test)")
}

func TestCommitTriggerSaysThatTheBranchIsMissing(t *testing.T) {
	f := newCommitFixture(t, strings.Replace(commitTrigger, "develop", "nowhere", 1))
	hubtest.PollTimes(t, f.Hub, 1)
	state, err := f.db.TriggerState(t.Context(), "intake")
	if err != nil || !strings.Contains(state.LastError, "branch nowhere does not exist") {
		t.Fatalf("state = %+v, %v", state, err)
	}
}

func TestCommitTriggerSurvivesARewrittenHistory(t *testing.T) {
	f := newCommitFixture(t, commitTrigger)
	f.commit("second")
	f.nextPoll()
	hubtest.FailureGit(t, f.repo, "checkout", "-q", "--orphan", "rewritten")
	f.commit("new first")
	f.commit("new second")
	hubtest.FailureGit(t, f.repo, "branch", "-q", "-M", "develop")
	hubtest.FailureGit(t, f.repo, "reflog", "expire", "--expire=now", "--all")
	hubtest.FailureGit(t, f.repo, "gc", "-q", "--prune=now")
	f.want(f.nextPoll(), "1 on develop: new second (test)")
}

func TestCommitTriggerConfigurationErrors(t *testing.T) {
	for name, tt := range map[string]struct{ definition, want string }{
		"no branch":        {strings.Replace(commitTrigger, `"branch":"develop",`, "", 1), "branch must name"},
		"bad branch":       {strings.Replace(commitTrigger, "develop", "a..b", 1), "branch must name"},
		"cron":             {strings.Replace(commitTrigger, `"branch"`, `"cron":"* * * * *","branch"`, 1), "take only a branch"},
		"files template":   {strings.Replace(commitTrigger, "{{.count}}", "{{.files}}", 1), "files"},
		"condition":        {withConditions(commitTrigger, `{"rules":[{"field":"nope","is":"contains","value":"x"}]}`), "field must be one of"},
		"unknown field":    {strings.Replace(commitTrigger, "{{.count}}", "{{.nope}}", 1), "nope"},
		"branch of a cron": {strings.Replace(hubtest.MinuteTrigger, `"cron"`, `"branch":"develop","cron"`, 1), "only supported for git"},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
			h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Specs: hubtest.Adapters(), Now: func() time.Time { return now }})
			if _, err := h.Publish(t.Context(), hubtest.TriggerConfig(tt.definition), "none", true); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("publish = %v, want %q", err, tt.want)
			}
		})
	}
}
