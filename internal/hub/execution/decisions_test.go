package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/members"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/models"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// decisionConfig holds what the flows of these tests run with. The tests put
// their steps in the catalog, also those that no manifest can publish.
const decisionConfig = `{
	"apiVersion":"goworker/v1","max_slots":2,
	"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
	"profiles":{"dev":{"adapter":"fake","access":"edit"},"reader":{"adapter":"fake","access":"read_only"}},
	"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"placeholder","type":"agent","profile":"dev"}]}},
	"approvals":{"timeout":"1h"}
}`

// decisionHub runs the steps of a flow with agents that answer by step ID.
type decisionHub struct {
	*hub.Hub
	t    *testing.T
	db   *sqlite.Store
	ws   *hubtest.AcceptanceWorkspace
	dir  string
	stop func()
	*decisionAgents
	// catalogs are the published flows by their manifest text.
	catalogs map[string]workflows.Catalog
}

type decisionAgents struct {
	mu sync.Mutex
	// answers are the messages of each step in order; the last one repeats.
	answers map[string][]string
	// edits are the patches that steps leave in the workspace.
	edits map[string]string
	// during runs while the step does.
	during map[string]func(context.Context)
	// exits are the exit statuses of the steps that fail.
	exits map[string]int
	ran   []string
	calls []agents.Step
}

func (h *decisionHub) steps() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ran)
}

// prompt returns the prompt of the last run of a step.
func (h *decisionHub) prompt(step string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, ran := range slices.Backward(h.ran) {
		if ran == step {
			return h.calls[i].Prompt
		}
	}
	h.t.Fatalf("step %s did not run", step)
	return ""
}

func (h *decisionHub) run(ctx context.Context, step agents.Step, sink func(agents.Event)) (agents.Result, error) {
	id := strings.TrimSuffix(filepath.Base(step.LogPath), ".log")
	if name, round, ok := strings.Cut(id, "."); ok && round != "check" {
		id = name
		if strings.HasPrefix(round, "check") {
			id += ".check"
		}
	}
	h.mu.Lock()
	times := 0
	for _, ran := range h.ran {
		if ran == id {
			times++
		}
	}
	h.ran, h.calls = append(h.ran, id), append(h.calls, step)
	message := "Done."
	if answers := h.answers[id]; len(answers) > 0 {
		message = answers[min(times, len(answers)-1)]
	}
	edit, edited, during, exit := h.edits[id], h.edits[id] != "", h.during[id], h.exits[id]
	h.mu.Unlock()
	if during != nil {
		during(ctx)
	}
	if err := ctx.Err(); err != nil {
		return agents.Result{ExitCode: -1}, err
	}
	if edited {
		h.setDiff(edit)
	}
	return fake.New(fake.Config{Message: message, ExitCode: exit}).Run(ctx, step, sink)
}

func (h *decisionHub) setDiff(diff string) {
	h.ws.Mu.Lock()
	defer h.ws.Mu.Unlock()
	h.ws.Diff = []byte(diff)
}

// newDecisions opens a hub on a database that outlives it, without running it.
func newDecisions(t *testing.T, agentsByStep *decisionAgents) *decisionHub {
	t.Helper()
	h := &decisionHub{t: t, dir: t.TempDir(), decisionAgents: agentsByStep, catalogs: map[string]workflows.Catalog{},
		ws: &hubtest.AcceptanceWorkspace{Diff: []byte(hubtest.PatchOf("notes.md", "start"))}}
	h.open()
	return h
}

func (h *decisionHub) open() {
	h.t.Helper()
	db, err := sqlite.Open(filepath.Join(h.dir, "state.db"))
	if err != nil {
		h.t.Fatal(err)
	}
	h.db = db
	h.Hub = hub.New(hub.Deps{
		Store: db, Workspace: h.ws, StateDir: h.dir, Specs: decisionAdapters,
		NewAgent: func(string, agents.Options) (agents.Agent, error) { return hubtest.AgentFunc(h.run), nil },
	})
	hubtest.Quicken(h.Hub)
	h.Memo.Parse = func(data []byte, _ manifest.Adapters) (workflows.Catalog, error) {
		catalog, ok := h.catalogs[string(data)]
		if !ok {
			return workflows.Catalog{}, errors.New("unknown test catalog")
		}
		return catalog, nil
	}
	h.stop = func() { _ = db.Close() }
	h.t.Cleanup(func() { h.stop() })
}

var decisionAdapters = manifest.Adapters{{Name: agents.Fake, StepContinuation: true, MaxTurns: true}}

// start runs the hub until stop.
func (h *decisionHub) start() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	running := h.Hub
	go func() { done <- running.Run(ctx) }()
	db := h.db
	h.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			h.t.Errorf("run hub: %v", err)
		}
		_ = db.Close()
	})
	select {
	case <-running.Ready():
	case err := <-done:
		h.t.Fatalf("hub stopped before recovery: %v", err)
	}
}

// catalogOf returns the test configuration with the steps in its flow.
func catalogOf(t *testing.T, steps []workflows.Step) workflows.Catalog {
	t.Helper()
	catalog, err := manifest.Parse([]byte(decisionConfig), decisionAdapters)
	if err != nil {
		t.Fatal(err)
	}
	flow := catalog.Workflows["demo"]
	flow.Steps = steps
	catalog.Workflows["demo"] = flow
	return catalog
}

