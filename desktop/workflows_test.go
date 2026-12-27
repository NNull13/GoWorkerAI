package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// editorScript runs the flow editor on the starter team: it builds the editor
// state of a workflow, applies an edit to it and prints the workflow before
// and after, the whole edited configuration and the roles the selector offers.
const editorScript = `
const fs = require("node:fs");
const vm = require("node:vm");
const node = (tag, className, text) => ({
  tag, className, text, children: [],
  append(...kids) { this.children.push(...kids); },
  setAttribute() {},
});
const logic = require(process.argv[1]);
const [logicPath, views, root, workflowName, setup, edit] = process.argv.slice(1);
const config = logic.starterManifest({
  projects: [{ root, name: "app", check: logic.checkArgv("go test ./...", null) }],
  members: [{ role: "coordinator", provider: "claude" }, { role: "implementer", provider: "codex" }, { role: "reviewer", provider: "claude" }],
});
new Function("config", setup)(config);
const refused = [];
const shown = {
  set textContent(message) { refused.push(message); },
  setAttribute() {}, focus() {}, scrollIntoView() {}, classList: { add() {}, remove() {} }, querySelector: () => shown,
};
const fake = Object.assign(Object.create(shown), { querySelectorAll: () => [fake], append() {} });
const view = vm.createContext({
  GoWorkerLogic: logic, currentConfig: config,
  t: (key) => key,
  inputLabelText: (name) => name,
  tn: (key, params) => key + "|" + params.role + "|" + params.count,
  element: node, structuredClone,
  $: () => fake,
});
for (const name of ["../flow_map", "../flow_graph", "../member_picker", "member_role", "decisions", "decision_editor", "triggers", "trigger_drafts", "tool_step", "send_step", "parallel_step", "workflow_uses", "workflows"]) vm.runInContext(fs.readFileSync(views + "/" + name + ".js", "utf8"), view);
const state = view.buildInitialEditorState(workflowName, null, null);
view.workflowEditorState = state;
Object.assign(view, { renderEditorSteps() {}, focusFlow() {}, announceFlow() {}, offerUndo(text, undo) { view.undo = undo; } });
new Function("state", "view", edit)(state, view);
state.projects = ["app"];
view.refused = refused;
view.published = vm.runInContext("validateWorkflowFormBeforePublish()", view);
const edited = logic.applyWorkflowEdit(config, view.editorStateToEditPayload(state));
process.stdout.write(JSON.stringify({
  before: config.workflows[workflowName],
  after: edited.workflows[workflowName],
  config: edited,
  roles: view.teamRoles(config, state.steps[0].role),
  published: view.published,
  refused,
  who: state.steps.map((s) => (s.type === "agent" ? view.stepWho(s, view.profileDisplayMap(config)) : "")),
  selects: state.steps.map((s) => view.memberSelectValue(s)),
}));`

type editorResult struct {
	Before map[string]any  `json:"before"`
	After  map[string]any  `json:"after"`
	Config json.RawMessage `json:"config"`
	Roles  []string        `json:"roles"`

	Published bool     `json:"published"`
	Refused   []string `json:"refused"`
	Who       []string `json:"who"`
	Selects   []string `json:"selects"`
}

func runEditor(t *testing.T, workflow, setup, edit string) editorResult {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	views, err := filepath.Abs("frontend/app/views")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), node, "-e", editorScript, logic, views, t.TempDir(), workflow, setup, edit).Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		t.Fatalf("node: %v: %s", err, exitErr.Stderr)
	} else if err != nil {
		t.Fatal(err)
	}
	var got editorResult
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode editor output: %v: %s", err, out)
	}
	return got
}

// step returns the step with the given ID of a decoded workflow.
func step(t *testing.T, workflow map[string]any, id string) map[string]any {
	t.Helper()
	steps, _ := workflow["steps"].([]any)
	for _, raw := range steps {
		if s, ok := raw.(map[string]any); ok && s["id"] == id {
			return s
		}
	}
	t.Fatalf("workflow has no step %q", id)
	return nil
}

