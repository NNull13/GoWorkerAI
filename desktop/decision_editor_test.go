package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIDsFromTheNamesOfAPerson(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
for (const [text, want] of [
  ["Big invoice", "big-invoice"], ["  Tamaño: ¿más de 1.000?  ", "tamano-mas-de-1-000"], ["请假", ""], ["", ""], [undefined, ""],
  ["a".repeat(59) + " b", "a".repeat(59)],
]) assert.equal(logic.idFromText(text), want, text);

const path = (title, name = "") => ({title, name});
for (const [name, paths, want] of [
  ["from the title", [path("Big invoice"), path("", "else")], ["big-invoice", "else"]],
  ["one that has a name keeps it", [path("Renamed", "big"), path("Big")], ["big", "big-2"]],
  ["repeated", [path("Mail"), path("mail"), path("MAIL")], ["mail", "mail-2", "mail-3"]],
  ["reserved", [path("Else"), path("Wait"), path("", "else")], ["else-2", "wait-2", "else"]],
  ["no letters", [path("请假"), path("")], ["path-1", "path-2"]],
]) assert.deepEqual(logic.pathNames(paths), want, name);
`, "logic.js")
}

// A step without an ID gets one that no step has, wherever that step is.
func TestStepsInsidePathsKeepTheirIDsUnique(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const paths = [{name: "a", rules: [], steps: [{id: "agent", type: "agent", profile: "dev"}, {type: "agent", profile: "dev"}]}];
const {workflows} = logic.applyWorkflowEdit({}, {isNew: true, name: "mail", projects: ["app"], steps: [
  {type: "agent", profile: "dev"}, {type: "decision", unknown: "wait", paths, else: {then: "continue", steps: []}},
]});
assert.deepEqual(logic.manifestSteps(workflows.mail.steps).map((step) => step.id), ["agent-2", "decision", "agent", "agent-3"]);
// What the daemon assumes is not written.
assert.deepEqual(Object.keys(workflows.mail.steps[1]), ["id", "type", "paths"]);
`, "logic.js")
}