// publish makes the steps the active flow. Each call is a new configuration.
func (h *decisionHub) publish(steps ...workflows.Step) {
	h.t.Helper()
	data, catalog := decisionConfig+strings.Repeat("\n", len(h.catalogs)), catalogOf(h.t, steps)
	expected := "none"
	if len(h.catalogs) > 0 {
		active, err := h.db.Active(h.t.Context())
		if err != nil {
			h.t.Fatal(err)
		}
		expected = active.ID
	}
	h.catalogs[data] = catalog
	if _, err := h.PublishCatalog(h.t.Context(), expected, []byte(data), catalog); err != nil {
		h.t.Fatal(err)
	}
}

func startDecisions(t *testing.T, agentsByStep *decisionAgents, steps ...workflows.Step) *decisionHub {
	t.Helper()
	h := newDecisions(t, agentsByStep)
	h.publish(steps...)
	h.start()
	return h
}

func (h *decisionHub) submit() tasks.Task {
	h.t.Helper()
	task, _, err := h.Submit(h.t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		h.t.Fatal(err)
	}
	return task
}

func (h *decisionHub) wait(id string, status tasks.Status) tasks.Task {
	h.t.Helper()
	return hubtest.WaitForStatus(h.t, h.db, id, status)
}

func (h *decisionHub) decided(id string) []evidence.Decision {
	h.t.Helper()
	events, err := h.db.Events(h.t.Context(), id, tasks.StepDecided)
	if err != nil {
		h.t.Fatal(err)
	}
	records := make([]evidence.Decision, len(events))
	for i, event := range events {
		if err := json.Unmarshal(event.Data, &records[i]); err != nil {
			h.t.Fatal(err)
		}
	}
	return records
}

func (h *decisionHub) skipped(id string) []string {
	h.t.Helper()
	events, err := h.db.Events(h.t.Context(), id, tasks.StepSkipped)
	if err != nil {
		h.t.Fatal(err)
	}
	var steps []string
	for _, event := range events {
		var record evidence.Decision
		if err := json.Unmarshal(event.Data, &record); err != nil {
			h.t.Fatal(err)
		}
		steps = append(steps, record.Step)
	}
	return steps
}

// evidence lists the steps that the pending approval shows.
func (h *decisionHub) evidence() []string {
	h.t.Helper()
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(hubtest.SoleApproval(h.t, h.db).Subject, &subject); err != nil {
		h.t.Fatal(err)
	}
	var steps []string
	for _, item := range subject.Evidence {
		steps = append(steps, item.Step)
	}
	return steps
}

func (h *decisionHub) decide(decision tasks.Decision, reason string) {
	h.t.Helper()
	gate := hubtest.SoleApproval(h.t, h.db)
	if _, err := h.Decide(h.t.Context(), gate.ID, gate.Hash, decision, reason); err != nil {
		h.t.Fatal(err)
	}
}

// classified is the answer of the classify step. An empty amount is left out.
func classified(kind, amount string) string {
	if amount != "" {
		amount = `,"amount":` + amount
	}
	return fmt.Sprintf("```json\n{\"kind\":%q%s}\n```", kind, amount)
}

// routed is a flow that classifies, then drafts a big invoice with a check or
// answers anything else, and ends with an approval.
func routed() []workflows.Step {
	steps := []workflows.Step{classifyStep, routeStep}
	steps = append(steps, inPath("big", editStep("draft"), workflows.Step{ID: "draft.check", Kind: workflows.StepCheck})...)
	steps = append(steps, inPath(workflows.ElsePath, editStep("answer"))...)
	return append(steps, okStep)
}

func TestDecisionNotHandedOff(t *testing.T) {
	for _, tt := range []struct {
		name, amount string
		ran, skipped []string
		path, last   string
	}{
		{"the path of its rules", "1000.01", []string{"classify", "draft", "draft.check"}, []string{"answer"}, "big", "draft.check"},
		{"the last path", "1000", []string{"classify", "answer"}, []string{"draft", "draft.check"}, "else", "answer"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", tt.amount)}}}, routed()...)
			task := h.submit()
			h.wait(task.ID, tasks.AwaitingApproval)
			if got := h.steps(); !slices.Equal(got, tt.ran) {
				t.Errorf("steps = %v, want %v", got, tt.ran)
			}
			if got := h.skipped(task.ID); !slices.Equal(got, tt.skipped) {
				t.Errorf("skipped steps = %v, want %v", got, tt.skipped)
			}
			if got := h.decided(task.ID); len(got) != 1 || got[0].Step != "route" || got[0].Path != tt.path || got[0].By != evidence.ByRules || len(got[0].Readings) != 2 {
				t.Errorf("decisions = %+v, want path %s by its rules", got, tt.path)
			}
			// The first step of the path gets the answer that came before the decision.
			if prompt := h.prompt(tt.ran[1]); !strings.Contains(prompt, `"step":"classify"`) || strings.Contains(prompt, `"step":"route"`) {
				t.Errorf("prompt of %s = %q", tt.ran[1], prompt)
			}
			if got := h.evidence(); !slices.Equal(got, []string{"classify", tt.last}) {
				t.Errorf("approval evidence = %v", got)
			}
			h.decide(tasks.Approve, "")
			h.wait(task.ID, tasks.Succeeded)
		})
	}
}

func TestFinishingPathEndsTheTask(t *testing.T) {
	steps := routed()
	steps[1] = finishing(steps[1], workflows.ElsePath)
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("other", "")}}}, append(steps, editStep("after"))...)
	task := h.submit()
	h.wait(task.ID, tasks.Succeeded)
	if got := h.steps(); !slices.Equal(got, []string{"classify", "answer"}) {
		t.Errorf("steps = %v", got)
	}
	if got := h.skipped(task.ID); !slices.Equal(got, []string{"draft", "draft.check", "ok", "after"}) {
		t.Errorf("skipped steps = %v", got)
	}
}