func TestFlowEditorSavesRoleSteps(t *testing.T) {
	t.Parallel()
	binary := buildGoworker(t)
	tests := []struct {
		name, workflow, setup, edit string
		want                        func(t *testing.T, wf map[string]any)
		validate                    bool
		wantInvalid                 string
		wantRoles                   []string
		wantRefused                 string
		wantWho                     []string
		wantSelects                 []string
	}{
		{name: "implement saved without changes", workflow: "implement", validate: true},
		{name: "big-goal saved without changes", workflow: "big-goal", validate: true},
		{
			name: "role to member", workflow: "implement", edit: `state.steps[0].role = ""; state.steps[0].profile = "implementer";`, validate: true,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "role")
				s["profile"] = "implementer"
			},
		},
		{
			name: "role to member drops cross_provider", workflow: "implement", validate: true,
			setup: `config.workflows.implement.steps[1].cross_provider = true;`,
			edit:  `state.steps[1].role = ""; state.steps[1].profile = "reviewer";`,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "review")
				delete(s, "role")
				delete(s, "cross_provider")
				s["profile"] = "reviewer"
			},
		},
		{
			name: "member to role", workflow: "implement", validate: true,
			setup: `Object.assign(config.workflows.implement.steps[0], {profile: "implementer"}); delete config.workflows.implement.steps[0].role;`,
			edit:  `state.steps[0].profile = ""; state.steps[0].role = "Implementer";`,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "profile")
				s["role"] = "Implementer"
			},
		},
		{
			name: "role nobody has", workflow: "implement", edit: `state.steps[0].role = "Ghost";`,
			wantInvalid: `unknown team role "Ghost"`,
			want: func(t *testing.T, wf map[string]any) {
				step(t, wf, "implement")["role"] = "Ghost"
			},
			wantRefused: "workflows.step.role_nobody",
			wantRoles:   []string{"Coordinator", "Implementer", "Reviewer", "Ghost"},
		},
		{
			name: "step with neither role nor profile", workflow: "implement", edit: `state.steps[0].role = ""; state.steps[0].profile = "";`,
			wantRefused: "workflows.step.member_required", wantSelects: []string{"", "role:Reviewer", ""},
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "role")
				s["profile"] = ""
			},
		},
		{
			name: "payload with no role and an empty profile keeps the role", workflow: "implement",
			edit:        `delete state.steps[0].role; state.steps[0].profile = "";`,
			wantRefused: "workflows.step.member_required",
		},
		{
			name: "a closed step says its role", workflow: "implement",
			wantWho: []string{"onboarding.role.implementer", "onboarding.role.reviewer", ""}, wantSelects: []string{"role:Implementer", "role:Reviewer", ""},
		},
		{
			name: "a closed step says its member", workflow: "implement", edit: `state.steps[0].role = ""; state.steps[0].profile = "implementer";`,
			want: func(t *testing.T, wf map[string]any) {
				s := step(t, wf, "implement")
				delete(s, "role")
				s["profile"] = "implementer"
			},
			wantWho: []string{"implementer", "onboarding.role.reviewer", ""}, wantSelects: []string{"profile:implementer", "role:Reviewer", ""},
		},
		{
			name: "unrelated edit keeps rework, revise, judge and output", workflow: "implement", edit: `state.steps[1].prompt = "Look again.";`,
			want: func(t *testing.T, wf map[string]any) {
				step(t, wf, "review")["prompt"] = "Look again."
			},
		},
		{
			name: "a step moved to another line", workflow: "implement", edit: `view.changeGraph("", () => view.moveTo(state.steps[2], state.steps, 1));`,
			want: func(_ *testing.T, wf map[string]any) {
				steps := wf["steps"].([]any)
				gate := steps[2].(map[string]any)
				gate["of"] = []any{"implement"}
				delete(gate, "judge")
				wf["steps"] = []any{steps[0], gate, steps[1]}
			},
		},
		{
			name: "a loop that would go forward is dropped", workflow: "implement", edit: `view.changeGraph("", () => view.moveTo(state.steps[1], state.steps, 0));`,
			want: func(_ *testing.T, wf map[string]any) {
				steps := wf["steps"].([]any)
				delete(steps[1].(map[string]any), "rework")
				wf["steps"] = []any{steps[1], steps[0], steps[2]}
			},
		},
		{
			name: "a drawn loop asks for an answer that decides it", workflow: "implement", validate: true,
			setup: `const review = config.workflows.implement.steps[1]; delete review.rework; delete review.output; delete config.workflows.implement.steps[2].judge;`,
			edit:  `view.sendBack(state.steps[1], "implement");`,
			want: func(t *testing.T, wf map[string]any) {
				review := step(t, wf, "review")
				review["rework"] = map[string]any{"step": "implement", "when": map[string]any{"field": "verdict", "equals": "changes"}, "max_rounds": 2.0}
				review["output"] = map[string]any{"fields": []any{
					map[string]any{"name": "verdict", "type": "string", "required": true, "max_bytes": 2000.0, "enum": []any{"approve", "changes"}},
					map[string]any{"name": "findings", "type": "string", "max_bytes": 4000.0},
				}}
			},
		},
		{
			name: "a change to the graph is undone", workflow: "implement",
			edit: `view.changeGraph("", () => view.moveTo(state.steps[2], state.steps, 0)); view.undo();`,
		},
		{
			name: "a loop is changed and another one removed", workflow: "implement",
			edit: `state.steps[1].rework.max_rounds = "4"; state.steps[2].revise = "";`,
			want: func(t *testing.T, wf map[string]any) {
				step(t, wf, "review")["rework"].(map[string]any)["max_rounds"] = 4.0
				delete(step(t, wf, "approval"), "revise")
			},
		},
		{
			name: "unrelated edit keeps wake", workflow: "big-goal", edit: `state.steps[0].prompt = "Be brief.";`,
			want: func(t *testing.T, wf map[string]any) {
				step(t, wf, "coordinate")["prompt"] = "Be brief."
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := runEditor(t, tt.workflow, tt.setup, tt.edit)
			want := got.Before
			if tt.want != nil {
				tt.want(t, want)
			}
			if !reflect.DeepEqual(got.After, want) {
				t.Errorf("saved workflow\n got: %v\nwant: %v", got.After, want)
			}
			if tt.wantRoles != nil && !reflect.DeepEqual(got.Roles, tt.wantRoles) {
				t.Errorf("roles = %v, want %v", got.Roles, tt.wantRoles)
			}
			if tt.wantWho != nil && !reflect.DeepEqual(got.Who, tt.wantWho) {
				t.Errorf("who does each step = %v, want %v", got.Who, tt.wantWho)
			}
			if tt.wantSelects != nil && !reflect.DeepEqual(got.Selects, tt.wantSelects) {
				t.Errorf("selector values = %v, want %v", got.Selects, tt.wantSelects)
			}
			switch {
			case tt.wantRefused == "" && !got.Published:
				t.Errorf("publish was refused: %v", got.Refused)
			case tt.wantRefused != "" && (got.Published || len(got.Refused) != 1 || got.Refused[0] != tt.wantRefused):
				t.Errorf("publish = %v, refused %v, want it refused with %q", got.Published, got.Refused, tt.wantRefused)
			}
			if !tt.validate && tt.wantInvalid == "" {
				return
			}
			manifestPath := filepath.Join(t.TempDir(), "goworker.yaml")
			if err := os.WriteFile(manifestPath, got.Config, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.CommandContext(t.Context(), binary, "config", "validate", manifestPath).CombinedOutput()
			switch {
			case tt.wantInvalid != "" && (err == nil || !strings.Contains(string(out), tt.wantInvalid)):
				t.Errorf("config validate = %v: %s, want it to refuse %q", err, out, tt.wantInvalid)
			case tt.wantInvalid == "" && (err != nil || strings.Contains(string(out), "warning")):
				t.Errorf("config validate: %v: %s", err, out)
			}
		})
	}
}