// The editor offers a step only what the daemon accepts, and says first where a review is missing.
func TestWaysOfTheEditorAreTheOnesOfTheDaemon(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const agent = (id) => ({id, type: "agent"});
const edit = (id) => ({id, type: "agent", edits: true});
const review = {id: "ok", type: "approval"};
const finish = (...steps) => ({finish: true, steps});
const go = (...steps) => ({finish: false, steps});
const decide = (id, ...paths) => ({id, type: "decision", paths});
const order = (steps, earlier, later) => {
  const placed = logic.placedSteps(steps);
  const [a, b] = [earlier, later].map((id) => placed.find(({step}) => step.id === id));
  return [logic.alwaysBefore(a, b), logic.canBefore(a, b)];
};
for (const [name, steps, always, can] of [
  ["before the decision", [agent("a"), decide("d", go(), go()), agent("z")], true, true],
  ["one of two paths", [decide("d", go(agent("a")), go()), agent("z")], false, true],
  ["the only path that goes on", [decide("d", go(agent("a")), finish()), agent("z")], true, true],
  ["a path that finishes", [decide("d", finish(agent("a")), go()), agent("z")], false, false],
  ["the same path", [decide("d", go(agent("a"), agent("z")), go())], true, true],
  ["another path", [decide("d", go(agent("a")), go(agent("z")))], false, false],
  ["another path that is the only one to go on", [decide("d", go(agent("a")), finish(agent("z")))], false, false],
  ["inside a later decision", [agent("a"), decide("d", go(agent("z")), go())], true, true],
  ["two levels up", [decide("d", go(decide("e", go(agent("a")), finish())), finish()), agent("z")], true, true],
  ["a path that ends inside", [decide("d", go(agent("a"), decide("e", finish(), finish())), go()), agent("z")], false, false],
]) assert.deepEqual(order(steps, "a", "z"), [always, can], name);

const paths = [go(edit("a")), go()];
const ends = [finish(edit("a")), finish(), go()];
const open = [go(), finish()];
const deep = [go(decide("e", go(edit("a")), go())), go()];
const both = [go(edit("a")), go(edit("b"))];
for (const [name, steps, want] of [
  ["reviewed below", [decide("d", ...paths), review], []],
  ["reviewed inside", [decide("d", go(edit("a"), review), go())], []],
  ["not reviewed", [decide("d", ...paths)], [[paths[0], "flow"]]],
  ["each path that changes files", [decide("d", ...both)], [[both[0], "flow"], [both[1], "flow"]]],
  ["a path that finishes before the review", [decide("d", ...ends), review], [[ends[0], ends[0]]]],
  ["changed before a path that finishes", [edit("a"), decide("d", ...open), review], [[null, open[1]]]],
  ["changed after the review", [review, decide("d", ...open), edit("a")], [[null, "flow"]]],
  ["a path inside another", [decide("d", ...deep)], [[deep[0].steps[0].paths[0], "flow"]]],
  ["nothing changes", [agent("a"), decide("d", ...open)], []],
]) {
  const found = logic.missingReviews(steps, (step) => step.edits === true);
  assert.deepEqual(found.map(({path, steps: end}) => [path, end]), want.map(([path, end]) => [path, end === "flow" ? steps : end.steps]), name);
}
`, "logic.js")
}

// decidingFlow gives the starter team a workflow whose decision holds another one, with the settings
// of a step that the editor does not show.
const decidingFlow = `
Object.assign(config.profiles, {reader: {adapter: "claude", access: "read_only"}});
config.workflows.mail = {
  projects: ["app"],
  inputs: {amount: {type: "decimal"}, urgent: {type: "boolean", required: true}},
  steps: [
    {id: "classify", type: "agent", profile: "reader", prompt: "Read it.", output: {fields: [{name: "kind", type: "string", required: true, max_bytes: 20, enum: ["Invoice", "claim"]}]}},
    {id: "route", type: "decision", unknown: "big", paths: [
      {name: "big", label: "Big invoice", match: "any", rules: [{field: "classify.kind", is: "equals", value: "Invoice"}, {field: "input.amount", is: "greater_than", value: "1000"}],
        steps: [{id: "draft", type: "agent", role: "Implementer", check: true, allow_empty: true}]},
      {name: "files", rules: [{field: "files", is: "starts_with", value: "docs/"}], then: "finish"},
    ], else: {label: "The rest", steps: [
      {id: "inner", type: "decision", paths: [{name: "soon", rules: [{field: "input.urgent", is: "equals", value: "true"}]}]},
    ]}},
    {id: "ok", type: "approval", of: ["classify", "draft"]},
  ],
};
`

func TestFlowEditorSavesDecisions(t *testing.T) {
	t.Parallel()
	binary := buildGoworker(t)
	route := func(t *testing.T, wf map[string]any) map[string]any { return step(t, wf, "route") }
	path := func(t *testing.T, wf map[string]any, i int) map[string]any {
		return route(t, wf)["paths"].([]any)[i].(map[string]any)
	}
	tests := []struct {
		name, edit  string
		want        func(t *testing.T, wf map[string]any)
		wantRefused string
	}{
		{name: "saved without changes"},
		{
			name: "renamed fields and paths", edit: `
state.inputs.find((field) => field.name === "amount").name = "total";
state.steps[0].outputFields[0].name = "sort";
state.steps[1].paths[0].title = "Huge";
state.steps[1].paths[2].title = "";
view.renameDecision(state.steps[1], "Which way");`,
			want: func(t *testing.T, wf map[string]any) {
				inputs := wf["inputs"].(map[string]any)
				inputs["total"] = inputs["amount"]
				delete(inputs, "amount")
				step(t, wf, "classify")["output"].(map[string]any)["fields"].([]any)[0].(map[string]any)["name"] = "sort"
				big := path(t, wf, 0)
				big["label"] = "Huge"
				big["rules"].([]any)[0].(map[string]any)["field"] = "classify.sort"
				big["rules"].([]any)[1].(map[string]any)["field"] = "input.total"
				delete(route(t, wf)["else"].(map[string]any), "label")
				route(t, wf)["id"] = "which-way"
			},
		},
		{
			name: "emptied and repeated names", edit: `
view.renameDecision(state.steps[1], "ok");
view.renameDecision(state.steps[1], " ");
view.renameDecision(state.steps[1].paths[2].steps[0], "ok");
state.steps[1].paths[0].rules.pop();`,
			want: func(t *testing.T, wf map[string]any) {
				delete(path(t, wf, 0), "match")
				path(t, wf, 0)["rules"] = path(t, wf, 0)["rules"].([]any)[:1]
				route(t, wf)["else"].(map[string]any)["steps"].([]any)[0].(map[string]any)["id"] = "ok-2"
			},
		},
		{
			name: "number with a comma", edit: `state.steps[1].paths[0].rules[1].value = " 1000,50 ";`,
			want: func(t *testing.T, wf map[string]any) {
				path(t, wf, 0)["rules"].([]any)[1].(map[string]any)["value"] = "1000.50"
			},
		},
		{
			name: "new path", edit: `
const urgent = state.inputs.find((field) => field.name === "urgent").uid;
const added = view.newPath({title: "¿Es urgente?", rules: [view.newRule({source: urgent, is: "equals", value: "true"})], finish: true});
state.steps[1].paths.splice(-1, 0, added);
state.steps[1].unknown = added.uid;`,
			want: func(t *testing.T, wf map[string]any) {
				route(t, wf)["unknown"] = "es-urgente"
				route(t, wf)["paths"] = append(route(t, wf)["paths"].([]any), map[string]any{
					"name": "es-urgente", "label": "¿Es urgente?", "then": "finish",
					"rules": []any{map[string]any{"field": "input.urgent", "is": "equals", "value": "true"}},
				})
			},
		},
		{
			name: "copied path", edit: `
const [copy] = view.copyPaths([state.steps[1].paths[0]], new Set(view.allStepIds()), new Map());
Object.assign(copy, {name: "", label: "", title: "Copy"});
state.steps[1].paths.splice(1, 0, copy);`,
			want: func(t *testing.T, wf map[string]any) {
				// The copy keeps the settings that the editor does not show.
				paths := route(t, wf)["paths"].([]any)
				route(t, wf)["paths"] = []any{paths[0], map[string]any{
					"name": "copy", "match": "any", "rules": paths[0].(map[string]any)["rules"],
					"steps": []any{map[string]any{"id": "draft-2", "type": "agent", "role": "Implementer", "check": true, "allow_empty": true}},
				}, paths[1]}
			},
		},
		{
			name: "new step with the ID of a deleted one", edit: `
state.steps[1].paths[0].steps = [];
view.addStep("agent", state.steps[1].paths[0].steps);
Object.assign(state.steps[1].paths[0].steps[0], {id: "draft", profile: "reader"});
view.cleanStepRefs(state.steps);`,
			want: func(t *testing.T, wf map[string]any) {
				path(t, wf, 0)["steps"] = []any{map[string]any{"id": "draft", "type": "agent", "profile": "reader"}}
			},
		},
		{
			name: "question for a new step", edit: `
const [first] = state.steps[1].paths;
first.rules[1].asking = {question: "Who sent it?", answerer: "", kind: "text", choices: "", name: "Sender", split: true};
view.addQuestion(state.steps[1], first, first.rules[1]);
first.rules[1].value = "Ana";`,
			want: func(t *testing.T, wf map[string]any) {
				steps := wf["steps"].([]any)
				ask := map[string]any{
					"id": "agent", "type": "agent", "profile": "coordinator", "prompt": "flow.ask.prompt",
					"output": map[string]any{"fields": []any{map[string]any{"name": "sender", "type": "string", "max_bytes": 2000.0}}},
				}
				wf["steps"] = []any{steps[0], ask, steps[1], steps[2]}
				path(t, wf, 0)["rules"].([]any)[1] = map[string]any{"field": "agent.sender", "is": "contains", "value": "Ana"}
			},
		},
		{
			name: "question with a path for each choice", edit: `
const added = view.newPath();
state.steps[1].paths.splice(-1, 0, added);
added.rules[0].asking = {question: "What tone does it have?", answerer: state.steps[0].uid, kind: "choice", choices: "angry, calm, Angry", name: "", split: true};
view.addQuestion(state.steps[1], added, added.rules[0]);`,
			want: func(t *testing.T, wf map[string]any) {
				classify := step(t, wf, "classify")
				classify["prompt"] = "Read it.\n\nflow.ask.prompt"
				output := classify["output"].(map[string]any)
				output["fields"] = append(output["fields"].([]any), map[string]any{
					"name": "what-tone-does-it-have", "type": "string", "max_bytes": 2000.0, "enum": []any{"angry", "calm"},
				})
				for _, tone := range []string{"angry", "calm"} {
					route(t, wf)["paths"] = append(route(t, wf)["paths"].([]any), map[string]any{
						"name": tone, "rules": []any{map[string]any{"field": "classify.what-tone-does-it-have", "is": "equals", "value": tone}},
					})
				}
			},
		},
		{name: "rule with nothing to look at", edit: `state.steps[1].paths[0].rules[1].source = "";`, wantRefused: "flow.rule.finish_field"},
		{name: "question that is not added", edit: `state.steps[1].paths[0].rules[1].asking = {};`, wantRefused: "flow.ask.open"},
		{name: "rule with no value", edit: `state.steps[1].paths[0].rules[1].value = " ";`, wantRefused: "flow.rule.finish_value"},
		{name: "rule with a wrong number", edit: `state.steps[1].paths[0].rules[1].value = "1,000";`, wantRefused: "input.decimal"},
		{name: "rule of a deleted input", edit: `state.inputs = state.inputs.filter((field) => field.name !== "amount");`, wantRefused: "flow.rule.finish_field"},
		{
			name: "rule on an answer that may not exist", wantRefused: "flow.rule.unsure", edit: `
const [route] = state.steps.splice(1, 1);
state.steps.unshift({...view.newEditorStep("decision"), id: "first", name: "First", unknown: "", paths: [
  view.newPath({rules: [view.newRule({source: "files", is: "contains", value: "a"})], steps: [state.steps.shift()]}), view.newPath({name: "else", rules: []}),
]}, route);`,
		},
		{
			name: "review of a step that may not run", wantRefused: "workflows.step.of_sure",
			edit: `state.steps[2].of = ["draft"];`,
		},
		{name: "changes that nobody reviews", wantRefused: "review", edit: `state.steps[1].paths[0].finish = true;`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := runEditor(t, "mail", decidingFlow, tt.edit)
			if tt.wantRefused == "review" {
				if got.Published || len(got.Refused) > 0 {
					t.Errorf("publish = %v, refused %v, want the warning of the path focused", got.Published, got.Refused)
				}
				return
			}
			if tt.wantRefused != "" {
				if got.Published || !reflect.DeepEqual(got.Refused, []string{tt.wantRefused}) {
					t.Errorf("publish = %v, refused %v, want it refused with %q", got.Published, got.Refused, tt.wantRefused)
				}
				return
			}
			want := got.Before
			if tt.want != nil {
				tt.want(t, want)
			}
			if !reflect.DeepEqual(got.After, want) {
				gotJSON, _ := json.MarshalIndent(got.After, "", " ")
				wantJSON, _ := json.MarshalIndent(want, "", " ")
				t.Errorf("saved workflow\n got: %s\nwant: %s", gotJSON, wantJSON)
			}
			if !got.Published {
				t.Errorf("publish was refused: %v", got.Refused)
			}
			manifestPath := filepath.Join(t.TempDir(), "goworker.yaml")
			if err := os.WriteFile(manifestPath, got.Config, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", manifestPath).CombinedOutput(); err != nil || strings.Contains(string(out), "warning") {
				t.Errorf("config validate: %v: %s", err, out)
			}
		})
	}
}

// flowPage draws the steps of a workflow in the editor, with the texts of a language.
const flowPage = fakeWindow + `
function flowPage(config, name, lang = "en") {
  const window = makeWindow();
  const { context, $ } = window;
  let lastFocus;
  context.localStorage = { getItem: () => lang, setItem() {} };
  context.document.addEventListener = () => {};
  Object.defineProperty(context.FakeNode.prototype, "classList", { get() {
    return { add: (name) => { (this.on ??= {})[name] = true; }, remove() {}, toggle: (name, on) => { (this.on ??= {})[name] = on; } };
  } });
  Object.assign(context.FakeNode.prototype, { querySelector(name) { return byClass(name.slice(1), this)[0]; }, querySelectorAll: () => [], showModal() { this.open = true; }, close() { this.onclose?.(); } });
  Object.assign(context, { Intl, TextEncoder, currentConfig: config, workflowEditorState: null });
  load(context, ...process.argv.slice(1));
  Object.assign(context, { addHint() {}, focusFlow: (uid, ...selectors) => { lastFocus = [uid, ...selectors]; } });
  const state = context.workflowEditorState = context.buildInitialEditorState(name, null, null);
  context.renderEditorSteps();
  const all = (accept, node = $("workflow-steps-list")) => [...(accept(node) ? [node] : []), ...(node.children ?? []).flatMap((child) => all(accept, child))];
  const byClass = (name, node) => all((child) => child.className?.split(" ").includes(name), node);
  const card = (uid) => all((node) => node.dataset?.uid === uid)[0];
  const press = (text, node) => all((child) => child.tag === "button" && child.textContent === text, node)[0].onclick();
  return Object.assign(window, { state, all, byClass, card, press, lastFocus: () => lastFocus });
}
// same compares plain values of the page, which has array and object types of its own.
const same = (got, want, message) => assert.deepEqual(JSON.parse(JSON.stringify(got)), want, message);
const agent = (id, profile, more) => ({ id, type: "agent", profile, ...more });
const config = (steps) => ({
  profiles: { dev: { adapter: "fake", access: "edit" }, reader: { adapter: "fake" } },
  workflows: { mail: { projects: ["app"], inputs: { amount: { type: "decimal" }, kind: { type: "string", required: true, enum: ["Bill", "ad"] } }, steps } },
});
const answers = { output: { fields: [{ name: "tone", type: "string", max_bytes: 9 }, { name: "a.b", type: "string", max_bytes: 9 }] } };
const rules = (field, is, value) => [{ field, is, value }];
`

func TestRulesInTheFlowEditor(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const steps = [
  agent("read", "reader", answers),
  { id: "first", type: "decision", paths: [{ name: "a", rules: rules("files", "contains", "x"), steps: [agent("maybe", "reader", answers)] }] },
  { id: "route", type: "decision", paths: [
    { name: "one", rules: rules("input.kind", "equals", "BILL") }, { name: "two", rules: rules("input.amount", "less_than", "5") },
    { name: "three", rules: rules("maybe.tone", "contains", "sad") }, { name: "four", rules: rules("files", "ends_with", ".go") },
  ] },
  agent("later", "reader", answers),
];
const { state, card, byClass, all } = flowPage(config(steps), "mail");
const route = state.steps[2];
const row = (index) => {
  const [line, note] = byClass("path-rule", card(route.paths[index].uid))[0].children;
  const [field, test, holder] = line.children;
  return { field, test, holder, control: holder.children[0], note };
};
const names = (select) => select.children.map((node) => node.tag === "optgroup" ? [node.label, ...node.children.map((item) => item.textContent + (item.disabled ? " (off)" : ""))] : node.textContent);
same(names(row(0).field), [
  "What to look at", ["Data of the task", "amount", "kind"], ["Answers of earlier steps", "Tone, from read"], ["Not available here: the step doesn't always run", "Tone, from maybe (off)"],
  "Changed files", "Ask a new question…",
]);
for (const [index, tests, tag, value, note] of [
  [0, ["is"], "select", "Bill", ""],
  [1, ["is more than", "is less than", "is"], "input", "5", ""],
  [2, 8, "input", "sad", "“Tone” may not exist here, because “maybe” doesn't always run."],
  [3, 8, "input", ".go", ""],
]) {
  const { test, control, note: shown } = row(index);
  assert.deepEqual(typeof tests === "number" ? test.children.length : names(test), tests, "tests of path " + index);
  assert.deepEqual([control.tag, control.value, shown.textContent, shown.hidden], [tag, value, note, !note], "path " + index);
}
assert.equal(row(1).test.value, "less_than");

// The line for a missing value shows because the amount is optional.
const unknown = byClass("form-field", card(route.uid)).filter((field) => field.children[0].textContent === "If it can't be told");
assert.deepEqual(unknown.map(({ hidden }) => hidden), [false]);
same(names(unknown[0].children[1]), ["Wait for me", "One", "Two", "Three", "Four", "Otherwise"]);

// Another kind of field changes the controls in place, and the ones that still fit stay.
const { state: next, context, card: cards, byClass: classes } = flowPage(config(steps), "mail");
const line = (index) => classes("path-rule-line", cards(next.steps[2].paths[index].uid))[0].children;
const [field, test, holder] = line(1);
const before = holder.children[0];
context.refreshDecisions();
assert.equal(holder.children[0], before);
Object.assign(next.inputs[0], { kind: "yes-no", required: true });
context.refreshDecisions();
assert.equal(line(1)[0], field);
same(names(holder.children[0]), ["Choose a value", "yes", "no"]);
assert.equal(next.steps[2].paths[1].rules[0].value, "");
assert.deepEqual([test.value, test.disabled], ["equals", true]);
next.inputs.shift();
context.refreshDecisions();
assert.deepEqual([field.value, test.hidden, holder.hidden], ["", true, true]);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// The warning of a path without a review has one button, which puts the review where it works.
func TestReviewFixInTheFlowEditor(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const decide = (...paths) => ({ id: "route", type: "decision", paths: paths.map((path, index) => ({ name: "p" + index, rules: rules("files", "contains", "x"), ...path })) });
const outline = (steps) => steps.map((step) => step.paths ? step.paths.map((path) => outline(path.steps)) : step.type === "approval" ? "review of " + step.of : step.id);
for (const [name, steps, warnings, after] of [
  ["an agent always runs", [agent("a", "reader"), decide({ steps: [agent("b", "dev")] })],
    [["This path changes files with no review after it.", "Add Your review after the decision"]], ["a", [["b"], []], "review of a,b"]],
  ["no agent always runs", [decide({ steps: [agent("b", "dev")] })],
    [["This path changes files with no review after it.", "Add Your review to this path"]], [[["b", "review of b"], []]]],
  ["the path finishes", [agent("a", "dev"), decide({ then: "finish" }), { id: "ok", type: "approval", of: ["a"] }],
    [["This path finishes the task with changes that nobody reviewed.", "Add Your review to this path"]], ["a", [["review of a"], []], "review of a"]],
  ["changes outside the paths", [decide({}), agent("a", "dev")],
    [["A task can end with changes that nobody reviewed.", "Add Your review at the end"]], [[[], []], "a", "review of a"]],
  ["no decision", [agent("a", "dev")], [], null],
  ["reviewed", [agent("a", "dev"), decide({}), { id: "ok", type: "approval", of: ["a"] }], [], null],
]) {
  const { state, byClass } = flowPage(config(steps), "mail");
  const shown = () => byClass("review-warning").filter(({ hidden }) => !hidden);
  assert.deepEqual(shown().map(({ children: [text, button] }) => [text.textContent, button.textContent]), warnings, name);
  if (!after) continue;
  shown()[0].children[1].onclick();
  same(outline(state.steps), after, name);
  assert.equal(shown().length, 0, name);
}

// Another profile changes the warning at once.
const { state, context, byClass } = flowPage(config([decide({ steps: [agent("b", "reader")] })]), "mail");
assert.equal(byClass("review-warning").every(({ hidden }) => hidden), true);
state.steps[0].paths[0].steps[0].profile = "dev";
context.refreshDecisions();
assert.equal(byClass("review-warning").filter(({ hidden }) => !hidden).length, 1);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

func TestStepsMoveBetweenPaths(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const steps = [
  agent("read", "reader", answers),
  { id: "route", type: "decision", unknown: "big", paths: [
    { name: "big", rules: rules("read.tone", "contains", "x"), steps: [agent("draft", "reader"), agent("check", "reader", { from: ["draft"] })] },
    { name: "inner", rules: rules("files", "contains", "x"), steps: [{ id: "deep", type: "decision", paths: [{ name: "in", rules: rules("read.tone", "contains", "x"), steps: [agent("low", "reader")] }] }] },
  ] },
  { id: "ok", type: "approval", of: ["read", "draft"] },
];
const open = () => {
  const page = flowPage(config(steps), "mail");
  const [, route] = page.state.steps;
  const outline = (list) => list.map((step) => step.id + (step.paths ? "(" + step.paths.map((path) => outline(path.steps)).join(" | ") + ")" : "")).join(" ");
  return { ...page, route, outline: () => outline(page.state.steps), dialog: page.$("flow-dialog"),
    choices: () => page.all((node) => node.tag === "option", page.$("flow-dialog-body")).map((node) => node.textContent),
    choose: (index) => page.all((node) => node.tag === "select", page.$("flow-dialog-body")).forEach((select) => { select.value = String(index); select.onchange(); }),
    answer: (index) => page.$("flow-dialog-actions").children[index].onclick() };
};
const everywhere = ["Route: Big", "Route: Inner", "Route: Otherwise", "After “Route”", "Deep: In", "Deep: Otherwise", "After “Deep”", "At the end of the workflow"];
{
  const page = open();
  const [draft] = page.route.paths[0].steps;
  page.press("Move to…", page.card(draft.uid));
  assert.deepEqual(page.choices(), everywhere);
  page.choose(2);
  page.answer(0);
  assert.equal(page.outline(), "read route(check | deep(low | ) | draft) ok");
  same(page.route.paths[0].steps[0].from, [], "a step of another path has nothing to hand over");
  same(page.state.steps[2].of, ["read", "draft"]);
  same(page.lastFocus(), [draft.uid, ".step-menu > summary"]);
  assert.equal(page.$("flow-announcement").textContent, "draft is now in “Route: Otherwise”.");
}
{
  // The place is counted without the step that leaves the same list.
  const page = open();
  page.press("Move to…", page.card(page.state.steps[0].uid));
  page.choose(page.choices().indexOf("After “Route”"));
  page.answer(0);
  assert.equal(page.outline(), "route(draft check | deep(low | ) | ) read ok");
}
{
  const page = open();
  const deep = page.route.paths[1].steps[0];
  // Two decisions can hold each other, and none can hold itself.
  page.press("Move to…", page.card(deep.uid));
  assert.deepEqual(page.choices(), ["Route: Big", "Route: Otherwise", "After “Route”", "At the end of the workflow"]);
  page.choose(3);
  page.answer(0);
  assert.equal(page.outline(), "read route(draft check |  | ) ok deep(low | )");
  page.press("Move to…", page.card(page.route.uid));
  assert.deepEqual(page.choices(), ["Deep: In", "Deep: Otherwise", "At the end of the workflow"]);
}
{
  const page = open();
  page.press("Duplicate to…", page.card(page.route.uid));
  assert.deepEqual(page.choices(), ["Right after it", "At the end of the workflow"]);
  page.answer(0);
  assert.equal(page.outline(), "read route(draft check | deep(low | ) | ) route-2(draft-2 check-2 | deep-2(low-2 | ) | ) ok");
  const copy = page.state.steps[2];
  same(copy.paths[0].steps[1].from, ["draft-2"]);
  assert.equal(copy.unknown, copy.paths[0].uid);
  assert.equal(copy.paths[0].rules[0].source, page.state.steps[0].outputFields[0].uid);
  copy.paths[0].rules[0].value = "other";
  assert.equal(page.route.paths[0].rules[0].value, "x");
}
{
  // What a copy reads inside itself is its own, and a decision that holds another one fits only at
  // the top.
  const inner = { id: "second", type: "decision", paths: [{ name: "p", rules: rules("first.tone", "contains", "x") }] };
  const outer = { id: "outer", type: "decision", paths: [{ name: "p", rules: rules("files", "contains", "x"), steps: [agent("first", "reader", answers), inner] }] };
  const other = { id: "other", type: "decision", paths: [{ name: "p", rules: rules("files", "contains", "x") }] };
  const { state, card, press, all, $, context } = flowPage(config([outer, other]), "mail");
  const places = () => all((node) => node.tag === "option", $("flow-dialog-body")).map((node) => node.textContent);
  press("Move to…", card(state.steps[0].uid));
  assert.deepEqual(places(), ["At the end of the workflow"]);
  $("flow-dialog-actions").children[1].onclick();
  // With room for more levels, it would still not fit inside what it holds.
  context.GoWorkerLogic = { ...context.GoWorkerLogic, maxDecisionDepth: 4 };
  context.renderEditorSteps();
  press("Move to…", card(state.steps[0].uid));
  assert.deepEqual(places(), ["Other: P", "Other: Otherwise", "At the end of the workflow"]);
  $("flow-dialog-actions").children[1].onclick();
  press("Duplicate to…", card(state.steps[0].uid));
  $("flow-dialog-actions").children[0].onclick();
  const [first, second] = state.steps[1].paths[0].steps;
  assert.equal(first.id, "first-2");
  assert.equal(second.paths[0].rules[0].source, first.outputFields[0].uid);
  assert.notEqual(first.outputFields[0].uid, state.steps[0].paths[0].steps[0].outputFields[0].uid);
}
for (const [name, index, want] of [
  ["kept", 0, "read route(deep(low | ) | ) draft check ok"],
  ["deleted", 1, "read route(deep(low | ) | ) ok"],
  ["cancelled", 2, "read route(draft check | deep(low | ) | ) ok"],
]) {
  const page = open();
  page.press("Delete path", page.card(page.route.paths[0].uid));
  assert.equal(page.$("flow-dialog-body").children[0].textContent, "It has 2 steps. What should happen to them?");
  page.answer(index);
  assert.equal(page.outline(), want, name);
  assert.equal(page.route.unknown === "", index < 2, name);
  // Whoever changes their mind goes back to the menu.
  assert.deepEqual(page.focused.map((node) => node.tag), index < 2 ? [] : ["summary"], name);
}
for (const [name, index, want] of [
  ["kept", 0, "read draft check deep(low | ) ok"], ["deleted", 1, "read ok"], ["cancelled", 2, "read route(draft check | deep(low | ) | ) ok"],
]) {
  const page = open();
  page.press("Remove", page.card(page.route.uid));
  page.answer(index);
  assert.equal(page.outline(), want, name);
}
{
  // A path without steps goes at once, and the last one with rules stays.
  const page = open();
  page.route.paths[0].steps = [];
  page.press("Delete path", page.card(page.route.paths[0].uid));
  assert.equal(page.outline(), "read route(deep(low | ) | ) ok");
  assert.equal(page.dialog.open, undefined);
  assert.equal(page.all((node) => node.textContent === "Delete path", page.card(page.route.uid)).length, 0);
}
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// A person asks a question, folds a path and closes a menu without losing what they wrote.
func TestFormsInTheFlowEditor(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const steps = [
  agent("read", "reader"), agent("sort", "reader", answers), agent("write", "dev"),
  { id: "route", type: "decision", paths: Array.from({ length: 8 }, (_, index) => ({ name: "p" + index, rules: rules("files", "contains", "x") })) },
  { id: "ok", type: "approval", of: ["read"] },
];
const { state, context, card, byClass, all, press } = flowPage(config(steps), "mail");
const decision = () => state.steps.find((step) => step.id === "route");
const [path] = decision().paths;
const line = () => byClass("path-rule-line", card(path.uid))[0].children;
const [field] = line();
field.value = "ask";
field.onchange();
const [rule] = path.rules;
assert.equal(rule.asking.answerer, state.steps[1].uid, "a step that gives answers already takes one more");
const form = () => byClass("flow-ask", card(path.uid))[0];
const problem = () => byClass("field-error", form())[0].textContent;
const fill = (name, value) => {
  const input = byClass(name, form())[0];
  input.value = value;
  input.oninput();
};
const add = () => press("Add question", form());
const cost = () => byClass("path-rule-note", form())[0].textContent;
const who = all((node) => node.tag === "select", form())[0];
for (const [answerer, want] of [
  [state.steps[1].uid, ""], [state.steps[0].uid, "“read” will hand over this answer instead of its report."],
  ["", "This adds an agent step before the decision, which uses tokens in every task."],
]) {
  who.value = answerer;
  who.onchange();
  assert.equal(cost(), want);
}
add();
assert.equal(problem(), "Write the question.");
fill("ask-question", "What is it?");
fill("ask-choices", "a, A");
add();
assert.equal(problem(), "Write at least two choices, separated by commas.");
fill("ask-choices", "a, b, c, d");
add();
assert.equal(problem(), "A decision has at most 10 paths besides the last one.");
assert.equal(state.steps.length, 5, "nothing changes until the question is right");
fill("ask-choices", "a, b, c");
add();
assert.deepEqual(state.steps.map((step) => step.id + ":" + step.profile), ["read:reader", "sort:reader", "write:dev", "agent:reader", "route:", "ok:"]);
assert.equal(decision().paths.length, 11);
assert.equal(decision().paths.some((other) => other.rules.some((some) => some.asking)), false);
assert.equal(all((node) => node.textContent === "+ Path", card(decision().uid))[0].hidden, true);

// What is wrong inside a folded path opens it.
path.folded = true;
context.unfoldPaths([{ step: decision(), path }]);
assert.equal(path.folded, false);
const list = context.$("workflow-steps-list");
list.querySelector = () => ({ querySelector: () => null });
const inside = agent("in", "reader");
for (const [name, show] of [
  ["a path", () => context.showPathError({ step: decision(), branches: [] }, path, "wrong", "select")],
  ["a step in it", () => context.showStepCardError({ step: inside, branches: [{ step: decision(), path }] }, "prompt", "wrong")],
]) {
  path.folded = true;
  show();
  assert.equal(path.folded, false, name);
}
assert.equal(byClass("path-toggle", card(path.uid))[0].attributes["aria-expanded"], "true");
byClass("path-toggle", card(path.uid))[0].onclick();
assert.deepEqual([path.folded, byClass("decision-path-body", card(path.uid))[0].hidden], [true, true]);

// A long workflow opens with the paths that have steps folded, and its card counts every step.
const long = Array.from({ length: 8 }, (_, index) => agent("s" + index, "reader"));
const folded = (more) => flowPage(config([...more, { id: "route", type: "decision", paths: [{ name: "a", rules: rules("files", "contains", "x"), steps: [agent("in", "reader")] }] }]), "mail");
same(folded(long).state.steps.at(-1).paths.map((some) => some.folded), [true, false]);
same(folded(long.slice(2)).state.steps.at(-1).paths.map((some) => some.folded), [false, false]);
const home = folded(long);
const cards = [];
Object.assign(home.$("workflows-grid"), { querySelectorAll: () => [], insertBefore: (node) => cards.push(node) });
Object.assign(home.context, { workflowsConfigLoaded: true, daemonLive: () => true, cardTriggersNode: () => home.context.document.createElement("div") });
home.context.renderWorkflows();
const words = home.all((node) => /^(badge tone-neutral|flow-tag)/.test(node.className), cards[0]).map((node) => node.textContent);
assert.deepEqual(words, ["A", "Otherwise"], "the card draws both paths");

// Escape closes a menu and not the editor.
const [menu] = byClass("card-menu", card(path.uid));
menu.firstChild = menu.children[0];
const key = (name) => {
  let prevented = false;
  menu.onkeydown({ key: name, preventDefault: () => { prevented = true; }, stopPropagation: () => {} });
  return prevented;
};
assert.equal(key("Escape"), false, "a closed menu leaves Escape to the editor");
menu.open = true;
assert.equal(key("a"), false);
assert.equal(key("Escape"), true);
assert.equal(menu.open, false);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// Trying a decision sends its rules with the values as a person wrote them, and lights the path up.
func TestTryADecision(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const steps = [agent("read", "reader", answers), { id: "route", type: "decision", unknown: "two", paths: [
  { name: "one", label: "Big one", rules: [{ field: "input.amount", is: "greater_than", value: "1000" }, { field: "files", is: "contains", value: "x" }], steps: [agent("a", "reader")] },
  { name: "two", rules: rules("input.kind", "equals", "ad") },
] }];
const { state, context, card, byClass, press, all } = flowPage(config(steps), "mail");
class RequestError extends Error {}
const sent = [];
let answer = {};
Object.assign(context, {
  RequestError, errorText: () => "The daemon is not there.",
  post: (body) => body,
  request: async (url, body) => {
    sent.push([url, body]);
    if (answer instanceof Error) throw answer;
    return typeof answer === "function" ? answer() : answer;
  },
});
const route = state.steps[1];
const [amount] = state.inputs;
const panel = byClass("decision-try", card(route.uid))[0];
const fields = () => byClass("try-fields", panel)[0].children;
const fill = (index, value) => {
  const control = fields()[index].children[1];
  control.value = value;
  control.oninput();
};
const result = () => byClass("try-result", panel)[0].textContent;
const lit = () => route.paths.map((path) => [card(path.uid).on?.["is-taken"] === true, !byClass("path-taken", card(path.uid))[0].hidden]);
const run = async () => {
  press("See the path", panel);
  await new Promise(setImmediate);
};
(async () => {
  assert.deepEqual(fields().map((field) => field.children[0].textContent), ["amount", "kind", "Changed files"]);
  const decision = '"decision":{"id":"route","type":"decision","unknown":"two","paths":[' +
    '{"name":"one","label":"Big one","rules":[{"field":"input.amount","is":"greater_than","value":"1000"},{"field":"files","is":"contains","value":"x"}]},' +
    '{"name":"two","rules":[{"field":"input.kind","is":"equals","value":"ad"}]}]}';
  for (const [name, values, want] of [
    ["empty", ["", "", ""], '"values":{"files":[]}'],
    ["every kind", ["12345678901234567890,10", "Bill", " x/a.go, b.md ,"], '"values":{"input.amount":12345678901234567890.10,"files":["x/a.go","b.md"],"input.kind":"Bill"}'],
  ]) {
    values.forEach((value, index) => fill(index, value));
    answer = { path: "one", label: "Big one", by: "rules", readings: [{ path: "one", field: "input.amount", is: "greater_than", value: "1000", got: "2000", met: "yes" }] };
    await run();
    assert.deepEqual(sent.splice(0), [["./decisions/try", "{" + decision + "," + want + "}"]], name);
  }
  assert.equal(result(), "Big one, because amount 2,000 is more than 1,000.");
  same(lit(), [[true, true], [false, false], [false, false]]);

  answer = { path: "else", by: "rules" };
  await run();
  same(lit(), [[false, false], [false, false], [true, true]]);
  panel.oninput();
  same([result(), lit().flat().some(Boolean)], ["", false], "other values have no answer yet");

  answer = { path: "", by: "rules", missing: ["input.amount", "input.kind"] };
  await run();
  assert.equal(result(), "The task would wait for you to choose, because amount and kind are missing.");
  answer = () => {
    fill(0, "5");
    return { path: "one", by: "rules" };
  };
  context.refreshDecisions();
  await run();
  assert.equal(result(), "", "an answer about other values does not show");
  answer = new RequestError();
  await run();
  assert.equal(result(), "The daemon is not there.");
  assert.equal(all((node) => node.textContent === "See the path", panel)[0].disabled, false);

  // What the window can see is wrong does not go to the daemon.
  sent.length = 0;
  fill(0, "many");
  await run();
  assert.match(result(), /Enter a number/);
  Object.assign(context, { showPathError: () => { sent.push("rule"); } });
  route.paths[0].rules[0].value = "";
  await run();
  assert.deepEqual(sent, ["rule"]);
  assert.equal(route.trying.values[amount.uid], "many");
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// An error that the daemon finds shows next to what it names, inside the paths that hold it.
func TestDaemonErrorsInsidePaths(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const steps = [{ id: "route", type: "decision", paths: [{ name: "big", rules: rules("files", "contains", "x"), steps: [agent("a", "reader"), agent("b", "reader")] }], else: { steps: [
  { id: "inner", type: "decision", paths: [{ name: "in", rules: rules("files", "contains", "x"), steps: [agent("c", "reader")] }] },
] } }];
const { state, context, $ } = flowPage(config(steps), "mail");
class RequestError extends Error {
  constructor(payload) { super(); this.payload = payload; }
}
context.RequestError = RequestError;
const shown = [];
Object.assign(context, {
  showPathError: ({ step, branches }, path, message) => shown.push([...branches.map((branch) => branch.path.name), step.id, "path " + path.name, message].join(" / ")),
  showStepCardError: ({ step, branches }, field, message) => shown.push([...branches.map((branch) => branch.path.name), step.id, field, message].join(" / ")),
});
for (const [path, want] of [
  ["steps[0].paths[0].steps[1].prompt", "big / b / prompt / wrong"],
  ["steps[0].else.steps[0].paths[0].steps[0].profile", "else / in / c / profile / wrong"],
  ["steps[0].else.steps[0].paths[0].rules[0].value", "else / inner / path in / wrong"],
  ["steps[0].else.then", "route / path else / wrong"],
  ["steps[0].unknown", "route / card / wrong"],
]) {
  context.handleWorkflowSaveError(new RequestError({ code: "CONFIG_INVALID", path: "workflows.mail." + path, message: "wrong" }), "mail");
  assert.deepEqual(shown.splice(0), [want], path);
}
context.handleWorkflowSaveError(new RequestError({ code: "CONFIG_INVALID", path: "workflows.mail.steps[0].unknown", message: "2 configuration errors:\n\tREQUIRED at workflows.mail.steps[0].unknown: say it\n\tREQUIRED at team.b: name it" }), "mail");
assert.deepEqual(shown.splice(0), ["route / card / say it"], "the field already says where");
// A step that is not there any more leaves the message at the top.
context.handleWorkflowSaveError(new RequestError({ code: "CONFIG_INVALID", path: "workflows.mail.steps[0].paths[0].steps[9]", message: "wrong" }), "mail");
assert.deepEqual(shown, []);
assert.match($("workflow-drawer-error").textContent, /wrong/);
assert.equal(state.steps.length, 1);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// The picker of who does a step works with the keyboard as a list of the system, and what it sets
// is what the step says.
func TestMemberPicker(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const team = { ana: { role: "Builder" }, "o:scar": { role: "Reviewer" }, zoe: { role: "Builder" } };
const profiles = { ana: { adapter: "codex", access: "edit" }, "o:scar": { adapter: "fake" }, zoe: { adapter: "fake" } };
const { state, context, byClass, card } = flowPage({ ...config([agent("one", "ana")]), team, profiles }, "mail");
const [step] = state.steps;
Object.assign(context.FakeNode.prototype, { scrollIntoView() {}, dispatchEvent(event) { this.listeners[event.type]?.(event); } });
context.Event = Event;
const list = () => byClass("picker-list", card(step.uid))[0];
const button = () => byClass("member-picker", card(step.uid))[0];
const names = () => byClass("picker-row", list()).map((row) => byClass("picker-name", row)[0].textContent);
assert.deepEqual(names(), ["Any free Builder", "Any free Reviewer", "ana", "o:scar", "zoe"]);
assert.match(byClass("picker-detail", button())[0].textContent, /Codex · Edit files/);
let time = 0;
const press = (key, more) => {
  let prevented = false;
  time += 100;
  button().onkeydown({ key, timeStamp: time, preventDefault: () => { prevented = true; }, ...more });
  return prevented;
};
const at = () => names()[Number(button().attributes["aria-activedescendant"].split("-").at(-1))];
assert.equal(press("Escape"), false, "a closed list leaves Escape to the editor");
assert.equal(press("a"), false);
assert.equal(press("ArrowDown"), true);
assert.deepEqual([list().hidden, at()], [false, "ana"], "it opens on the one in use");
press("End");
assert.equal(at(), "zoe");
press("ArrowDown");
assert.equal(at(), "Any free Builder", "after the last comes the first");
press("o");
assert.equal(at(), "o:scar");
assert.equal(press("k", { metaKey: true }), false, "a shortcut is not a letter");
assert.equal(press("Escape"), true, "Escape closes the list and not the editor");
assert.deepEqual([list().hidden, step.profile], [true, "ana"]);
press("ArrowUp");
press("o");
press("Enter");
assert.deepEqual([step.profile, step.role, list().hidden], ["o:scar", "", true]);
press("ArrowDown");
press("Home");
press(" ");
assert.deepEqual([step.profile, step.role], ["", "Builder"]);
assert.match(button().attributes["aria-label"], /^Who does it, Any free Builder, 2 members/);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// A step that was removed can come back with all it had, until something else changes.
func TestUndoARemovedStep(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const steps = [agent("read", "reader", answers), agent("write", "dev", { from: ["read"] }), { id: "ok", type: "approval", of: ["read"] }];
const open = () => {
  const window = flowPage(config(steps), "mail");
  window.$("workflow-undo").hidden = true;
  const text = () => JSON.stringify(window.context.editorStateToEditPayload(window.context.workflowEditorState, true));
  const remove = (index) => window.press("Remove", window.card(window.context.workflowEditorState.steps[index].uid));
  return { ...window, text, remove, undo: window.$("workflow-undo") };
};
const page = open();
const before = page.text();
page.remove(0);
assert.equal(page.undo.hidden, false);
assert.equal(page.undo.children[0].textContent, "read removed.");
assert.notEqual(page.text(), before);
assert.deepEqual([...page.context.workflowEditorState.steps[0].from], [], "nobody names a step that is gone");
page.undo.children[1].onclick();
assert.equal(page.text(), before, "it comes back in its place, and the others name it again");
assert.equal(page.undo.hidden, true);

const later = open();
later.remove(1);
later.context.workflowEditorState.steps[0].prompt = "New words.";
later.context.syncUndo();
assert.equal(later.undo.hidden, true, "undo would lose the new words");
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// A step only asks what makes sense where it is.
func TestStepAsksOnlyWhatFits(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const check = { id: "test", type: "check" };
for (const [name, steps, index, receives, fixes] of [
  ["the first step", [agent("a", "dev")], 0, false, false],
  ["before a check", [agent("a", "dev"), check], 0, false, true],
  ["after another", [agent("a", "dev"), agent("b", "dev"), check], 1, true, true],
  ["far from the check", [agent("a", "dev"), agent("b", "dev"), check], 0, false, false],
  ["a number that no longer fits still shows", [agent("a", "dev", { max_fix_attempts: 3 }), agent("b", "dev")], 0, false, true],
]) {
  const { state, card, byClass, press } = flowPage(config(steps), "mail");
  const at = () => card(state.steps[index].uid);
  assert.deepEqual([byClass("step-from-group", at()).length > 0, byClass("step-fix-group", at()).length > 0], [receives, fixes], name);
}
// With Option and an arrow a step moves in its list, and stops at the ends.
const { state, card, byClass } = flowPage(config([agent("a", "dev"), agent("b", "dev")]), "mail");
const move = (key, altKey = true) => byClass("step-card-header", card(state.steps.find(({ id }) => id === "a").uid))[0]
  .onkeydown({ key, altKey, target: { closest: () => null }, preventDefault() {} });
const order = () => state.steps.map(({ id }) => id).join("");
move("ArrowDown", false);
assert.equal(order(), "ab");
for (const [key, want] of [["ArrowDown", "ba"], ["ArrowDown", "ba"], ["ArrowUp", "ab"], ["ArrowUp", "ab"]]) {
  move(key);
  assert.equal(order(), want, key);
}
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// A path says its rules in its heading. A rule that reads what an agent may leave out says so, and
// one click makes the agent always hand it over.
func TestPathReadsAsASentence(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const open = (required) => flowPage(config([
  agent("read", "reader", { output: { fields: [{ name: "total", type: "decimal", required }] } }),
  { id: "route", type: "decision", paths: [{ name: "big", match: "any", rules: [...rules("read.total", "greater_than", "1000"), ...rules("files", "contains", "docs/")] }] },
]), "mail");
const page = open(false);
const [, route] = page.state.steps;
const [big, other] = route.paths;
const when = (path) => page.byClass("path-when", page.card(path.uid))[0].textContent;
assert.match(when(big), /^ · when .*Total is more than 1000/);
assert.match(when(big), / or /, "any of the rules is enough");
assert.equal(when(other), "");
big.rules.find(({ value }) => value === "1000").value = "";
page.card(big.uid).children[1].oninput();
assert.equal(when(big), "", "an unfinished rule says nothing");

const link = () => page.all((node) => node.textContent === "Always ask for it", page.card(big.uid)).filter((node) => !node.hidden);
assert.equal(link().length, 1);
link()[0].onclick();
assert.equal(page.state.steps[0].outputFields[0].required, true);
assert.equal(link().length, 0);

// There is nothing to publish until something changes.
page.context.syncPublish();
assert.equal(page.$("workflow-drawer-publish").disabled, false);
page.state.saved = page.context.draftText();
page.context.syncPublish();
assert.equal(page.$("workflow-drawer-publish").disabled, true);
assert.equal(page.$("workflow-drawer-state").textContent, "No changes yet");
page.state.isNew = true;
page.context.syncPublish();
assert.equal(page.$("workflow-drawer-publish").disabled, false, "a new flow can always be published");
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}