// finishing returns the decision with a path that finishes the task.
func finishing(step workflows.Step, name string) workflows.Step {
	decision := *step.Decision
	decision.Paths = slices.Clone(decision.Paths)
	for i := range decision.Paths {
		decision.Paths[i].Finish = decision.Paths[i].Name == name
	}
	step.Decision = &decision
	return step
}

func TestMissingValueWaitsForAPerson(t *testing.T) {
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", "")}}}, routed()...)
	ctx := t.Context()
	first := h.submit()
	paused := h.wait(first.ID, tasks.Paused)
	if paused.Reason != tasks.PauseDecisionNeeded || !paused.ResumeAt.IsZero() || paused.Step != 1 {
		t.Fatalf("paused task = %+v", paused)
	}
	question, err := h.Question(ctx, first.ID)
	if err != nil || question.Step != "route" || !slices.Equal(question.Missing, []string{"classify.amount"}) || question.Path != "" || question.By != "" {
		t.Fatalf("question = %+v, %v", question, err)
	}
	if got := h.decided(first.ID); len(got) != 0 {
		t.Fatalf("decisions = %+v before anybody chose", got)
	}
	// Meanwhile the project goes on with other tasks, and nothing resumes this one.
	second := h.submit()
	h.wait(second.ID, tasks.Paused)
	if err := h.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	hubtest.AwaitMaintenance()
	h.wait(first.ID, tasks.Paused)

	for _, tt := range []struct {
		name, decision, path string
		kind                 fault.ErrorKind
	}{
		{"no such path", "route", "small", fault.InputInvalid},
		{"no path", "route", "", fault.InputInvalid},
		{"another decision", "other", "big", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.ChoosePath(ctx, first.ID, tt.decision, tt.path)
			var known *fault.Error
			if tt.kind != 0 && (!errors.As(err, &known) || known.Kind != tt.kind) || tt.kind == 0 && !errors.Is(err, storage.ErrConflict) {
				t.Errorf("choose %s of %s = %v", tt.path, tt.decision, err)
			}
		})
	}
	if _, err := h.ChoosePath(ctx, first.ID, "route", "big"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ChoosePath(ctx, first.ID, "route", "else"); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("second choice = %v, want a conflict", err)
	}
	h.wait(first.ID, tasks.AwaitingApproval)
	if got := h.decided(first.ID); len(got) != 1 || got[0].Path != "big" || got[0].By != evidence.ByPerson || !slices.Equal(got[0].Missing, []string{"classify.amount"}) || len(got[0].Readings) != 2 {
		t.Errorf("decisions = %+v", got)
	}
	if got := h.evidence(); !slices.Equal(got, []string{"classify", "draft.check"}) {
		t.Errorf("approval evidence = %v", got)
	}
	if err := h.Cancel(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	h.wait(second.ID, tasks.Cancelled)
}

func TestMissingValueTakesTheNamedPath(t *testing.T) {
	steps := routed()
	decision := *steps[1].Decision
	decision.Unknown = "big"
	steps[1].Decision = &decision
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", "")}}}, steps...)
	task := h.submit()
	h.wait(task.ID, tasks.AwaitingApproval)
	if got := h.decided(task.ID); len(got) != 1 || got[0].Path != "big" || got[0].By != evidence.ByUnknown || !slices.Equal(got[0].Missing, []string{"classify.amount"}) {
		t.Errorf("decisions = %+v", got)
	}
}

func TestDecisionReadsTheChangedFiles(t *testing.T) {
	rename := "diff --git a/legal/terms.md b/public/terms.md\nsimilarity index 100%\nrename from legal/terms.md\nrename to public/terms.md\n"
	for _, tt := range []struct{ name, patch, path string }{
		{"in the folder", hubtest.PatchOf("legal/a.md", "x"), "big"},
		{"moved out of the folder", rename, "big"},
		{"somewhere else", hubtest.PatchOf("notes.md", "x"), "else"},
		{"unreadable", "not a patch", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			steps := routed()
			steps[0] = editStep("classify")
			steps[1].Decision = &workflows.Decision{Paths: []workflows.Path{
				{Name: "big", Rules: rules.Set{Rules: []rules.Rule{{Field: workflows.FilesField, Is: "starts_with", Value: "legal/"}}}},
				{Name: workflows.ElsePath},
			}}
			h := startDecisions(t, &decisionAgents{edits: map[string]string{"classify": tt.patch}}, steps...)
			task := h.submit()
			if tt.path == "" {
				// Nobody could read the files, so nobody can say that they do not match.
				h.wait(task.ID, tasks.Paused)
				return
			}
			h.wait(task.ID, tasks.AwaitingApproval)
			if got := h.decided(task.ID); len(got) != 1 || got[0].Path != tt.path {
				t.Errorf("decisions after %q = %+v, want %s", tt.patch, got, tt.path)
			}
		})
	}
}