// TestMailTemplatePublishesAndDecides opens the template as the picker does, in both languages,
// publishes it without a change and tries its decision with the real program.
func TestMailTemplatePublishesAndDecides(t *testing.T) {
	t.Parallel()
	binary := buildGoworker(t)
	texts := catalogs(t)
	// A value of each try is the one of the field that the decision reads; empty is a missing one.
	tests := []struct {
		kind, lang, workflow, decision string
		paths                          map[string]string
	}{
		{"mail", "en", "answer-mail", "kind-of-mail", map[string]string{"Automatic reply": "automatic-reply", "Complaint": "complaint", "Question": "question", "": ""}},
		{"mail", "es", "responder-mail", "tipo-de-mail", map[string]string{"Respuesta automática": "respuesta-automatica", "Reclamo": "reclamo", "Consulta": "consulta", "": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.kind+" "+tt.lang, func(t *testing.T) {
			t.Parallel()
			names := maps.Clone(texts[tt.lang])
			maps.DeleteFunc(names, func(key, _ string) bool { return !strings.HasPrefix(key, "flowtpl.") })
			text, err := json.Marshal(names)
			if err != nil {
				t.Fatal(err)
			}
			got := runEditor(t, "", "", fmt.Sprintf(`
const text = %s;
view.t = (key) => { if (key.startsWith("flowtpl.") && !text[key]) throw new Error("no text for " + key); return text[key] ?? key; };
Object.assign(state, view.buildInitialEditorState("", %q, null));`, text, tt.kind))
			if !got.Published {
				t.Fatalf("publish was refused: %v", got.Refused)
			}
			manifest := filepath.Join(t.TempDir(), "goworker.yaml")
			if err := os.WriteFile(manifest, got.Config, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", manifest).CombinedOutput(); err != nil || strings.Contains(string(out), "warning") {
				t.Fatalf("config validate: %v: %s", err, out)
			}
			var config struct {
				Profiles  map[string]struct{ Access string }
				Workflows map[string]struct {
					Steps []struct {
						Profile string
						Paths   []struct {
							Rules []struct{ Field string }
						}
					}
				}
			}
			if err := json.Unmarshal(got.Config, &config); err != nil {
				t.Fatal(err)
			}
			steps := config.Workflows[tt.workflow].Steps
			if len(steps) != 3 {
				t.Fatalf("workflow %q has %d steps, want 3", tt.workflow, len(steps))
			}
			if access := config.Profiles[steps[0].Profile].Access; access != "read_only" {
				t.Errorf("the reader has access %q, want read_only", access)
			}
			for value, want := range tt.paths {
				values := map[string]any{}
				if value != "" {
					field := steps[1].Paths[0].Rules[0].Field
					values[field] = value
				}
				input, err := json.Marshal(values)
				if err != nil {
					t.Fatal(err)
				}
				out, err := exec.CommandContext(t.Context(), binary, "config", "try", manifest, tt.workflow, tt.decision, "--values", string(input)).CombinedOutput()
				if err != nil {
					t.Fatalf("config try %s: %v: %s", input, err, out)
				}
				var taken struct {
					Path    string
					Missing []string
				}
				if err = json.Unmarshal(out, &taken); err != nil {
					t.Fatal(err)
				}
				// Without the value the task waits for the person.
				if value == "" {
					if taken.Path != "" || len(taken.Missing) != 1 {
						t.Errorf("try %s = %s, want no path and the value missing", input, out)
					}
				} else if taken.Path != want || len(taken.Missing) > 0 {
					t.Errorf("try %s = %s, want path %q", input, out, want)
				}
			}
		})
	}
}

// Each template of the picker shows its own way to build a flow, and together they fill its rows of three
// and of two columns.
func TestTemplatesOfThePickerAreAllDifferent(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join("frontend", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, match := range regexp.MustCompile(`data-template="([^"]+)"`).FindAllStringSubmatch(string(page), -1) {
		kinds = append(kinds, match[1])
	}
	if len(kinds) == 0 || len(kinds)%6 != 0 {
		t.Errorf("the picker has %d templates, which leave a hole in a row", len(kinds))
	}
	list, err := json.Marshal(kinds)
	if err != nil {
		t.Fatal(err)
	}
	runSendPage(t, fmt.Sprintf(`
const logic = require(process.argv[1]);
const shape = (steps = []) => steps.map((step) => [step.type, Boolean(step.rework), (step.paths ?? step.branches ?? []).map((path) => shape(path.steps))]);
const seen = new Map();
for (const kind of %s) {
  const drawn = JSON.stringify(shape(logic.workflowTemplate(kind, base([])).steps));
  assert.equal(seen.get(drawn), undefined, kind + " repeats the structure of another template");
  seen.set(drawn, kind);
}`, list))
}

// The daemon takes the template with rounds as it comes, in both languages.
func TestReworkTemplate(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
for (const [lang, id, steps] of [["en", "correct-until-right", ["make", "review", "approval"]], ["es", "corregir-hasta-que-este-bien", ["hacer", "revisar", "aprobacion"]]]) {
  for (const hasCheck of [false, true]) {
    const source = base([agent("work", "reader")]);
    if (hasCheck) source.projects.app.check = { argv: ["true"] };
    const page = flowPage(source, "plan", lang);
    page.state = page.context.workflowEditorState = page.context.buildInitialEditorState("", "rework", null);
    page.context.renderEditorSteps();
    assert.equal(publishes(page), true, lang);
    const config = saved(page);
    assert.equal(daemonSays(config), "", lang);
    const [make, review, approval] = config.workflows[id].steps;
    same([make.id, review.id, approval.id], steps);
    same([review.rework.step, review.rework.max_rounds, approval.revise], [make.id, 2, make.id]);
    assert.equal(make.check ?? false, hasCheck);
    assert.equal(make.max_fix_attempts ?? 0, hasCheck ? 2 : 0);
  }
}
`)
}

// The triggers of a workflow are published with it: one keeps its inputs when their names change, a
// new one gets an ID, and one that was removed goes away. Those of other workflows stay as they are.
func TestEditorPublishesTheTriggers(t *testing.T) {
	t.Parallel()
	setup := `
const start = (workflow, inputs) => ({ source: "git", project: "app", branch: "main", target: { workflow, inputs } });
config.triggers = { "implement-commits": start("implement", { task: "{{.title}}" }), old: start("implement", { task: "x" }), other: start("review-pr", { pull_request: "{{.branch}}" }) };`
	edit := `
const [task] = state.inputs.filter(({ name }) => name === "task");
view.saveDraftTrigger({}, { source: "git", project: "app", branch: "next", target: { workflow: "implement", inputs: { task: "{{.message}}" } } }, "");
task.name = "request";
view.removeDraftTrigger(state.triggers.find(({ id }) => id === "old").uid);
view.changed = view.withDraftTriggers(view.currentConfig, "implement").triggers;
view.undo();
view.back = Object.keys(view.withDraftTriggers(view.currentConfig, "implement").triggers);
task.name = "";
view.refused = [];
process.stdout.write(JSON.stringify({ changed: view.changed, back: view.back }));
process.exit(0);`
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	dir, err := filepath.Abs("frontend")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), node, "-e", editorScript, filepath.Join(dir, "logic.js"), filepath.Join(dir, "app", "views"), t.TempDir(), "implement", setup, edit).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	type target struct {
		Inputs map[string]string `json:"inputs"`
	}
	var got struct {
		Changed map[string]struct {
			Branch string `json:"branch"`
			Target target `json:"target"`
		} `json:"changed"`
		Back []string `json:"back"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	inputs := make(map[string]map[string]string)
	for id, trigger := range got.Changed {
		inputs[id] = trigger.Target.Inputs
	}
	want := map[string]map[string]string{
		"implement-commits":   {"request": "{{.title}}"},
		"implement-commits-2": {"request": "{{.message}}"},
		"other":               {"pull_request": "{{.branch}}"},
	}
	if !reflect.DeepEqual(inputs, want) {
		t.Errorf("triggers = %v, want %v", inputs, want)
	}
	if len(got.Back) != 4 {
		t.Errorf("after undo = %v", got.Back)
	}
}

// The first-run configuration is built in the webview, so this test validates
// what it publishes with the daemon's own manifest validation.
func TestStarterManifestPassesValidation(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	binary := buildGoworker(t)

	const script = `
const logic = require(process.argv[1]);
const [root, check, ...members] = process.argv.slice(2);
const projects = members.includes("without-project") ? [] : [{ root, name: "app", check: logic.checkArgv(check, null) }];
if (members[0] === "empty" || members[0] === "first-member") {
  const empty = logic.starterManifest({ projects, start: "empty" });
  const config = members[0] === "empty" ? empty
    : logic.applyMemberEdit(empty, { isNew: true, name: "lead", role: "Coordinator", adapter: "claude" });
  process.stdout.write(JSON.stringify(config));
} else {
  const team = members[0] === "propose"
    ? logic.proposeTeam(logic.providerChoices({providers: members.slice(1).filter((id) => id !== "without-project").map((id) => ({id, installed: true, auth: "signed_in"}))}))
    : members.map((member) => { const [role, providers, share] = member.split("="); const [provider, ...partners] = providers.split("+"); return { role, provider, partners, share }; });
  process.stdout.write(JSON.stringify(logic.starterManifest({ projects, members: team })));
}`
	type starterCase struct {
		name, check string
		members     []string
	}
	tests := []starterCase{
		{"recommended team", "go test ./...", []string{"coordinator=claude", "implementer=codex", "designer=codex", "reviewer=claude"}},
		{"empty start", "", []string{"empty"}},
		{"empty without a project", "", []string{"empty", "without-project"}},
		{"sample without a project", "", []string{"propose", "without-project", "codex", "claude"}},
		{"first member after empty start", "", []string{"first-member"}},
		{"without a check", "", []string{"coordinator=claude", "implementer=claude", "designer=claude", "reviewer=claude"}},
		{"several of a role", "npm test", []string{"coordinator=codex", "implementer=codex", "implementer=claude", "implementer=antigravity", "reviewer=codex", "reviewer=claude"}},
		{"sharing by turns", "go test ./...", []string{"coordinator=codex+claude=rotate", "implementer=codex+claude+antigravity=rotate", "reviewer=claude"}},
		{"sharing by priority", "go test ./...", []string{"coordinator=claude", "implementer=codex+claude=fallback", "reviewer=claude+codex=fallback"}},
		{"antigravity with a simulated coordinator", "make test && make lint", []string{"coordinator=fake", "implementer=antigravity", "reviewer=antigravity"}},
		{"without a reviewer", "go test ./...", []string{"coordinator=claude", "implementer=claude"}},
		{"simulated with a check", "go test ./...", []string{"coordinator=fake", "implementer=fake", "designer=fake", "reviewer=fake"}},
		{"simulated without a check", "", []string{"coordinator=fake", "implementer=fake", "reviewer=fake"}},
	}
	for _, ready := range [][]string{
		nil,
		{"codex"},
		{"claude"},
		{"antigravity"},
		{"codex", "claude"},
		{"codex", "antigravity"},
		{"claude", "antigravity"},
	} {
		name := "proposal without ready providers"
		if len(ready) > 0 {
			name = "proposal with " + strings.Join(ready, " and ")
		}
		tests = append(tests, starterCase{name: name, members: append([]string{"propose"}, ready...)})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			data, err := exec.CommandContext(t.Context(), node, append([]string{"-e", script, logic, dir, tt.check}, tt.members...)...).Output()
			if err != nil {
				t.Fatalf("node: %v", err)
			}
			manifestPath := filepath.Join(dir, "goworker.yaml")
			if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", manifestPath).CombinedOutput(); err != nil || strings.Contains(string(out), "warning") {
				t.Fatalf("config validate: %v: %s\n%s", err, out, data)
			}
		})
	}
}

