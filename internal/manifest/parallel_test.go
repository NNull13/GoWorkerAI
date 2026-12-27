package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/examples"
	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

func agentStep(id, profile string) Step { return Step{ID: id, Type: StepAgent, Profile: profile} }

func approvalOf(id string, of ...string) Step { return Step{ID: id, Type: StepApproval, Of: of} }

// verdictStep is a reader that can judge an approval and send work back.
func verdictStep(id string) Step {
	step := agentStep(id, "reader")
	step.Output = &Output{Fields: []OutputField{{Name: "verdict", Type: InputString, Required: true, MaxBytes: 8, Enum: []string{"approve", "changes"}}}}
	return step
}

// route is a decision on the size that the step start gives.
func route(id, field string, steps []Step, then string) Step {
	return Step{ID: id, Type: StepDecision, Paths: []StepPath{{Name: "big", Rules: []rules.Rule{{Field: field, Is: "greater_than", Value: "9"}}, Steps: steps, Then: then}}}
}

// parallelConfig has a workflow with a step before a parallel step whose two
// branches edit, and an approval after it.
func parallelConfig(root string) configDTO {
	cfg := sendConfig(root)
	child := cfg.Workflows["child"]
	child.Inputs = nil
	cfg.Profiles["editor"] = Profile{Adapter: "fake", Access: AccessEdit}
	start := agentStep("start", "reader")
	start.Output = &Output{Fields: []OutputField{{Name: "size", Type: InputInteger, Required: true}}}
	cfg.Workflows = map[string]Workflow{"child": child, "flow": {Projects: []string{"repo"}, Steps: []Step{
		start,
		{ID: "join", Type: StepParallel, Branches: []ParallelBranch{
			{Name: "first", Label: "First", Steps: []Step{agentStep("left", "editor")}},
			{Name: "second", Steps: []Step{agentStep("right", "editor")}},
		}},
		approvalOf("gate", "start", "join"),
	}}}
	return cfg
}