func TestRoundKeepsPath(t *testing.T) {
	for name, tt := range map[string]struct{ again, now string }{
		"another answer": {classified("other", "5"), "else"},
		"a lost value":   {classified("invoice", ""), ""},
		"same answer":    {classified("invoice", "3000"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			steps := routed()
			steps[len(steps)-1].Revise = "classify"
			h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", "2000"), tt.again}}}, steps...)
			task := h.submit()
			h.wait(task.ID, tasks.AwaitingApproval)
			h.decide(tasks.RequestChanges, "Read the amount again.")
			hubtest.WaitForEvents(t, h.db, task.ID, tasks.EventKind(tasks.AwaitingApproval), 2)
			if got := h.steps(); !slices.Equal(got, []string{"classify", "draft", "draft.check", "classify", "draft", "draft.check"}) {
				t.Errorf("steps = %v", got)
			}
			got := h.decided(task.ID)
			if len(got) != 2 || got[1].Path != "big" || got[1].By != evidence.ByRound || got[1].Now != tt.now {
				t.Errorf("decisions = %+v", got)
			}
			if name == "a lost value" && !slices.Equal(got[1].Missing, []string{"classify.amount"}) {
				t.Errorf("missing = %v", got[1].Missing)
			}
		})
	}
}

// changed returns the steps with edit applied to a copy of the one with the ID.
func changed(steps []workflows.Step, id string, edit func(*workflows.Step)) []workflows.Step {
	steps = slices.Clone(steps)
	for i := range steps {
		if steps[i].ID == id {
			edit(&steps[i])
		}
	}
	return steps
}

// higherLimit makes the rule of the amount ask for more than 5000.
func higherLimit(step *workflows.Step) {
	decision := *step.Decision
	decision.Paths = slices.Clone(decision.Paths)
	decision.Paths[0].Rules.Rules = slices.Clone(decision.Paths[0].Rules.Rules)
	decision.Paths[0].Rules.Rules[1].Value = "5000"
	step.Decision = &decision
}

func mayBeEmpty(step *workflows.Step) { step.AllowEmpty = true }

func TestRevisionSkipsInactiveAgent(t *testing.T) {
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", "2000")}}}, routed()...)
	task := h.submit()
	h.wait(task.ID, tasks.AwaitingApproval)
	// The last agent step before the approval is on the other path.
	h.decide(tasks.RequestChanges, "Add the reference.")
	hubtest.WaitForEvents(t, h.db, task.ID, tasks.EventKind(tasks.AwaitingApproval), 2)
	if got := h.steps(); !slices.Equal(got, []string{"classify", "draft", "draft.check", "draft", "draft.check"}) {
		t.Errorf("steps = %v", got)
	}
	if !strings.Contains(h.prompt("draft"), "Add the reference.") {
		t.Error("the revised step did not get the feedback")
	}
}

func TestGateShowsOnlyStepsThatRan(t *testing.T) {
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("other", "")}}},
		changed(routed(), "ok", func(step *workflows.Step) { step.Of = []string{"answer", "draft.check", "classify"} })...)
	h.wait(h.submit().ID, tasks.AwaitingApproval)
	if got := h.evidence(); !slices.Equal(got, []string{"classify", "answer"}) {
		t.Errorf("approval evidence = %v", got)
	}
}

func TestJoinGateAnchorsLastRun(t *testing.T) {
	// The approval names only the step before the decision, and the path edits.
	h := startDecisions(t, &decisionAgents{
		answers: map[string][]string{"classify": {classified("other", "")}},
		edits:   map[string]string{"answer": hubtest.PatchOf("notes.md", "answer")},
	}, routed()...)
	task := h.submit()
	h.wait(task.ID, tasks.AwaitingApproval)
	if got := h.evidence(); !slices.Equal(got, []string{"classify", "answer"}) {
		t.Errorf("approval evidence = %v", got)
	}
	h.setDiff(hubtest.PatchOf("notes.md", "something else"))
	gate := hubtest.SoleApproval(t, h.db)
	var changed *fault.Error
	if _, err := h.Decide(t.Context(), gate.ID, gate.Hash, tasks.Approve, ""); !errors.As(err, &changed) || changed.Kind != fault.EvidenceChanged {
		t.Errorf("approve after another change = %v", err)
	}
}

func TestSkippedCheckNeverRepairs(t *testing.T) {
	draft := editStep("draft")
	draft.MaxFixAttempts = 1
	steps := append([]workflows.Step{classifyStep, routeStep}, inPath("big", draft)...)
	steps = append(steps, inPath(workflows.ElsePath, workflows.Step{ID: "verify.check", Kind: workflows.StepCheck})...)
	h := startDecisions(t, &decisionAgents{
		answers: map[string][]string{"classify": {classified("other", "")}},
		exits:   map[string]int{"verify.check": 1},
	}, append(steps, okStep)...)
	task := h.submit()
	h.wait(task.ID, tasks.Failed)
	if got := h.steps(); !slices.Equal(got, []string{"classify", "verify.check"}) {
		t.Errorf("steps = %v, want no repair by the step of the other path", got)
	}
}

func TestSkippedJudgeNeedsPerson(t *testing.T) {
	judge := workflows.Step{ID: "judge", Kind: workflows.StepAgent, Profile: "reader", Prompt: "Judge.", Output: &workflows.Output{Fields: []workflows.Input{
		{Name: "verdict", Type: workflows.InputString, Required: true, MaxBytes: 10, Enum: []string{"approve", "changes"}},
	}}}
	steps := append([]workflows.Step{classifyStep, routeStep}, inPath("big", judge)...)
	ok := okStep
	ok.Judge, ok.Policy = "judge", workflows.ApprovalNever
	for _, tt := range []struct {
		name, amount string
		want         tasks.Status
	}{
		{"judge ran", "2000", tasks.Succeeded},
		{"judge skipped", "5", tasks.AwaitingApproval},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := startDecisions(t, &decisionAgents{answers: map[string][]string{
				"classify": {classified("invoice", tt.amount)}, "judge": {"```json\n{\"verdict\":\"approve\"}\n```"},
			}}, append(steps, ok)...)
			task := h.submit()
			h.wait(task.ID, tt.want)
			hubtest.AwaitMaintenance()
			h.wait(task.ID, tt.want)
		})
	}
}