// A role that joins the team later brings the workflow that gives it work.
func TestRoleWorkflowsPassValidation(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const script = `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const members = ["coordinator", "implementer"].map((role) => ({ role, provider: "claude" }));
let config = logic.starterManifest({ projects: [{ root: process.argv[2], name: "app", check: ["go", "test", "./..."] }], members });
assert.equal(logic.roleWorkflow(config, "implementer"), null, "the team has one");
for (const role of ["designer", "reviewer"]) {
  config = logic.applyMemberEdit(config, { isNew: true, name: role, role: logic.roleName(role), adapter: "claude", access: role === "designer" ? "edit_and_run" : "read_only" });
  config = logic.addRoleWorkflow(config, role);
}
assert.deepEqual(Object.keys(config.workflows), ["implement", "big-goal", "write-tests", "design", "review-pr"]);
assert.deepEqual(config.tools[0].workflows, ["implement", "design"], "the coordinator can launch it");
assert.match(config.workflows["big-goal"].steps[0].prompt, /design for a change/);
// A team without a coordinator gets the tool too.
let bare = logic.starterManifest({ projects: [{ root: process.argv[2], name: "app", check: null }], members });
delete bare.team.coordinator; delete bare.profiles.coordinator; delete bare.workflows["big-goal"]; delete bare.tools;
bare = logic.applyMemberEdit(bare, { isNew: true, name: "boss", role: "Coordinator", adapter: "claude", access: "read_only", tools: ["task.submit"] });
bare = logic.addRoleWorkflow(bare, "coordinator");
assert.equal(logic.standardRole(" reviewer "), "reviewer");
assert.equal(logic.standardRole("Tester"), "");
process.stdout.write(JSON.stringify([config, bare]));`
	data, err := exec.CommandContext(t.Context(), node, "-e", script, logic, dir).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var configs []json.RawMessage
	if err := json.Unmarshal(data, &configs); err != nil {
		t.Fatal(err)
	}
	binary := buildGoworker(t)
	for i, config := range configs {
		path := filepath.Join(dir, fmt.Sprintf("team%d.yaml", i))
		if err := os.WriteFile(path, config, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", path).CombinedOutput(); err != nil {
			t.Errorf("config validate: %v: %s\n%s", err, out, config)
		}
	}
}