func TestValidateParallel(t *testing.T) {
	t.Parallel()
	branch := func(w *Workflow, i int) *ParallelBranch { return &w.Steps[1].Branches[i] }
	inFirst := func(steps ...Step) func(*configDTO, *Workflow) {
		return func(_ *configDTO, w *Workflow) { branch(w, 0).Steps = steps }
	}
	after := func(steps ...Step) func(*configDTO, *Workflow) {
		return func(_ *configDTO, w *Workflow) { w.Steps = append(w.Steps, steps...) }
	}
	judge := approvalOf("own", "left")
	revise := judge
	from := func(step Step, ids ...string) Step { step.From = ids; return step }
	rework := verdictStep("review")
	rework.Rework = &StepRework{Step: "left", When: &ReworkWhen{Field: "verdict", Equals: "changes"}}
	check := func(c *configDTO) {
		repo := c.Projects["repo"]
		repo.Check.Argv = []string{"make"}
		c.Projects["repo"] = repo
	}
	checked := agentStep("left", "editor")
	checked.Check = new(true)
	many := func(n int) []Step {
		var steps []Step
		for i := range n {
			steps = append(steps, agentStep(fmt.Sprint("s", i), "reader"))
		}
		return steps
	}
	for _, tt := range []struct {
		name string
		edit func(*configDTO, *Workflow)
		// at is where the error is, below the steps of the workflow. Both are
		// empty for a valid workflow.
		at, problem string
	}{
		{"valid", func(*configDTO, *Workflow) {}, "", ""},
		{"no branches", func(_ *configDTO, w *Workflow) { w.Steps[1].Branches = nil }, "[1].branches", "from 2 to 8"},
		{"one branch", func(_ *configDTO, w *Workflow) { w.Steps[1].Branches = w.Steps[1].Branches[:1] }, "[1].branches", "from 2 to 8"},
		{"nine branches", func(_ *configDTO, w *Workflow) {
			w.Steps[1].Branches = nil
			for i := range 9 {
				w.Steps[1].Branches = append(w.Steps[1].Branches, ParallelBranch{Name: fmt.Sprint("b", i), Steps: []Step{agentStep(fmt.Sprint("s", i), "reader")}})
			}
		}, "[1].branches", "from 2 to 8"},
		{"eight branches", func(_ *configDTO, w *Workflow) {
			w.Steps[1].Branches = nil
			for i := range 8 {
				w.Steps[1].Branches = append(w.Steps[1].Branches, ParallelBranch{Name: fmt.Sprint("b", i), Steps: []Step{agentStep(fmt.Sprint("s", i), "reader")}})
			}
		}, "", ""},
		{"empty branch", inFirst(), "[1].branches[0].steps", "at least one step"},
		{"branch without a name", func(_ *configDTO, w *Workflow) { branch(w, 0).Name = "" }, "[1].branches[0].name", "must match"},
		{"slash in a name", func(_ *configDTO, w *Workflow) { branch(w, 0).Name = "a/b" }, "[1].branches[0].name", "must match"},
		{"duplicate name", func(_ *configDTO, w *Workflow) { branch(w, 1).Name = "first" }, "[1].branches[1].name", "more than once"},
		{"long label", func(_ *configDTO, w *Workflow) { branch(w, 0).Label = strings.Repeat("x", 81) }, "[1].branches[0].label", "exceeds the limit of 80"},
		{"unknown on_failure", func(_ *configDTO, w *Workflow) { w.Steps[1].OnFailure = "ignore" }, "[1].on_failure", "stop or continue"},
		{"key of another type", func(_ *configDTO, w *Workflow) { w.Steps[1].Wait = new(false) }, "[1].wait", "not allowed in parallel steps"},
		{"branches on another type", func(_ *configDTO, w *Workflow) { w.Steps[0].Branches = w.Steps[1].Branches }, "[0].branches", "not allowed in agent steps"},

		{"ID of another branch", func(_ *configDTO, w *Workflow) { branch(w, 1).Steps[0].ID = "left" }, "[1].branches[1].steps[0].id", "already used"},
		{"ID of a step before", inFirst(agentStep("start", "reader")), "[1].branches[0].steps[0].id", "already used"},
		{"ID of a step after", inFirst(agentStep("gate", "reader")), "[1].branches[0].steps[0].id", "already used"},
		{"ID twice in a branch", inFirst(agentStep("left", "editor"), agentStep("left", "editor")), "[1].branches[0].steps[1].id", "already used"},
		{"ID of a decision twice in a branch", inFirst(agentStep("left", "reader"), route("left", "start.size", []Step{agentStep("deep", "editor")}, "")), "[1].branches[0].steps[1].id", "already used"},
		{"ID of an implicit check of another branch", func(c *configDTO, w *Workflow) {
			check(c)
			branch(w, 0).Steps = []Step{checked}
			branch(w, 1).Steps = []Step{agentStep("left.check", "reader")}
		}, "[1].branches[1].steps[0].id", "already used"},
		{"64 steps", func(_ *configDTO, w *Workflow) { branch(w, 0).Steps = many(60) }, "", ""},
		{"65 steps", func(_ *configDTO, w *Workflow) { branch(w, 0).Steps = many(61) }, "", "65 steps declared with those of the branches"},

		{"parallel in a branch", inFirst(Step{ID: "nested", Type: StepParallel}), "[1].branches[0].steps[0]", "cannot be inside a branch"},
		{"parallel in a path of a branch", inFirst(route("pick", "start.size", []Step{{ID: "nested", Type: StepParallel}}, "")), "[1].branches[0].steps[0].paths[0].steps[0]", "cannot be inside a branch"},
		{"parallel in a path", func(_ *configDTO, w *Workflow) {
			w.Steps = []Step{w.Steps[0], route("pick", "start.size", []Step{w.Steps[1]}, ""), approvalOf("gate", "start", "join")}
		}, "", ""},
		{"decisions too deep across a parallel step", func(_ *configDTO, w *Workflow) {
			branch(w, 0).Steps = []Step{route("two", "start.size", []Step{route("three", "start.size", nil, "")}, "")}
			w.Steps = []Step{w.Steps[0], route("one", "start.size", []Step{w.Steps[1]}, ""), w.Steps[2]}
		}, "[1].paths[0].steps[0].branches[0].steps[0].paths[0].steps[0]", "nested deeper"},

		{"reads a step before", inFirst(from(agentStep("left", "editor"), "start")), "", ""},
		{"decides on a step before", inFirst(route("pick", "start.size", []Step{agentStep("left", "editor")}, "")), "", ""},
		{"reads its own steps", inFirst(agentStep("left", "editor"), from(agentStep("tell", "reader"), "left")), "", ""},
		{"reads another branch", inFirst(from(agentStep("left", "editor"), "right")), "[1].branches[0].steps[0].from[0]", `step "right" is in another branch`},
		{"decides on another branch", inFirst(route("pick", "right.size", []Step{agentStep("left", "editor")}, "")), "[1].branches[0].steps[0].paths[0].rules[0].field", "is in another branch"},
		{"reads a step after", inFirst(from(agentStep("left", "editor"), "gate")), "[1].branches[0].steps[0].from[0]", "not declared before"},
		{"reads its parallel step", inFirst(from(agentStep("left", "editor"), "join")), "[1].branches[0].steps[0].from[0]", "not declared before"},
		{"reads a step that may not run", func(_ *configDTO, w *Workflow) {
			w.Steps = slices.Insert(w.Steps, 1, route("pick", "start.size", []Step{agentStep("maybe", "reader")}, ""))
			w.Steps[2].Branches[0].Steps[0].From = []string{"maybe"}
		}, "[2].branches[0].steps[0].from[0]", "does not always run before"},
		{"reads a decision before", func(_ *configDTO, w *Workflow) {
			w.Steps = slices.Insert(w.Steps, 1, route("pick", "start.size", nil, ""))
			w.Steps[2].Branches[0].Steps[0].From = []string{"pick"}
		}, "[2].branches[0].steps[0].from[0]", "is a decision"},
		{"approves its parallel step from a later one", after(approvalOf("last", "left")), "[3].of[0]", `use "join" after the join`},
		{"reads a branch after the join", after(from(agentStep("tell", "reader"), "left")), "[3].from[0]", `use "join" after the join`},
		{"decides on a branch after the join", after(route("pick", "left.size", nil, "")), "[3].paths[0].rules[0].field", `use "join" after the join`},
		{"decides on the join", after(Step{ID: "pick", Type: StepDecision, Paths: []StepPath{{Name: "ok", Rules: []rules.Rule{{Field: "join.ok", Is: "equals", Value: "true"}}}}}), "", ""},
		{"sends a branch after the join", after(Step{ID: "send", Type: StepWorkflow, Workflow: "taker", With: map[string]StepValue{"task": {From: "left"}}}), "[3].with.task", `use "join" after the join`},
		{"sends the join", after(Step{ID: "send", Type: StepWorkflow, Workflow: "taker", With: map[string]StepValue{"task": {From: "join"}}}), "", ""},

		{"approves a step outside", inFirst(agentStep("left", "editor"), approvalOf("own", "left", "start")), "[1].branches[0].steps[1].of[1]", "outside this branch"},
		{"judge in its branch", func(_ *configDTO, w *Workflow) {
			judge.Judge = "review"
			branch(w, 0).Steps = append(branch(w, 0).Steps, verdictStep("review"), judge)
		}, "", ""},
		{"judge outside", func(_ *configDTO, w *Workflow) {
			w.Steps[0] = verdictStep("start")
			gate := approvalOf("own", "left")
			gate.Judge = "start"
			branch(w, 0).Steps = append(branch(w, 0).Steps, gate)
		}, "[1].branches[0].steps[1].judge", "other side"},
		{"judge in a branch from outside", func(_ *configDTO, w *Workflow) {
			branch(w, 0).Steps = append(branch(w, 0).Steps, verdictStep("review"))
			w.Steps[2].Judge = "review"
		}, "[2].judge", "other side"},
		{"revise outside", func(_ *configDTO, w *Workflow) {
			revise.Revise = "start"
			branch(w, 0).Steps = append(branch(w, 0).Steps, revise)
		}, "[1].branches[0].steps[1].revise", "other side"},
		{"revise in a branch from outside", func(_ *configDTO, w *Workflow) { w.Steps[2].Revise = "left" }, "[2].revise", "other side"},
		{"rework in its branch", inFirst(agentStep("left", "editor"), rework), "", ""},
		{"rework in another branch", func(_ *configDTO, w *Workflow) { branch(w, 1).Steps = append(branch(w, 1).Steps, rework) }, "[1].branches[1].steps[1].rework.step", "other side"},
		{"rework in a branch from outside", func(_ *configDTO, w *Workflow) { w.Steps = slices.Insert(w.Steps, 2, rework) }, "[2].rework.step", "other side"},

		{"no approval", func(_ *configDTO, w *Workflow) { w.Steps = w.Steps[:2] }, "[1].branches[0].steps[0]", "needs an approval"},
		{"approval in each branch", func(_ *configDTO, w *Workflow) {
			w.Steps = w.Steps[:2]
			branch(w, 0).Steps = append(branch(w, 0).Steps, approvalOf("one", "left"))
			branch(w, 1).Steps = append(branch(w, 1).Steps, approvalOf("two", "right"))
		}, "", ""},
		{"approval in one branch", func(_ *configDTO, w *Workflow) {
			w.Steps = w.Steps[:2]
			branch(w, 0).Steps = append(branch(w, 0).Steps, approvalOf("one", "left"))
		}, "[1].branches[1].steps[0]", "needs an approval"},
		{"approval before the edit", func(_ *configDTO, w *Workflow) {
			w.Steps = w.Steps[:2]
			branch(w, 1).Steps = []Step{agentStep("right", "reader")}
			branch(w, 0).Steps = []Step{agentStep("look", "reader"), approvalOf("one", "look"), agentStep("left", "editor")}
		}, "[1].branches[0].steps[2]", "needs an approval"},
		{"approval in one path after the join", func(_ *configDTO, w *Workflow) {
			w.Steps[2] = route("pick", "start.size", []Step{w.Steps[2]}, "")
		}, "[1].branches[0].steps[0]", "needs an approval"},
		{"approval in one path of the branch", func(_ *configDTO, w *Workflow) {
			w.Steps = w.Steps[:2]
			branch(w, 1).Steps = []Step{agentStep("right", "reader")}
			branch(w, 0).Steps = append(branch(w, 0).Steps, route("pick", "start.size", []Step{approvalOf("one", "left")}, ""))
		}, "[1].branches[0].steps[0]", "needs an approval"},
		{"a branch that finishes early still gets to the approval after the join", inFirst(route("pick", "start.size", []Step{agentStep("left", "editor")}, thenFinish), agentStep("tell", "reader")), "", ""},
		{"readers need no approval", func(_ *configDTO, w *Workflow) {
			w.Steps = w.Steps[:2]
			branch(w, 0).Steps[0].Profile, branch(w, 1).Steps[0].Profile = "reader", "reader"
		}, "", ""},
		{"unreachable step", func(_ *configDTO, w *Workflow) {
			pick := route("pick", "start.size", nil, thenFinish)
			pick.Else = &StepElse{Then: thenFinish}
			branch(w, 0).Steps = []Step{pick, agentStep("left", "reader")}
		}, "[1].branches[0].steps[1]", "no task reaches"},

		{"check in one branch only", func(c *configDTO, w *Workflow) {
			check(c)
			branch(w, 0).Steps[0] = checked
		}, "[1].branches[1].steps[0]", "the workflow has checks"},
		{"check after the join", func(c *configDTO, w *Workflow) {
			check(c)
			branch(w, 0).Steps[0] = checked
			w.Steps = slices.Insert(w.Steps, 2, Step{ID: "test", Type: StepCheck})
		}, "", ""},
		{"check without a command", inFirst(agentStep("left", "editor"), Step{ID: "test", Type: StepCheck}), "[1].branches[0].steps[1]", "no check command"},

		{"unknown step type", inFirst(Step{ID: "left", Type: "other"}), "[1].branches[0].steps[0].type", "unknown step type"},
		{"unknown profile", inFirst(agentStep("left", "nobody")), "[1].branches[0].steps[0].profile", "unknown profile"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := parallelConfig(t.TempDir())
			cfg.Workflows["taker"] = Workflow{Projects: []string{"repo"}, Inputs: map[string]Input{"task": {Type: InputString, Required: true, MaxBytes: 8}}, Steps: []Step{agentStep("agent", "reader")}}
			flow := cfg.Workflows["flow"]
			tt.edit(&cfg, &flow)
			cfg.Workflows["flow"] = flow
			data, err := cfg.Canonical(testAdapters)
			if tt.problem != "" {
				requireProblem(t, err, "workflows.flow.steps"+tt.at, tt.problem)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Parse(data, testAdapters); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func requireProblem(t *testing.T, err error, path, message string) {
	t.Helper()
	var errs Errors
	if !errors.As(err, &errs) || !slices.ContainsFunc(errs, func(e *Error) bool { return e.Path == path && strings.Contains(e.Message, message) }) {
		t.Fatalf("error = %v, want %q at %s", err, message, path)
	}
}

func TestBranchCrossProvider(t *testing.T) {
	t.Parallel()
	const steps = `{"id":"edit","type":"agent","role":"editor"},{"id":"join","type":"parallel","branches":[
		{"name":"a","steps":[%s{"id":"look","type":"agent","role":"reviewer"%s}]},{"name":"b","steps":[{"id":"tell","type":"agent","role":"reviewer"}]}]},
		%s{"id":"gate","type":"approval","of":["join"]}`
	const cross = `,"cross_provider":true`
	for _, tt := range []struct {
		name, before, look, after, problem string
	}{
		{"editor in the branch", `{"id":"fix","type":"agent","role":"editor"},`, cross, "", ""},
		{"editor before the parallel step", "", cross, "", "agent step in the same branch"},
		{"editor in a branch before the join", `{"id":"fix","type":"agent","role":"editor"},`, "", `{"id":"review","type":"agent","role":"reviewer"` + cross + `},`, `the changes of the parallel step "join"`},
		{"only readers in the branches", "", "", `{"id":"review","type":"agent","role":"reviewer"` + cross + `},`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var snapshot map[string]any
			if err := json.Unmarshal([]byte(teamRoleManifest), &snapshot); err != nil {
				t.Fatal(err)
			}
			var list []any
			if err := json.Unmarshal([]byte("["+fmt.Sprintf(steps, tt.before, tt.look, tt.after)+"]"), &list); err != nil {
				t.Fatal(err)
			}
			for _, flow := range snapshot["workflows"].(map[string]any) {
				flow.(map[string]any)["steps"] = list
			}
			data, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = ParseSnapshot(data, testAdapters)
			if tt.problem == "" && err != nil || tt.problem != "" && (err == nil || !strings.Contains(err.Error(), tt.problem)) {
				t.Fatalf("error = %v, want %q", err, tt.problem)
			}
		})
	}
}

func TestBranchKeepsRulesOfTheWholeConfiguration(t *testing.T) {
	t.Parallel()
	const reserved = "parallel/flow/join/first/First"
	send := func(id, workflow string) Step { return Step{ID: id, Type: StepWorkflow, Workflow: workflow} }
	inFirst := func(c *configDTO, step Step) { c.Workflows["flow"].Steps[1].Branches[0].Steps[0] = step }
	grant := func(c *configDTO, workflow string) {
		c.Tools = []Tool{{Name: workflows.TaskSubmitTool, Kind: "hub", Workflows: []string{workflow}}}
		c.Profiles["launcher"] = Profile{Adapter: "fake", Tools: []string{workflows.TaskSubmitTool}}
	}
	for _, tt := range []struct {
		name    string
		edit    func(*configDTO)
		problem string
	}{
		{"send from a branch", func(c *configDTO) { inFirst(c, send("left", "child")) }, ""},
		{"send to itself", func(c *configDTO) { inFirst(c, send("left", "flow")) }, "flow -> flow"},
		{"four levels through a branch", func(c *configDTO) {
			inFirst(c, send("left", "two"))
			for _, hop := range [][2]string{{"two", "three"}, {"three", "four"}, {"four", "child"}} {
				c.Workflows[hop[0]] = Workflow{Projects: []string{"repo"}, Steps: []Step{send("next", hop[1])}}
			}
		}, "more than 3 levels"},
		{"grant to a workflow that sends from a branch", func(c *configDTO) {
			inFirst(c, send("left", "child"))
			grant(c, "flow")
		}, "in a task.submit grant and cannot send"},
		{"grant to a workflow with a launcher in a branch", func(c *configDTO) {
			grant(c, "flow")
			inFirst(c, agentStep("left", "launcher"))
		}, "holds the task.submit grant"},
		{"grant to a workflow that ends with a parallel step", func(c *configDTO) {
			grant(c, "flow")
			flow := c.Workflows["flow"]
			flow.Steps = []Step{flow.Steps[0], approvalOf("gate", "start"), flow.Steps[1]}
			for i := range flow.Steps[2].Branches {
				flow.Steps[2].Branches[i].Steps[0].Profile = "reader"
			}
			c.Workflows["flow"] = flow
		}, "must end with an approval step"},
		{"looser approval in a branch of a path", func(c *configDTO) {
			flow := c.Workflows["flow"]
			flow.Rails = &Rails{Approval: &RailsApproval{Policy: workflows.ApprovalAlways}}
			gate := approvalOf("own", "left")
			gate.Policy = workflows.ApprovalNever
			flow.Steps[1].Branches[0].Steps = append(flow.Steps[1].Branches[0].Steps, gate)
			flow.Steps[1] = route("pick", "start.size", []Step{flow.Steps[1]}, "")
			c.Workflows["flow"] = flow
		}, "inside a path is looser"},
		{"access above the ceiling", func(c *configDTO) {
			flow := c.Workflows["flow"]
			flow.Rails = &Rails{Ceilings: &RailsCeilings{Access: AccessReadOnly}}
			c.Workflows["flow"] = flow
		}, "above the rails ceiling"},
		{"reserved name as a workflow", func(c *configDTO) { c.Workflows[reserved] = c.Workflows["child"] }, "must match"},
		{"send to a branch", func(c *configDTO) { inFirst(c, send("left", reserved)) }, "unknown workflow"},
		{"grant to a branch", func(c *configDTO) { grant(c, reserved) }, "unknown workflow"},
		{"trigger of a branch", func(c *configDTO) {
			c.Triggers = map[string]triggerDTO{"t": {Source: triggers.FireSource, Project: "repo", Target: triggerTarget{Workflow: reserved}}}
		}, "target workflow must be allowed"},
		{"trigger after a branch", func(c *configDTO) {
			c.Triggers = map[string]triggerDTO{"t": {Source: triggers.WorkflowSource, Project: "repo", Target: triggerTarget{Workflow: "child"}, After: reserved, Outcome: "any"}}
		}, "after must name a workflow"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := parallelConfig(t.TempDir())
			tt.edit(&cfg)
			_, err := cfg.Canonical(testAdapters)
			if tt.problem == "" && err != nil || tt.problem != "" && (err == nil || !strings.Contains(err.Error(), tt.problem)) {
				t.Fatalf("error = %v, want %q", err, tt.problem)
			}
		})
	}
}

func TestParallelCatalog(t *testing.T) {
	t.Parallel()
	catalog := func(edit func(*Workflow)) workflows.Catalog {
		cfg := parallelConfig("/work/repo")
		flow := cfg.Workflows["flow"]
		flow.Steps[0].Output.Fields[0].Required = false
		flow.Steps[1].Branches[0].Steps = []Step{route("pick", "start.size", []Step{agentStep("left", "editor")}, "")}
		edit(&flow)
		cfg.Workflows["flow"] = flow
		data, err := cfg.Canonical(testAdapters)
		if err != nil {
			t.Fatal(err)
		}
		cat, err := Parse(data, testAdapters)
		if err != nil {
			t.Fatal(err)
		}
		return cat
	}
	hash := func(cat workflows.Catalog) string {
		digest, ok := authority.Of(cat, "repo", "flow")
		if !ok {
			t.Fatal("no authority")
		}
		return digest
	}
	cat := catalog(func(*Workflow) {})
	if names := sortedKeys(cat.Workflows); !slices.Equal(names, []string{"child", "flow"}) {
		t.Errorf("published workflows = %v", names)
	}
	if !cat.Workflows["flow"].Steps[0].Unsure {
		t.Error("the agent does not know that a decision in a branch reads its answer")
	}
	branch, ok := cat.FindWorkflow("parallel/flow/join/first/First")
	if !ok || len(branch.Steps) != 2 || branch.Steps[1].In != (workflows.Branch{Decision: "pick", Path: "big"}) {
		t.Errorf("branch = %+v, %v", branch, ok)
	}
	before := hash(cat)
	for _, tt := range []struct {
		name string
		edit func(*Workflow)
		same bool
	}{
		{"label", func(w *Workflow) { w.Steps[1].Branches[0].Label = "Other" }, true},
		{"default on_failure", func(w *Workflow) { w.Steps[1].OnFailure = onFailureStop }, true},
		{"on_failure", func(w *Workflow) { w.Steps[1].OnFailure = onFailureContinue }, false},
		{"name", func(w *Workflow) { w.Steps[1].Branches[0].Name = "other" }, false},
		{"order", func(w *Workflow) { slices.Reverse(w.Steps[1].Branches) }, false},
		{"profile", func(w *Workflow) { w.Steps[1].Branches[1].Steps[0].Profile = "reader" }, false},
	} {
		if same := hash(catalog(tt.edit)) == before; same != tt.same {
			t.Errorf("%s: same authority = %v, want %v", tt.name, same, tt.same)
		}
	}
}

func TestParallelWarnings(t *testing.T) {
	t.Parallel()
	slots := "the parallel branches of workflow flow run one after another, because max_slots is 1: raise max_slots to run them together"
	project := "the parallel branches of workflow flow run one after another on project repo, because its max_parallel is 1: raise max_parallel to run them together"
	for _, tt := range []struct {
		name             string
		slots, projectAt *int
		want             []string
	}{
		{"defaults", nil, nil, []string{slots, project}},
		{"slots at one", new(1), new(2), []string{slots}},
		{"project at one", new(2), new(1), []string{project}},
		{"room for both", new(2), new(2), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := parallelConfig(t.TempDir())
			repo := cfg.Projects["repo"]
			cfg.MaxSlots, repo.MaxParallel = tt.slots, tt.projectAt
			cfg.Projects["repo"] = repo
			cat, err := Parse(mustCanonical(t, cfg), testAdapters)
			if err != nil {
				t.Fatal(err)
			}
			if got := Warnings(cat); !slices.Equal(got, tt.want) {
				t.Errorf("warnings = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRandomParallelManifests checks that no mix of steps, repeated IDs and
// wrong names makes validation panic, and that what it accepts can be used.
func TestRandomParallelManifests(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(1))
	ids := []string{"", "start", "join", "gate", "a", "b", "c", "a.check", "d", "e"}
	pick := func() string { return ids[r.Intn(len(ids))] }
	var random func(depth int) []Step
	random = func(depth int) []Step {
		var steps []Step
		for range r.Intn(4) {
			s := Step{ID: pick(), Type: []string{StepAgent, StepAgent, StepApproval, StepCheck, StepWorkflow, StepDecision, StepParallel, ""}[r.Intn(8)]}
			switch s.Type {
			case StepAgent:
				s = verdictStep(s.ID)
				s.Profile = []string{"reader", "editor"}[r.Intn(2)]
				if r.Intn(4) == 0 {
					s.From = []string{pick()}
				}
				if r.Intn(4) == 0 {
					s.Rework = &StepRework{Step: pick(), When: &ReworkWhen{Field: "verdict", Equals: "changes"}}
				}
			case StepApproval:
				s.Of = []string{pick()}
				if r.Intn(4) == 0 {
					s.Judge, s.Revise = pick(), pick()
				}
			case StepWorkflow:
				s.Workflow = "child"
			case StepDecision:
				if depth > 0 {
					s = route(s.ID, pick()+".size", random(depth-1), []string{"", thenFinish}[r.Intn(2)])
				}
			case StepParallel:
				for range r.Intn(4) {
					if depth > 0 {
						s.Branches = append(s.Branches, ParallelBranch{Name: pick(), Steps: random(depth - 1)})
					}
				}
			}
			steps = append(steps, s)
		}
		return steps
	}
	accepted := 0
	for range 5000 {
		cfg := parallelConfig("/work/repo")
		flow := cfg.Workflows["flow"]
		switch r.Intn(3) {
		case 0:
			flow.Steps = random(3)
		case 1:
			flow.Steps[1].Branches[r.Intn(2)].Steps = random(2)
		default:
			flow.Steps = slices.Insert(flow.Steps, r.Intn(len(flow.Steps)+1), random(2)...)
		}
		cfg.Workflows["flow"] = flow
		data, err := cfg.Canonical(testAdapters)
		if err != nil {
			continue
		}
		accepted++
		cat, err := Parse(data, testAdapters)
		if err != nil {
			t.Fatalf("published but not readable: %v\n%s", err, data)
		}
		if _, ok := authority.Of(cat, "repo", "flow"); !ok {
			t.Fatalf("no authority: %s", data)
		}
		seen := map[string]bool{}
		for _, step := range cat.Workflows["flow"].AllSteps() {
			if step.ID == "" || seen[step.ID] {
				t.Fatalf("step %q twice: %s", step.ID, data)
			}
			seen[step.ID] = true
			for _, branch := range step.Parallel {
				if found, ok := cat.FindWorkflow("parallel/flow/" + step.ID + "/" + branch.Name + "/x"); !ok || len(found.Steps) != len(branch.Steps) {
					t.Fatalf("branch %q not found: %s", branch.Name, data)
				}
			}
		}
	}
	if accepted < 100 {
		t.Errorf("only %d manifests accepted, too few to tell anything", accepted)
	}
}

func TestParallelReviewExamplePublishes(t *testing.T) {
	t.Parallel()
	raw, err := examples.Manifests.ReadFile("parallel-review.yaml")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	quoted, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "parallel-review.yaml")
	if err := os.WriteFile(file, []byte(strings.Replace(string(raw), "/absolute/path/to/project", string(quoted), 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := LoadSnapshot(file, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := Parse(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if warnings := Warnings(catalog); len(warnings) > 0 {
		t.Fatalf("warnings = %v", warnings)
	}
}