func TestRiskIgnoresSkippedSteps(t *testing.T) {
	// The other path has an agent that may edit anywhere and the check that
	// comes right before the approval. Neither ran.
	work := editStep("work")
	work.Context = &workflows.StepContext{Touches: []string{"notes.md"}}
	steps := append([]workflows.Step{work, {ID: "work.check", Kind: workflows.StepCheck}}, routed()...)
	steps = slices.DeleteFunc(steps, func(step workflows.Step) bool { return step.ID == "answer" })
	steps = changed(steps, "ok", func(step *workflows.Step) { step.Policy = workflows.ApprovalByRisk })
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("other", "")}}}, steps...)
	task := h.submit()
	h.wait(task.ID, tasks.Succeeded)
	if got := h.steps(); !slices.Equal(got, []string{"work", "work.check", "classify"}) {
		t.Errorf("steps = %v", got)
	}
}

func TestCrossProviderAfterSkippedEditor(t *testing.T) {
	steps := []workflows.Step{editStep("plan"), routeStep}
	steps = append(steps, inPath("big", workflows.Step{ID: "draft", Kind: workflows.StepAgent, Role: "implementer"})...)
	steps = append(steps, workflows.Step{ID: "review", Kind: workflows.StepAgent, Role: "reviewer", CrossProvider: true})
	catalog := hubtest.RoleCatalog()
	catalog.Profiles["dev"] = workflows.Profile{Adapter: "fake-b", Access: workflows.AccessEdit}
	run := &members.Run{Cfg: catalog, Workflow: workflows.Workflow{Steps: steps}, Assigned: map[int]string{2: "ada"}, Taken: workflows.Taken{"route": "big"}, Models: &models.Run{}}
	// ada drafted on the adapter "fake", so sam reviews on the other one.
	if got, err := run.Candidates(steps[3], 3); err != nil || len(got) != 1 || got[0].Name != "sam" {
		t.Errorf("reviewers after the path that edits = %+v, %v", got, err)
	}
	// Without a draft the last editor is plan, which ran on "fake-b".
	run.Taken, run.Assigned = workflows.Taken{"route": workflows.ElsePath}, map[int]string{}
	if got, err := run.Candidates(steps[3], 3); err != nil || len(got) != 1 || got[0].Name != "lin" {
		t.Errorf("reviewers after the path that does not = %+v, %v", got, err)
	}
	// Nobody edited, so there is nobody to be different from.
	run.Workflow.Steps = append([]workflows.Step{classifyStep}, steps[1:]...)
	if got, err := run.Candidates(steps[3], 3); err != nil || len(got) != 2 {
		t.Errorf("reviewers without an editor = %+v, %v", got, err)
	}
}

func TestRepinRefusesChangedPaths(t *testing.T) {
	var h *decisionHub
	next := changed(routed(), "ok", oneRevision)
	h = newDecisions(t, &decisionAgents{
		answers: map[string][]string{"classify": {classified("invoice", "2000")}},
		during: map[string]func(context.Context){"draft": func(context.Context) {
			// The task took a path by this rule and stops at the approval.
			h.publish(changed(next, "route", higherLimit)...)
		}},
	})
	h.publish(routed()...)
	h.start()
	task := h.submit()
	if paused := h.wait(task.ID, tasks.Paused); paused.Reason != tasks.PauseConfigChanged {
		t.Fatalf("paused task = %+v", paused)
	}
	if _, err := h.Repin(t.Context(), task.ID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("repin to other rules = %v, want a conflict", err)
	}
	h.publish(changed(next, "draft", func(step *workflows.Step) { step.In.Path = workflows.ElsePath })...)
	if _, err := h.Repin(t.Context(), task.ID); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("repin to a done step on another path = %v, want a conflict", err)
	}
	h.publish(next...)
	if _, err := h.Repin(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	h.wait(task.ID, tasks.AwaitingApproval)
}

func oneRevision(step *workflows.Step) { step.MaxRevisions = 1 }

func TestPublicationStopsOnlyStepsToRun(t *testing.T) {
	checked := make(chan error, 1)
	steps := changed(routed(), "ok", func(step *workflows.Step) { step.Revise = "classify" })
	var h *decisionHub
	h = newDecisions(t, &decisionAgents{
		answers: map[string][]string{"classify": {classified("invoice", "2000")}},
		during: map[string]func(context.Context){"classify": func(ctx context.Context) {
			if len(h.steps()) == 1 {
				return
			}
			// The second round keeps the path, so neither the rules nor the
			// steps of the other path matter to it any more.
			var err error
			for id, want := range map[string]int{"route": 0, "answer": 0, "draft": 1} {
				edit := mayBeEmpty
				if id == "route" {
					edit = higherLimit
				}
				stops, stopErr := h.StoppedTasks(ctx, catalogOf(t, changed(steps, id, edit)))
				if stopErr != nil || len(stops) != want {
					err = errors.Join(err, stopErr, fmt.Errorf("a change of %s stops %v", id, stops))
				}
			}
			h.publish(changed(steps, "route", higherLimit)...)
			checked <- err
		}},
	})
	h.publish(steps...)
	h.start()
	task := h.submit()
	h.wait(task.ID, tasks.AwaitingApproval)
	h.decide(tasks.RequestChanges, "Again.")
	if err := <-checked; err != nil {
		t.Error(err)
	}
	hubtest.WaitForEvents(t, h.db, task.ID, tasks.EventKind(tasks.AwaitingApproval), 2)
	if got := h.decided(task.ID); len(got) != 2 || got[1].Path != "big" {
		t.Errorf("decisions = %+v", got)
	}
}