func TestWorkflowsAfterEmptyStart(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
Object.assign(context, {
  GoWorkerLogic: logic, workflowsConfigLoaded: true,
  currentConfig: logic.starterManifest({ start: "empty", projects: [{ root: "/work/shop", name: "shop" }] }),
  patchChildren: (node, rows) => { node.children = rows; },
});
load(context, process.argv[2]);
vm.runInContext("renderWorkflows();", context);
assert.equal($("workflows-grid").children.length, 0);
assert.equal($("workflows-empty").hidden, false);
assert.equal($("workflows-no-config").hidden, true);
assert.equal($("workflow-new-button").hidden, false);
`, "logic.js", "app/views/workflows.js")
}

func TestWorkflowRowsKeepTheirReadingOrder(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, calls } = makeWindow();
const run = () => vm.runInContext("renderWorkflows()", context);
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]),
  workflowsConfigLoaded: true, currentConfig: null, daemonLive: () => false,
  roleLabel: String, icon: (name) => ({ name }), cardTriggersNode: () => ({ className: "card-triggers" }),
  openNewTask: (name, opener) => calls.push([name, opener]),
});
load(context, ...process.argv.slice(2, 4));
context.patchChildren = (node, rows) => { node.children = rows; };
context.openWorkflowEditor = (name, template, opener) => calls.push([name, template, opener]);
run();
assert.equal($("workflows-no-config").hidden, false);
assert.equal($("workflow-new-button").hidden, true);

context.currentConfig = { workflows: {
  zeta: { projects: ["docs"] },
  alpha: { projects: ["site"], steps: [{ type: "agent", role: "Writer" }, { type: "approval" }] },
} };
run();
const grid = $("workflows-grid");
assert.deepEqual(Array.from(grid.children, (row) => row.dataset.key), ["alpha", "zeta"]);
const [title, steps, triggers, actions] = grid.children[0].children;
assert.equal(title.children[0].textContent, "alpha");
assert.equal(title.children[1].textContent, "site");
assert.equal(steps.attributes.role, "img");
assert.deepEqual(Array.from(steps.children, (step) => [step.children[0].name, step.children[1].textContent]), [
  ["agent", "Writer"], ["approval", "workflows.step.kind.approval"],
]);
assert.equal(steps.className, "workflow-step-list relay");
assert.equal(steps.children[0].className, "workflow-step run");
assert.equal(steps.attributes["aria-label"], "Writer, workflows.step.kind.approval");
assert.equal(triggers.className, "card-triggers");
let [start, edit] = actions.children;
assert.equal(start.disabled, true);
assert.equal(edit.disabled, undefined);
assert.deepEqual([start.tag, edit.tag, start.type, edit.type], ["button", "button", "button", "button"]);
assert.equal(edit.dataset.editWorkflow, "alpha");
assert.equal(start.dataset.needsDaemon, "");
assert.equal(start.className, "action-button workflow-run-button");

context.daemonLive = () => true;
run();
assert.equal($("workflows-no-config").hidden, true);
assert.equal($("workflow-new-button").hidden, false);
[start, edit] = grid.children[0].children[3].children;
assert.equal(start.disabled, false);
start.onclick({ currentTarget: start });
edit.onclick({ currentTarget: edit });
assert.deepEqual(calls, [["alpha", start], ["alpha", null, edit]]);

const html = fs.readFileSync(process.argv[4], "utf8");
assert.ok(html.indexOf('id="workflows-grid"') < html.indexOf('id="triggers-section"'));
assert.doesNotMatch(html, /data-i18n="triggers.all.subtitle"/);
assert.match(html, /id="workflow-add-card"[^>]* hidden>/);
const css = fs.readFileSync(process.argv[5], "utf8");
assert.match(css, /\.workflow-card-actions { grid-column: 2; grid-row: 1; }/);
assert.match(css, /@media \(width < 520px\)\s*{[^{}]*\.workflows-grid[^{}]*{ min-height: 44px; min-width: 44px;/);
assert.match(css, /\.card-trigger\.is-paused small,[^{}]*{ color: var\(--amber\); }/);
assert.match(css, /\.card-trigger\.has-error small,[^{}]*{ color: var\(--red\); }/);
assert.match(css, /\.card-trigger\.is-paused small,[^{}]*::before { content: "Ⅱ" \/ ""/);
assert.match(css, /\.card-trigger\.has-error small,[^{}]*::before { content: "×" \/ ""/);
`, "logic.js", "app/ui.js", "app/views/workflows.js", "index.html", "style.css")
}

