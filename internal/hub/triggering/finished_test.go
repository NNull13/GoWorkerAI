package triggering_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const chainConfig = `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"},"other":{"root":"/other"}},"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{
		"build":{"projects":["repo","other"],"inputs":{"brief":{"type":"string","max_bytes":200},"level":{"type":"integer"}},"steps":[{"id":"work","type":"agent","profile":"agent"}]},
		"notes":{"projects":["repo"],"inputs":{"text":{"type":"string","required":true,"max_bytes":300}},"steps":[{"id":"work","type":"agent","profile":"agent"}]},
		"alert":{"projects":["repo"],"inputs":{"text":{"type":"string","max_bytes":300}},"steps":[{"id":"work","type":"agent","profile":"agent"}]}
	},"triggers":{%s}}`

const notesAfterBuild = `"intake":{"source":"workflow","project":"repo","after":"build",
	"target":{"workflow":"notes","inputs":{"text":"{{.task}} {{.status}}: {{.inputs.brief}} / {{.result}} @ {{.branch}}"}}}`

type chainFixture struct {
	*hub.Hub
	t   *testing.T
	db  *sqlite.Store
	now time.Time
}

func newChainFixture(t *testing.T, definitions ...string) *chainFixture {
	t.Helper()
	f := &chainFixture{t: t, db: hubtest.OpenStore(t), now: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	f.Hub = hub.New(hub.Deps{Store: f.db, Specs: hubtest.Adapters(), Now: func() time.Time { return f.now }})
	f.publish(definitions...)
	return f
}

func (f *chainFixture) publish(definitions ...string) {
	f.t.Helper()
	expected := "none"
	if active, err := f.db.Active(f.t.Context()); err == nil {
		expected = active.ID
	}
	if _, err := f.Publish(f.t.Context(), fmt.Appendf(nil, chainConfig, strings.Join(definitions, ",")), expected, true); err != nil {
		f.t.Fatal(err)
	}
}

// build submits a task of the workflow that the others wait for.
func (f *chainFixture) build(project, inputs, parent string) string {
	f.t.Helper()
	task, _, err := f.Submit(f.t.Context(), storage.Request{Workflow: "build", Project: project, Inputs: []byte(inputs), ParentTaskID: parent})
	if err != nil {
		f.t.Fatal(err)
	}
	return task.ID
}

// end runs a queued task: its agent answers and it ends with a status.
func (f *chainFixture) end(id, answer string, status tasks.Status, delivery tasks.Delivery) {
	f.t.Helper()
	task, err := f.db.Claim(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	if task.ID != id {
		f.t.Fatalf("claimed %s, want %s", task.ID, id)
	}
	evidence := fmt.Appendf(nil, `{"step":"work","output":%q}`, answer)
	if err := f.db.Advance(f.t.Context(), id, task.AttemptID, storage.StepCompletion{Evidence: evidence}); err != nil {
		f.t.Fatal(err)
	}
	if status == tasks.TaskRejected {
		hash := strings.Repeat("a", 64)
		err := f.db.PauseApproval(f.t.Context(), id, task.AttemptID, storage.Gate{Hash: hash, Subject: []byte(`{}`), Expires: time.Now().Add(time.Hour)})
		if err == nil {
			_, err = f.db.Decide(f.t.Context(), hubtest.SoleApproval(f.t, f.db).ID, hash, tasks.Reject, "")
		}
		if err != nil {
			f.t.Fatal(err)
		}
		return
	}
	if err := f.db.Finish(f.t.Context(), id, task.AttemptID, status, "", delivery); err != nil {
		f.t.Fatal(err)
	}
}

// started polls a second later and returns the inputs of the tasks of a workflow.
func (f *chainFixture) started(workflow string) []string {
	f.t.Helper()
	f.now = f.now.Add(time.Second)
	hubtest.PollTimes(f.t, f.Hub, 2)
	items, err := f.db.List(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	var inputs []string
	for _, task := range items {
		if task.Workflow == workflow {
			inputs = append(inputs, string(task.Inputs))
		}
	}
	return inputs
}

func (f *chainFixture) want(workflow string, want ...string) {
	f.t.Helper()
	for i := range want {
		want[i] = `{"text":"` + want[i] + `"}`
	}
	if got := f.started(workflow); !slices.Equal(got, want) {
		f.t.Fatalf("%s = %q, want %q", workflow, got, want)
	}
}

func TestWorkflowTriggerStartsWhenAnotherEnds(t *testing.T) {
	f := newChainFixture(t, notesAfterBuild)
	first := f.build("repo", `{"brief":"add login"}`, "")
	elsewhere := f.build("other", `{"brief":"add login"}`, "")
	f.want("notes")
	f.end(first, "done", tasks.Succeeded, tasks.Delivery{Branch: "goworker/t_0001", Commit: "abc"})
	f.end(elsewhere, "done", tasks.Succeeded, tasks.Delivery{})
	f.want("notes", "t_0001 succeeded: add login / done @ goworker/t_0001")
	f.want("notes", "t_0001 succeeded: add login / done @ goworker/t_0001")

	// One that failed is not the end that it waits for. What an input lacks is empty.
	f.end("t_0003", "noted", tasks.Succeeded, tasks.Delivery{})
	f.end(f.build("repo", `{}`, ""), "no", tasks.Failed, tasks.Delivery{})
	f.end(f.build("repo", `{}`, ""), "yes", tasks.Succeeded, tasks.Delivery{})
	f.want("notes", "t_0001 succeeded: add login / done @ goworker/t_0001", "t_0005 succeeded:  / yes @ ")
}

func TestWorkflowTriggerCountsOnlyWhatEndsAfterItsPublication(t *testing.T) {
	f := newChainFixture(t)
	f.end(f.build("repo", `{}`, ""), "old", tasks.Succeeded, tasks.Delivery{})
	f.publish(notesAfterBuild)
	f.end(f.build("repo", `{}`, ""), "new", tasks.Succeeded, tasks.Delivery{})
	f.want("notes", "t_0002 succeeded:  / new @ ")

	// Another outcome is another source, and it starts from there too.
	f.end("t_0003", "noted", tasks.Succeeded, tasks.Delivery{})
	f.end(f.build("repo", `{}`, ""), "broken", tasks.Failed, tasks.Delivery{})
	f.publish(strings.Replace(notesAfterBuild, `"after":"build"`, `"after":"build","outcome":"failed"`, 1))
	f.want("notes", "t_0002 succeeded:  / new @ ")
	f.end(f.build("repo", `{}`, ""), "rejected", tasks.TaskRejected, tasks.Delivery{})
	f.want("notes", "t_0002 succeeded:  / new @ ", "t_0005 rejected:  / rejected @ ")
}

func TestWorkflowTriggerWaitsForTheDeliveryOfTheWork(t *testing.T) {
	f := newChainFixture(t, notesAfterBuild)
	id := f.build("repo", `{}`, "")
	f.end(id, "done", tasks.Succeeded, tasks.Delivery{Branch: "goworker/t_0001", Commit: "abc", Into: "develop", Method: "merge"})
	f.want("notes")
	f.now = f.now.Add(2 * time.Minute)
	f.want("notes")
	if err := f.db.RecordTaskEvent(t.Context(), id, tasks.Event{Kind: tasks.Delivered, Data: []byte(`{"into":"develop","commit":"def"}`)}); err != nil {
		t.Fatal(err)
	}
	f.want("notes", "t_0001 succeeded:  / done @ develop")

	// A delivery that a person repeats is not another end.
	if err := f.db.RecordTaskEvent(t.Context(), id, tasks.Event{Kind: tasks.Delivered, Data: []byte(`{"into":"main","commit":"def"}`)}); err != nil {
		t.Fatal(err)
	}
	f.want("notes", "t_0001 succeeded:  / done @ develop")
}

// A task that ends while the daemon is off, or before its cursor is saved, starts one.
func TestWorkflowTriggerSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	f := &chainFixture{t: t, db: db, now: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	restart := func(store storage.Store) {
		f.Hub = hub.New(hub.Deps{Store: store, Specs: hubtest.Adapters(), Now: func() time.Time { return f.now }})
	}
	restart(db)
	f.publish(notesAfterBuild)
	f.want("notes")
	f.end(f.build("repo", `{}`, ""), "done", tasks.Succeeded, tasks.Delivery{})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if f.db, err = sqlite.Open(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })

	cut := errors.New("power cut")
	restart(triggerCheckpointFailure{f.db, cut})
	if err := f.PollTriggers(t.Context()); !errors.Is(err, cut) {
		t.Fatalf("poll = %v, want the cut after the admission", err)
	}
	restart(f.db)
	f.want("notes", "t_0001 succeeded:  / done @ ")
	f.want("notes", "t_0001 succeeded:  / done @ ")
}

func TestWorkflowTriggersChain(t *testing.T) {
	alert := `"alert":{"source":"workflow","project":"repo","after":"notes","outcome":"any",
		"conditions":{"rules":[{"field":"result","is":"contains","value":"breaking"}]},"target":{"workflow":"alert","inputs":{"text":"{{.title}}"}}}`
	f := newChainFixture(t, notesAfterBuild, alert)
	f.end(f.build("repo", `{"brief":"b"}`, ""), "done", tasks.Succeeded, tasks.Delivery{})
	f.want("notes", "t_0001 succeeded: b / done @ ")
	f.end("t_0002", "Breaking change", tasks.Succeeded, tasks.Delivery{})
	f.want("alert", "t_0001 succeeded: b / done @")

	// An agent of the last one submits the first: the chain would start over and over.
	child := f.build("repo", `{"brief":"again"}`, "t_0003")
	f.end("t_0003", "", tasks.Succeeded, tasks.Delivery{})
	f.end(child, "done", tasks.Succeeded, tasks.Delivery{})
	f.want("notes", "t_0001 succeeded: b / done @ ")
	events, err := f.db.TriggerEvents(t.Context(), "intake", 1)
	if err != nil || len(events) != 1 || events[0].Kind != tasks.TriggerSkipped || !strings.Contains(string(events[0].Data), `"reason":"own_chain"`) {
		t.Fatalf("events = %+v, %v, want the reason", events, err)
	}
	// The same work from a person counts.
	f.end(f.build("repo", `{"brief":"mine"}`, ""), "done", tasks.Succeeded, tasks.Delivery{})
	f.want("notes", "t_0001 succeeded: b / done @ ", "t_0005 succeeded: mine / done @ ")
}

func TestWorkflowTriggerTrialAndStart(t *testing.T) {
	f := newChainFixture(t)
	f.end(f.build("repo", `{"brief":"one\ntwo"}`, ""), "a", tasks.Succeeded, tasks.Delivery{})
	f.end(f.build("repo", `{}`, ""), "b", tasks.Succeeded, tasks.Delivery{})
	f.publish(notesAfterBuild)
	trials, err := f.TryTrigger(t.Context(), "intake", nil, nil, "")
	if err != nil || len(trials) != 2 || trials[0].Title != "build" || trials[1].Title != "one" || trials[1].Key != "t_0001" || trials[1].At.IsZero() {
		t.Fatalf("trials = %+v, %v", trials, err)
	}
	wantStart(t, f.Hub, "t_0001", "t_0003", false)
	wantStart(t, f.Hub, "t_0001", "t_0003", true)
	f.want("notes", `t_0001 succeeded: one\ntwo / a @ `)
}

func TestWorkflowTriggerPassesADecimalOn(t *testing.T) {
	const amount = `"inputs":{"amount":{"type":"decimal","required":true}},"steps":[{"id":"work","type":"agent","profile":"agent"}]`
	const config = `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"build":{"projects":["repo"],` + amount + `},"notes":{"projects":["repo"],` + amount + `}},
		"triggers":{"intake":{"source":"workflow","project":"repo","after":"build","target":{"workflow":"notes","inputs":{"amount":"{{.inputs.amount}}"}}}}}`
	f := newChainFixture(t)
	active, err := f.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Publish(t.Context(), []byte(config), active.ID, true); err != nil {
		t.Fatal(err)
	}
	f.end(f.build("repo", `{"amount":1000.50}`, ""), "done", tasks.Succeeded, tasks.Delivery{})
	if got := f.started("notes"); !slices.Equal(got, []string{`{"amount":1000.5}`}) {
		t.Fatalf("notes = %q, want the same amount", got)
	}
}

func TestWorkflowTriggerConfigurationErrors(t *testing.T) {
	h := hub.New(hub.Deps{Store: hubtest.OpenStore(t), Specs: hubtest.Adapters()})
	trigger := func(id, after, target string) string {
		return fmt.Sprintf(`%q:{"source":"workflow","project":"repo","after":%q,"target":{"workflow":%q}}`, id, after, target)
	}
	for _, tt := range []struct{ name, definitions, want string }{
		{"itself", trigger("a", "alert", "alert"), "without end"},
		{"a circle", strings.Join([]string{trigger("a", "alert", "build"), notesAfterBuild, trigger("c", "notes", "alert")}, ","), "without end"},
		{"no workflow", trigger("a", "", "alert"), "after must name a workflow"},
		{"unknown workflow", trigger("a", "nope", "alert"), "after must name a workflow"},
		{"another project", strings.Replace(notesAfterBuild, `"after":"build"`, `"after":"alert","project":"other"`, 1), ""},
		{"outcome", strings.Replace(notesAfterBuild, `"after"`, `"outcome":"done","after"`, 1), "outcome must be"},
		{"a cron", strings.Replace(notesAfterBuild, `"after"`, `"cron":"* * * * *","after"`, 1), "take only after and outcome"},
		{"an input that it does not have", strings.Replace(notesAfterBuild, ".inputs.brief", ".inputs.title", 1), "map has no entry"},
		{"after for a schedule", `"a":{"source":"schedule","project":"repo","cron":"* * * * *","after":"build","target":{"workflow":"alert"}}`, "only supported for workflow"},
	} {
		_, err := h.Publish(t.Context(), fmt.Appendf(nil, chainConfig, tt.definitions), "none", true)
		var failure *fault.Error
		if !errors.As(err, &failure) || failure.Kind != fault.ConfigInvalid || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
	// Two that start the same workflow are no circle.
	if _, err := h.Publish(t.Context(), fmt.Appendf(nil, chainConfig, notesAfterBuild+","+trigger("b", "build", "alert")+","+trigger("c", "notes", "alert")), "none", true); err != nil {
		t.Error(err)
	}
}

func TestWorkflowTriggerWaitsForItsLimit(t *testing.T) {
	f := newChainFixture(t, strings.Replace(notesAfterBuild, `"target"`, `"limits":{"max_open":1},"target"`, 1))
	first, second := f.build("repo", `{"brief":"one"}`, ""), f.build("repo", `{"brief":"two"}`, "")
	f.end(first, "done", tasks.Succeeded, tasks.Delivery{})
	f.end(second, "done too", tasks.Succeeded, tasks.Delivery{Branch: "goworker/t_0002", Commit: "abc"})
	f.want("notes", "t_0001 succeeded: one / done @ ")
	state, err := f.db.TriggerState(t.Context(), "intake")
	if err != nil || state.Pending != second || state.Deferred == "" {
		t.Fatalf("state = %+v, %v, want %s waiting", state, err, second)
	}

	// The one that waited is read again, also after a restart.
	f.end("t_0003", "written", tasks.Succeeded, tasks.Delivery{})
	f.Hub = hub.New(hub.Deps{Store: f.db, Specs: hubtest.Adapters(), Now: func() time.Time { return f.now }})
	f.now = f.now.Add(time.Hour)
	f.want("notes", "t_0001 succeeded: one / done @ ", "t_0002 succeeded: two / done too @ goworker/t_0002")
}

func TestWorkflowTriggerReadsLegacyReplyAndSuccessReason(t *testing.T) {
	const trigger = `"intake":{"source":"workflow","project":"repo","after":"build",
		"target":{"workflow":"notes","inputs":{"text":"{{.result}} / {{.reason}}"}}}`
	f := newChainFixture(t, trigger)
	id := f.build("repo", `{}`, "")
	ctx := t.Context()
	task, err := f.db.Claim(ctx)
	if err != nil || task.ID != id {
		t.Fatalf("claim = %+v, %v", task, err)
	}
	completed := storage.StepCompletion{Evidence: []byte(`{"step":"work","output":"Done.\n[claude] result: success\n[status] exit status 0"}`)}
	usage := storage.StepUsage{StepID: "work", Profile: "agent", Provider: "claude", StartedAt: f.now}
	if err := f.db.Advance(ctx, id, task.AttemptID, completed, usage); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Finish(ctx, id, task.AttemptID, tasks.Succeeded, "no changes to deliver", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	f.want("notes", "Done. / ")
}