func TestChangedDecisionWaitsForARepin(t *testing.T) {
	var h *decisionHub
	h = newDecisions(t, &decisionAgents{
		answers: map[string][]string{"classify": {classified("invoice", "2000")}},
		during: map[string]func(context.Context){"classify": func(context.Context) {
			h.publish(changed(routed(), "route", higherLimit)...)
		}},
	})
	h.publish(routed()...)
	h.start()
	task := h.submit()
	if paused := h.wait(task.ID, tasks.Paused); paused.Reason != tasks.PauseConfigChanged || len(h.decided(task.ID)) != 0 {
		t.Fatalf("paused task = %+v", paused)
	}
	if _, err := h.Repin(t.Context(), task.ID); err != nil {
		t.Fatal(err)
	}
	h.wait(task.ID, tasks.AwaitingApproval)
	if got := h.decided(task.ID); len(got) != 1 || got[0].Path != workflows.ElsePath {
		t.Errorf("decisions = %+v, want the new rules", got)
	}
}

func TestRestartKeepsDecision(t *testing.T) {
	started := make(chan struct{}, 1)
	h := startDecisions(t, &decisionAgents{
		answers: map[string][]string{"classify": {classified("invoice", "2000")}},
		during: map[string]func(context.Context){"draft": func(ctx context.Context) {
			started <- struct{}{}
			<-ctx.Done()
		}},
	}, routed()...)
	task := h.submit()
	<-started
	h.stop()
	h.during = nil
	h.open()
	h.start()
	h.wait(task.ID, tasks.AwaitingApproval)
	if got := h.steps(); !slices.Equal(got, []string{"classify", "draft", "draft", "draft.check"}) {
		t.Errorf("steps = %v", got)
	}
	if got := h.decided(task.ID); len(got) != 1 || got[0].Path != "big" {
		t.Errorf("decisions = %+v, want the one before the restart", got)
	}
}

// chosenWhileStopped returns a hub that is not running. A person chose the path
// of its task, and then the daemon stopped with the task at a step of the other
// path. A person had approved the workspace before the decision.
func chosenWhileStopped(t *testing.T) (*decisionHub, tasks.Task) {
	t.Helper()
	steps := routed()
	gate := okStep
	gate.ID = "first"
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", "")}}}, slices.Insert(steps, 1, gate)...)
	task := h.submit()
	h.wait(task.ID, tasks.AwaitingApproval)
	h.decide(tasks.Approve, "")
	h.wait(task.ID, tasks.Paused)
	h.stop()
	h.open()
	if got, err := h.db.Get(t.Context(), task.ID); err != nil || got.Status != tasks.Paused || got.Reason != tasks.PauseDecisionNeeded {
		t.Fatalf("task after a restart = %+v, %v", got, err)
	}
	if _, err := h.ChoosePath(t.Context(), task.ID, "route", workflows.ElsePath); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.db.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.db.Requeue(t.Context(), claimed.ID, claimed.AttemptID); err != nil {
		t.Fatal(err)
	}
	return h, task
}

func TestSkippedStopKeepsApprovalCheck(t *testing.T) {
	h, task := chosenWhileStopped(t)
	h.setDiff(hubtest.PatchOf("notes.md", "nobody approved this"))
	h.start()
	if failed := h.wait(task.ID, tasks.Failed); !strings.Contains(failed.Reason, "approved workspace") {
		t.Errorf("reason = %q", failed.Reason)
	}
}

func TestSkippedStopCutsNoStep(t *testing.T) {
	h, task := chosenWhileStopped(t)
	h.start()
	h.wait(task.ID, tasks.AwaitingApproval)
	if got := h.steps(); !slices.Equal(got, []string{"classify", "answer"}) {
		t.Errorf("steps = %v", got)
	}
	if strings.Contains(h.prompt("answer"), prompts.CutPreamble) {
		t.Error("the prompt says that a step that never started was cut")
	}
}

func TestNextGateRevise(t *testing.T) {
	gate := func(revise string) workflows.Step {
		return workflows.Step{ID: "gate-" + revise, Kind: workflows.StepApproval, Revise: revise}
	}
	flow := func(big, last string) workflows.Workflow {
		steps := append([]workflows.Step{editStep("a"), editStep("b"), routeStep}, inPath("big", gate(big))...)
		return workflows.Workflow{Steps: append(steps, gate(last))}
	}
	for _, tt := range []struct {
		name  string
		flow  workflows.Workflow
		taken workflows.Taken
		want  string
	}{
		{"on the path", flow("a", "b"), workflows.Taken{"route": "big"}, "a"},
		{"on the other path", flow("a", "b"), workflows.Taken{"route": "else"}, "b"},
		{"not decided", flow("a", "b"), nil, ""},
		{"not decided, but the same", flow("a", "a"), nil, "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := evidence.NextGateRevise(tt.flow, 0, tt.taken); got != tt.want {
				t.Errorf("target = %q, want %q", got, tt.want)
			}
		})
	}
	if got := evidence.NextGateRevise(flow("a", "b"), 5, nil); got != "" {
		t.Errorf("target past the end = %q", got)
	}
}