// Whoever starts from Empty adds members, workflows and a project in any order, and the daemon takes
// each publication.
func TestEveryOrderFromEmptyPublishes(t *testing.T) {
	t.Parallel()
	const script = `
const logic = require(process.argv[1]);
const { context, $ } = makeWindow();
Object.assign(context, { GoWorkerLogic: logic, setRadioValue() {}, refreshDrawerChips() {} });
load(context, process.argv[2]);
const [root, check, ...order] = process.argv.slice(3);
const project = { root, name: "app", check: logic.checkArgv(check, null) };
let config = logic.starterManifest({ projects: [], start: "empty" });
const does = {
  project: () => logic.withProjects(config, [project]),
  // A member comes from the form of Team, with the workflow of its role or without it.
  member: (role, brings) => {
    Object.assign(context, { currentConfig: config, role, teamDrawerState: { isNew: true, filled: {} } });
    $("member-workflow").checked = brings === "workflow";
    vm.runInContext("chooseMemberRole(role)", context);
    context.added = logic.applyMemberEdit(config, { isNew: true, name: role, role: logic.roleName(role), adapter: "claude", access: role === "implementer" ? "edit_and_run" : "read_only" });
    return vm.runInContext("withMemberWorkflow(added, role)", context);
  },
  workflow: (kind, launch) => {
    const { name, ...template } = kind === "check"
      ? { ...logic.workflowTemplate("blank", config), name: "check", steps: [{ id: "test", type: "check" }, { id: "review", type: "approval", of: ["test"] }] }
      : logic.workflowTemplate(kind, config);
    const next = logic.applyWorkflowEdit(config, { isNew: true, name, ...template });
    const [launcher] = logic.workflowLaunchers(config, template.steps);
    return launch === "launch" ? logic.withLauncher(next, launcher, name) : next;
  },
};
process.stdout.write(JSON.stringify(order.map((step) => {
  const [what, ...rest] = step.split(":");
  config = does[what](...rest);
  return config;
})));`
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	args := []string{"-e", fakeWindow + script}
	for _, file := range []string{"logic.js", "app/views/member_role.js"} {
		var path string
		if path, err = filepath.Abs(filepath.Join("frontend", file)); err != nil {
			t.Fatal(err)
		}
		args = append(args, path)
	}
	binary := buildGoworker(t)
	const warning = "nobody on the team can launch tasks"
	for _, tt := range []struct {
		name, check string
		order       []string
		launches    bool
	}{
		{"member then workflow", "", []string{"project", "member:implementer", "workflow:rework"}, false},
		{"member then workflow with tests", "go test ./...", []string{"project", "member:implementer", "workflow:rework", "workflow:write-tests"}, false},
		{"member with its workflow", "", []string{"project", "member:implementer:workflow", "member:reviewer:workflow"}, false},
		{"workflow then member", "go test ./...", []string{"project", "workflow:check", "member:implementer"}, false},
		{"coordinator first", "", []string{"project", "member:coordinator:workflow", "member:implementer", "workflow:rework:launch"}, true},
		{"coordinator first, not launching", "", []string{"project", "member:coordinator", "member:implementer", "workflow:rework"}, false},
		{"coordinator last", "", []string{"project", "member:implementer:workflow", "member:coordinator:workflow"}, true},
		{"coordinator last, without its workflow", "", []string{"project", "member:implementer:workflow", "member:coordinator", "workflow:write-tests:launch"}, true},
		{"no project, then one", "", []string{"member:implementer", "workflow:rework", "project"}, false},
		{"no project, then one with tests", "go test ./...", []string{"member:coordinator", "member:implementer", "workflow:rework:launch", "project"}, true},
		{"no project, workflow first", "go test ./...", []string{"workflow:check", "member:implementer", "project", "member:coordinator"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			data, err := exec.CommandContext(t.Context(), node, append(append(slices.Clone(args), dir, tt.check), tt.order...)...).Output()
			if err != nil {
				t.Fatalf("node: %v", err)
			}
			var configs []json.RawMessage
			if err := json.Unmarshal(data, &configs); err != nil {
				t.Fatal(err)
			}
			var out []byte
			for i, config := range configs {
				path := filepath.Join(dir, fmt.Sprintf("step%d.json", i))
				if err := os.WriteFile(path, config, 0o600); err != nil {
					t.Fatal(err)
				}
				if out, err = exec.CommandContext(t.Context(), binary, "config", "validate", path).CombinedOutput(); err != nil {
					t.Fatalf("after %s: %v: %s\n%s", tt.order[i], err, out, config)
				}
			}
			if warned := strings.Contains(string(out), warning); warned == tt.launches {
				t.Errorf("the last publication says that nobody launches tasks: %v\n%s", warned, out)
			}
		})
	}
}