func TestDecisionsTellThePathsAndTheQuestion(t *testing.T) {
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", "")}}}, routed()...)
	ctx := t.Context()
	task := h.submit()
	taken, question, err := h.Decisions(ctx, task)
	if err != nil || taken != nil || question != nil {
		t.Fatalf("before the decision = %+v, %+v, %v", taken, question, err)
	}
	paused := h.wait(task.ID, tasks.Paused)
	taken, question, err = h.Decisions(ctx, paused)
	want := []client.DecisionPath{{Name: "big", Label: "Big invoice"}, {Name: workflows.ElsePath}}
	if err != nil || len(taken) != 0 || question == nil || question.Step != "route" || !slices.Equal(question.Missing, []string{"classify.amount"}) || !slices.Equal(question.Paths, want) {
		t.Fatalf("while it waits = %+v, %+v, %v", taken, question, err)
	}
	if got := question.Readings; len(got) != 2 || got[0].Met != workflows.ReadingYes || got[0].Got == nil || *got[0].Got != "invoice" || got[1].Met != workflows.ReadingUnknown || got[1].Got != nil {
		t.Errorf("readings = %+v", got)
	}
	ready, err := h.ChoosePath(ctx, task.ID, "route", "big")
	if err != nil || ready.Step != 2 {
		t.Fatalf("chosen = %+v, %v", ready, err)
	}
	waiting := h.wait(task.ID, tasks.AwaitingApproval)
	taken, question, err = h.Decisions(ctx, waiting)
	if err != nil || question != nil || len(taken) != 1 || taken[0].Path != "big" || taken[0].Label != "Big invoice" || taken[0].By != client.DecidedByPerson {
		t.Fatalf("afterwards = %+v, %+v, %v", taken, question, err)
	}
	report, err := h.Report(ctx, task.ID)
	if err != nil || len(report.Decisions) != 1 || report.Decisions[0].Path != "big" || len(report.Decisions[0].Readings) != 2 {
		t.Errorf("decisions of the report = %+v, %v", report.Decisions, err)
	}
}

func TestPublishedDecision(t *testing.T) {
	// From a manifest to the end of the task, with a missing value on the way.
	const config = `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo","check":{"argv":["fake-check"]}}},
		"profiles":{"dev":{"adapter":"fake","access":"edit"},"reader":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo"],"steps":[
			{"id":"classify","type":"agent","profile":"reader","output":{"fields":[{"name":"amount","type":"decimal"}]}},
			{"id":"route","type":"decision","paths":[
				{"name":"big","rules":[{"field":"classify.amount","is":"greater_than","value":"1000"}],"steps":[{"id":"draft","type":"agent","profile":"dev","check":true}]}
			],"else":{"steps":[{"id":"answer","type":"agent","profile":"dev","check":true}]}},
			{"id":"ok","type":"approval","of":["classify"]}
		]}}
	}`
	h := newDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {"```json\n{}\n```"}}})
	h.Memo.Parse = nil
	h.start()
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	task := h.submit()
	if paused := h.wait(task.ID, tasks.Paused); paused.Reason != tasks.PauseDecisionNeeded {
		t.Fatalf("paused task = %+v", paused)
	}
	if _, err := h.ChoosePath(t.Context(), task.ID, "route", "big"); err != nil {
		t.Fatal(err)
	}
	h.wait(task.ID, tasks.AwaitingApproval)
	h.decide(tasks.Approve, "")
	h.wait(task.ID, tasks.Succeeded)
	if got := h.steps(); !slices.Equal(got, []string{"classify", "draft", "draft.check"}) {
		t.Errorf("steps = %v", got)
	}
	if got := h.skipped(task.ID); !slices.Equal(got, []string{"answer", "answer.check"}) {
		t.Errorf("skipped steps = %v", got)
	}
}

func inPath(path string, steps ...workflows.Step) []workflows.Step {
	for i := range steps {
		steps[i].In = workflows.Branch{Decision: "route", Path: path}
	}
	return steps
}

func editStep(id string) workflows.Step {
	return workflows.Step{ID: id, Kind: workflows.StepAgent, Profile: "dev", Prompt: "Work."}
}

var (
	classifyStep = workflows.Step{ID: "classify", Kind: workflows.StepAgent, Profile: "reader", Prompt: "Classify.", Output: &workflows.Output{Fields: []workflows.Input{
		{Name: "kind", Type: workflows.InputString, Required: true, MaxBytes: 20, Enum: []string{"invoice", "other"}},
		{Name: "amount", Type: workflows.InputDecimal},
	}}}
	routeStep = workflows.Step{ID: "route", Kind: workflows.StepDecision, Decision: &workflows.Decision{Paths: []workflows.Path{
		{Name: "big", Label: "Big invoice", Rules: rules.Set{Rules: []rules.Rule{
			{Field: "classify.kind", Is: "equals", Value: "invoice"},
			{Field: "classify.amount", Is: "greater_than", Value: "1000"},
		}}},
		{Name: workflows.ElsePath},
	}}}
	okStep = workflows.Step{ID: "ok", Kind: workflows.StepApproval, Of: []string{"classify"}}
)

const asksForOrder = "I looked at the mail.\n```json\n{\"status\":\"needs_answer\",\"question\":\"Which order is it?\"}\n```"