// The box that lets the coordinator launch a workflow follows the steps, and only a ticked one grants it.
func TestLaunchBox(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
const profile = { adapter: "claude", access: "read_only" };
const member = (role, name) => ({ role, profile: name, description: role });
const config = {
  apiVersion: "goworker/v1", projects: { shop: { root: "/work/shop" } }, profiles: { boss: profile, dev: profile },
  team: { boss: member("Coordinator", "boss"), dev: member("Implementer", "dev") },
  workflows: { fix: { projects: ["shop"], inputs: {}, steps: [{ id: "work", type: "agent", profile: "dev", prompt: "Fix it." }, { id: "review", type: "approval", of: ["work"] }] } },
};
let sent;
Object.assign(context, { GoWorkerLogic: logic, currentConfig: config, toolbox: null });
load(context, ...process.argv.slice(2));
Object.assign(context, { joinNames: (names) => names.join(", "), currentSnapshot: { tasks: [] }, publishConfig: async (next) => { sent = next; }, clearWorkflowDrawerErrors() {}, validateWorkflowFormBeforePublish: () => true });
const run = (code) => vm.runInContext(code, context);
const open = () => {
  run('workflowEditorState = buildInitialEditorState("fix", null, null); workflowEditorState.saved = draftText();');
  $("workflow-name").value = "fix";
  $("workflow-launch").checked = true;
  run("syncPublish()");
};
const publish = async () => { sent = null; await run("submitWorkflowDrawer({ preventDefault() {} })"); return sent; };
run("let workflowEditorState = null, pendingWorkflowAuthority = null;");
(async () => {
  open();
  assert.equal($("workflow-launch-row").hidden, false);
  assert.equal($("workflow-launch-text").textContent, "workflows.drawer.launch");
  assert.equal($("workflow-drawer-publish").disabled, false, "the box alone is something to publish");
  assert.equal(run("isWorkflowChanged()"), false, "and nothing to lose");
  const ticked = await publish();
  assert.deepEqual(ticked.tools, [{ name: "task.submit", kind: "hub", workflows: ["fix"], max_children: 3 }]);
  assert.deepEqual([ticked.profiles.boss.tools, ticked.profiles.dev.tools], [["task.submit"], undefined]);

  $("workflow-launch").checked = false;
  run("syncPublish()");
  assert.equal($("workflow-drawer-publish").disabled, true);
  const unticked = await publish();
  assert.deepEqual([unticked.tools, unticked.profiles], [undefined, config.profiles]);

  $("workflow-launch").checked = true;
  run('workflowEditorState.steps[0].profile = "boss"; syncPublish();');
  assert.equal($("workflow-launch-row").hidden, true, "who launches a workflow cannot work in it");
  const own = await publish();
  assert.deepEqual([own.tools, own.profiles], [undefined, config.profiles]);
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/decision_editor.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// The template that divides a task, and the one of the sample team, are the split-task workflow of
// goworker init. The daemon says it in its own form.
func TestSplitTemplateIsTheOneOfInit(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	binary, dir := buildGoworker(t), t.TempDir()
	run := func(name string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return out
	}
	run("git", "init", "-q", ".")
	run("git", "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "--allow-empty", "-m", "start")
	run(binary, "init", "--dir", dir, "--template", "starter")

	state := []string{"--state-dir", filepath.Join(t.TempDir(), "state")}
	serve := exec.CommandContext(t.Context(), binary, append(state, "serve")...)
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Signal(os.Interrupt)
		_ = serve.Wait()
	})
	deadline := time.Now().Add(20 * time.Second)
	for exec.CommandContext(t.Context(), binary, append(state, "status")...).Run() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the daemon did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	run(binary, append(state, "config", "apply", filepath.Join(dir, "goworker.yaml"), "--yes")...)
	shown := run(binary, append(state, "config", "show")...)
	run(node, "-e", `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const { config } = JSON.parse(process.argv[2]);
const { role: _, ...split } = config.workflows["split-task"].steps[0];
const { name, ...template } = logic.workflowTemplate("split-task", { ...config, workflows: { implement: config.workflows.implement } });
assert.equal(name, "split-task");
const who = template.steps[0].profile;
assert.equal(who, "reviewer");
assert.deepEqual(template, { ...config.workflows["split-task"], steps: [{ ...split, profile: who }, config.workflows["split-task"].steps[1]] });

const sample = logic.starterManifest({ projects: [{ root: "/work", name: template.projects[0] }], members: logic.proposeTeam([]) });
assert.deepEqual(sample.workflows["split-task"], config.workflows["split-task"]);

// Without implement, or where it does not run, the person chooses who gets the tasks.
for (const workflows of [undefined, { implement: { ...config.workflows.implement, projects: ["other"] } }]) {
  assert.equal(logic.workflowTemplate("split-task", { ...config, workflows }).steps[1].workflow, "");
}`, logic, string(shown))
}