func askingStep(id string) workflows.Step {
	step := editStep(id)
	step.Asks = true
	return step
}

func TestQuestionOfAnAgentWaitsForItsAnswer(t *testing.T) {
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"write": {asksForOrder, "Order 812 ships today."}}}, askingStep("write"), editStep("tell"))
	ctx := t.Context()
	first := h.submit()
	paused := h.wait(first.ID, tasks.Paused)
	if paused.Reason != tasks.PauseAnswerNeeded || !paused.ResumeAt.IsZero() || paused.Step != 0 {
		t.Fatalf("paused task = %+v", paused)
	}
	if prompt := h.prompt("write"); !strings.Contains(prompt, prompts.MayAsk) {
		t.Errorf("the agent was not told how to ask: %q", prompt)
	}
	answers, open, err := h.Answers(ctx, paused)
	if err != nil || len(answers) != 0 || open == nil || *open != (client.AgentQuestion{Number: 1, Step: "write", Text: "Which order is it?"}) {
		t.Fatalf("question = %+v, %+v, %v", answers, open, err)
	}
	if result, err := h.Result(ctx, first.ID); err != nil || result.AnswerNeeded == nil || result.Finished || result.Text != "" {
		t.Errorf("result while it waits = %+v, %v", result, err)
	}

	for _, tt := range []struct {
		name, answer string
		number       int
		invalid      bool
	}{
		{"empty", " \n", 1, true},
		{"not text", "\xff", 1, true},
		{"too long", strings.Repeat("x", client.MaxAnswerBytes+1), 1, true},
		{"another question", "812", 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := h.AnswerQuestion(ctx, first.ID, tt.number, tt.answer)
			var known *fault.Error
			if invalid := errors.As(err, &known) && known.Kind == fault.InputInvalid; invalid != tt.invalid || !invalid && !errors.Is(err, storage.ErrConflict) {
				t.Errorf("answer = %v", err)
			}
		})
	}

	// The project goes on with other tasks while the question is open.
	other := h.submit()
	h.wait(other.ID, tasks.Succeeded)

	if _, err := h.AnswerQuestion(ctx, first.ID, 1, " 812 \n"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AnswerQuestion(ctx, first.ID, 1, "813"); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("second answer = %v, want a conflict", err)
	}
	done := h.wait(first.ID, tasks.Succeeded)
	h.mu.Lock()
	var told string
	for i, step := range h.ran {
		if step == "write" && strings.Contains(h.calls[i].Prompt, `"answer":"812"`) {
			told = h.calls[i].Prompt
		}
	}
	h.mu.Unlock()
	if !strings.Contains(told, prompts.AnsweredPreamble) || !strings.Contains(told, `"question":"Which order is it?"`) {
		t.Errorf("prompt after the answer = %q", told)
	}
	// The next step knows the answer, and it cannot ask.
	if prompt := h.prompt("tell"); !strings.Contains(prompt, `"answer":"812"`) || strings.Contains(prompt, prompts.MayAsk) {
		t.Errorf("prompt of the next step = %q", prompt)
	}
	answers, open, err = h.Answers(ctx, done)
	if err != nil || open != nil || len(answers) != 1 || answers[0].Answer != "812" || answers[0].Number != 1 {
		t.Errorf("answers = %+v, %+v, %v", answers, open, err)
	}
	result, err := h.Result(ctx, first.ID)
	if err != nil || !result.Finished || result.Step != "tell" || result.Text != "Done." || result.TextTruncated || !slices.Equal(result.ChangedFiles, []string{"notes.md"}) {
		t.Errorf("result = %+v, %v", result, err)
	}
}

func TestAgentAsksOnlyWhereItMay(t *testing.T) {
	t.Run("a step that does not ask", func(t *testing.T) {
		h := startDecisions(t, &decisionAgents{answers: map[string][]string{"write": {asksForOrder}}}, editStep("write"))
		task := h.submit()
		h.wait(task.ID, tasks.Succeeded)
		if prompt := h.prompt("write"); strings.Contains(prompt, prompts.MayAsk) {
			t.Errorf("prompt = %q", prompt)
		}
	})
	t.Run("over the limit", func(t *testing.T) {
		h := startDecisions(t, &decisionAgents{answers: map[string][]string{"write": {asksForOrder}}}, askingStep("write"))
		task := h.submit()
		for number := 1; number <= evidence.MaxQuestions; number++ {
			h.wait(task.ID, tasks.Paused)
			if _, err := h.AnswerQuestion(t.Context(), task.ID, number, "812"); err != nil {
				t.Fatal(err)
			}
		}
		failed := h.wait(task.ID, tasks.Failed)
		if !strings.Contains(failed.Reason, "step write asks again after 5 answers") {
			t.Errorf("reason = %q", failed.Reason)
		}
		if prompt := h.prompt("write"); strings.Contains(prompt, prompts.MayAsk) {
			t.Error("the last run is told that it may ask")
		}
	})
}

// A handoff that the workflow declares is the data of the result.
func TestResultOfAHandoff(t *testing.T) {
	h := startDecisions(t, &decisionAgents{answers: map[string][]string{"classify": {classified("invoice", "12.5")}}}, classifyStep)
	task := h.submit()
	h.wait(task.ID, tasks.Succeeded)
	result, err := h.Result(t.Context(), task.ID)
	if err != nil || result.Step != "classify" || result.Text != "" || !strings.Contains(string(result.Data), `"kind":"invoice"`) {
		t.Errorf("result = %+v, %v", result, err)
	}
}
