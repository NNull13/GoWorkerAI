package main

import (
	"strconv"
	"testing"
)

// sendPage opens the flow editor on a team with a workflow that divides the work, and publishes with the real program.
const sendPage = flowPage + `
const { execFileSync } = require("node:child_process");
const path = require("node:path"), os = require("node:os");
const text = (max_bytes, more) => ({ type: "string", max_bytes, ...more });
const list = (more) => ({ name: "tasks", type: "list", required: true, max_items: 20, fields: [{ name: "title", ...text(200, { required: true }) }, { name: "task", ...text(8000, { required: true }) }, { name: "size", type: "integer" }], ...more });
const small = { projects: ["app", "docs"], inputs: { summary: text(200), task: text(8000, { required: true }), size: { type: "integer" }, mode: text(10, { enum: ["fast", "slow"] }), dry: { type: "boolean" } }, steps: [agent("work", "reader")] };
const base = (steps, inputs = { task: text(8000, { required: true }) }) => ({
  apiVersion: "goworker/v1",
  projects: { app: { root: os.tmpdir() }, docs: { root: os.tmpdir() } },
  profiles: { dev: { adapter: "fake", access: "edit" }, reader: { adapter: "fake", access: "read_only" } },
  workflows: { implement: small, plan: { projects: ["app"], inputs, steps } },
});
// daemonAnswers gives why the daemon refuses a configuration, and what it warns of in the one that it takes.
const daemonAnswers = (config) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "send-step-"));
  try {
    fs.writeFileSync(path.join(dir, "goworker.json"), JSON.stringify(config));
    const { warnings = [] } = JSON.parse(execFileSync(binary, ["config", "validate", path.join(dir, "goworker.json")], { stdio: "pipe" }));
    return { refused: "", warnings };
  } catch (error) { return { refused: String(error.stderr) + String(error.stdout), warnings: [] }; } finally { fs.rmSync(dir, { recursive: true }); }
};
const daemonSays = (config) => daemonAnswers(config).refused;
const saved = (page) => page.context.GoWorkerLogic.applyWorkflowEdit(page.context.currentConfig, page.context.editorStateToEditPayload(page.state));
const reads = (page, uid) => page.all((node) => ["select", "input"].includes(node.tag), page.card(uid));
const select = (page, uid, name) => page.byClass(name, page.card(uid))[0];
const choose = (node, value) => { node.value = value; node.onchange(); };
const names = (node) => node.children.flatMap((one) => one.tag === "optgroup" ? one.children.map((item) => one.attributes.label + ": " + item.textContent) : one.textContent + (one.disabled ? " (off)" : ""));
`

var sendFiles = []string{"logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/connections.js", "app/views/tools.js", "app/views/tool_editor.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js"}

func runSendPage(t *testing.T, script string) {
	t.Helper()
	runNode(t, "const binary = "+strconv.Quote(buildGoworker(t))+";"+sendPage+script, sendFiles...)
}

// Opening and saving a workflow that a person wrote by hand changes nothing, whatever its steps say.
func TestSendStepKeepsWhatWasWritten(t *testing.T) {
	t.Parallel()
	runSendPage(t, `
const split = agent("split", "reader", { prompt: "Split it", output: { max_bytes: 65536, fields: [list(), { name: "note", ...text(300, { required: true }) }] } });
const send = (more) => ({ id: "send", type: "workflow", workflow: "implement", ...more });
const each = { for_each: "split.tasks", with: { task: { from: "item.task" }, summary: { from: "item.title" } } };
for (const [name, steps] of Object.entries({
  "every option": [split, send({ ...each, project: "docs", wait: true, on_failure: "stop" })],
  "defaults left out": [split, send(each)],
  "goes on after a failure": [split, send({ ...each, on_failure: "continue" }), { id: "route", type: "decision", paths: [{ name: "bad", rules: rules("send.ok", "equals", "false"), steps: [agent("tell", "reader", { from: ["send"] })] }] }],
  "does not wait": [split, send({ ...each, wait: false })],
  "one task, by name": [send()],
  "one task, with the same name written": [send({ with: { task: { from: "input.task" } } })],
  "fixed values": [send({ with: { size: { value: 3 }, mode: { value: "slow" }, dry: { value: false }, summary: { value: "" } } })],
  "answers of a step": [split, send({ with: { task: { from: "split" }, summary: { from: "split.note" } } })],
  "one after another": [send(), send({ id: "again", with: { size: { from: "send.total" }, dry: { from: "send.ok" }, task: { from: "send.result" }, summary: { from: "task.id" } } })],
  "reviewed": [send(), { id: "review", type: "approval", of: ["send"] }],
  "part of an item with a choice": [agent("split", "reader", { output: { fields: [list({ max_items: 50, fields: [{ name: "task", ...text(80, { required: true }) }, { name: "mode", ...text(10, { enum: ["fast", "slow"] }) }, { name: "sure", type: "boolean" }, { name: "cost", type: "decimal" }] })] } }), send({ for_each: "split.tasks", with: { task: { from: "item.task" }, mode: { from: "item.mode" }, dry: { from: "item.sure" } } })],
  "inside a path": [split, { id: "route", type: "decision", paths: [{ name: "go", rules: rules("split.note", "contains", "x"), steps: [send(each)] }], else: { then: "finish" } }],
})) {
  const config = base(steps);
  assert.equal(daemonSays(config), "", name);
  const page = flowPage(config, "plan");
  assert.equal(vm.runInContext("validateWorkflowFormBeforePublish()", page.context), true, name);
  same(saved(page), config, name);
}
`)
}

func TestSendStep(t *testing.T) {
	t.Parallel()
	runSendPage(t, `
// From nothing: a new step asks an agent for a list, and what has the same name goes by itself.
const team = base([agent("read", "dev")]);
team.profiles.boss = { adapter: "fake", access: "read_only", tools: ["task.submit"] };
team.tools = [{ name: "task.submit", kind: "hub", workflows: ["implement"], max_children: 3 }];
team.workflows.implement = { ...small, steps: [...small.steps, { id: "review", type: "approval", of: ["work"] }] };
let page = flowPage(team, "plan");
const { context } = page;
context.addStep("workflow", page.state.steps);
let step = page.state.steps[1];
same(context.stepSentence(step).slice(0, 2), ["Send to a workflow", "Choose the workflow that gets the work."]);
same(context.sendStepProblem(step), { field: "target", text: "Choose the workflow that gets the work." });
choose(select(page, step.uid, "send-step-target"), "implement");
same(page.lastFocus(), [step.uid, ".send-step-target"]);
same(saved(page).workflows.plan.steps[1], { id: "send", type: "workflow", workflow: "implement" }, "the task goes by itself");
assert.equal(daemonSays(saved(page)), "");
same(names(select(page, step.uid, "send-step-list")), ["One task"]);
page.press("Ask an agent for a list", page.card(step.uid));
const [, split] = page.state.steps;
assert.equal(page.state.steps[2], step);
assert.equal(split.profile, "reader", "neither who edits nor who launches tasks");
same(names(select(page, step.uid, "send-step-list")), ["One task", "One task for each of “tasks”, from Split"]);
same(saved(page).workflows.plan.steps[2], { id: "send", type: "workflow", workflow: "implement", for_each: "split.tasks", with: { task: { from: "item.task" } } });
assert.equal(saved(page).workflows.plan.steps[1].output.max_bytes, 65536);
assert.equal(daemonSays(saved(page)), "");
same(context.stepSentence(step), ["To Implement", "One for each of “tasks”"]);
step.wait = false;
same(context.stepSentence(step), ["To Implement", "One for each of “tasks” · Go on without waiting"]);
step.wait = true;

// The name of the target shows whole in its card, on more lines when it is long.
const drawn = (target) => {
  step.target = target;
  context.renderEditorMap();
  const [words] = page.all((node) => node.className === "graph-words" && node.children[0].textContent.startsWith("To "), page.$("workflow-map"));
  return [words.children[0].textContent, Boolean(words.on?.["is-long"]), Boolean(words.children[1].hidden)];
};
same(drawn("fix"), ["To Fix", false, false]);
same(drawn("review-from-several"), ["To Review from several", true, false]);
same(drawn("review-from-several-angles-and-then-more"), ["To Review from several angles and then more", true, true]);
step.target = "implement";

// The order of what an input can receive: the item, the task, and the answers. A list goes nowhere.
const summary = () => page.all((node) => node.attributes?.id === "tool-step-" + step.uid + "-summary")[0];
same(names(summary()), ["Nothing", "Each item of the list: title", "Each item of the list: task", "Data of the task: task", "Data of the task: Number of the task", "Data of the task: Project", "Answers of earlier steps: The answer of Read", "Write it…"]);
choose(summary(), "item:" + split.outputFields[0].fields[0].uid);

// Everything follows a new name: the list, its parts and the data of the task.
split.outputFields[0].name = "parts";
split.outputFields[0].fields[0].name = "short";
same(saved(page).workflows.plan.steps[2].with, { summary: { from: "item.short" }, task: { from: "item.task" } });
assert.equal(saved(page).workflows.plan.steps[2].for_each, "split.parts");

// A copy reads the same list, and changes on its own.
const [copy] = context.copySteps([step], new Set(context.allStepIds()), new Map());
copy.with.summary.source = "task.id";
assert.notEqual(step.with.summary.source, "task.id");
const both = context.copySteps([split, step], new Set(context.allStepIds()), new Map());
assert.equal(both[1].forEach, both[0].outputFields[0].uid);
assert.equal(both[1].with.task.source, "item:" + both[0].outputFields[0].fields[1].uid);

// Without waiting there is no failure to handle and less comes back.
assert.equal(split.outputFields[0].name, "parts");
same(step.outputFields.map(({ name }) => name), ["total", "succeeded", "failed", "ok"]);
choose(select(page, step.uid, "send-step-wait"), "go");
same(step.outputFields.map(({ name }) => name), ["total"]);
assert.equal(select(page, step.uid, "send-step-fails"), undefined);
assert.equal(saved(page).workflows.plan.steps[2].wait, false);
assert.equal(daemonSays(saved(page)), "");
choose(select(page, step.uid, "send-step-wait"), "wait");
choose(select(page, step.uid, "send-step-fails"), "continue");
same([saved(page).workflows.plan.steps[2].wait, saved(page).workflows.plan.steps[2].on_failure], [null, "continue"]);

// Without its list the step says so, and one task gets what one task can.
split.outputFields = [];
same(context.sendStepProblem(step).field, "list");
context.renderEditorSteps();
choose(select(page, step.uid, "send-step-list"), "");
same(saved(page).workflows.plan.steps[2], { id: "send", type: "workflow", workflow: "implement", on_failure: "continue" });

// An input that nothing fills says which one it is.
page = flowPage(base([{ id: "send", type: "workflow", workflow: "implement" }]), "plan");
[step] = page.state.steps;
page.state.inputs[0].name = "goal";
same(saved(page).workflows.plan.steps[0].with, { task: { from: "input.goal" } }, "what went by itself follows its new name");
assert.equal(daemonSays(saved(page)), "");
page.state.inputs = [];
same(page.context.sendStepProblem(step), { field: "input", input: "task", text: "Say what task receives." });
page.context.showSendProblem({ step, branches: [] }, page.context.sendStepProblem(step));
assert.equal(page.$("step-input-error-" + step.uid + "-task").textContent, "Say what task receives.");
assert.equal(page.focused.at(-1), page.$("tool-step-" + step.uid + "-task"));
`)
}

// A workflow that cannot get the work can be seen but not chosen, for the reason that the daemon has.
func TestSendStepRefusesWhatTheDaemonRefuses(t *testing.T) {
	t.Parallel()
	runSendPage(t, `
const to = (workflow, id = "send") => ({ id, type: "workflow", workflow, with: { task: { value: "x" } } });
const flow = (steps, projects = ["app"]) => ({ projects, inputs: { task: text(80) }, steps });
const start = () => {
  const config = base([agent("work", "reader")]);
  Object.assign(config.workflows, { docs: flow([agent("work", "reader")], ["docs"]), back: flow([to("plan")]), one: flow([to("implement")]), two: flow([to("one")]), three: flow([to("two")]) });
  return config;
};
// back already sends work to plan, so the line that goes through two is as long as the one through three.
const deep = "more than 3 workflows would send work one after another";
const want = { two: deep, three: deep, back: "its work comes back to this workflow", docs: "it does not run in the project app" };
const page = flowPage(start(), "plan");
assert.equal(daemonSays(page.context.currentConfig), "");
page.context.addStep("workflow", page.state.steps);
const step = page.state.steps[1];
const target = select(page, step.uid, "send-step-target");
for (const item of target.children.slice(1)) {
  const next = start();
  next.workflows.plan.steps.push(to(item.value));
  assert.equal(Boolean(item.disabled), Boolean(daemonSays(next)), item.value + ": " + daemonSays(next));
  assert.equal(item.textContent, want[item.value] ? item.value + ": " + want[item.value] : item.value);
}
same(target.children.map(({ value }) => value), ["", "back", "docs", "implement", "one", "three", "two"]);

// In another project the work can go there.
choose(select(page, step.uid, "send-step-project"), "docs");
same(select(page, step.uid, "send-step-target").children.filter(({ disabled }) => !disabled).map(({ value }) => value), ["", "docs", "implement"]);

// What an agent can launch sends no work, and neither does who launches the workflow that sends it.
const granted = start();
granted.tools = [{ name: "task.submit", kind: "hub", workflows: ["plan"], max_children: 3 }];
const { state, context } = flowPage(granted, "plan");
context.addStep("workflow", state.steps);
state.steps[1].target = "implement";
assert.match(context.sendStepProblem(state.steps[1]).text, /an agent of the team can launch this workflow/);
`)
}

// The answers of an agent can be a list: how many items it has and what each one holds.
func TestListAnswers(t *testing.T) {
	t.Parallel()
	runSendPage(t, `
const page = flowPage(base([agent("split", "reader")]), "plan");
const { context, state } = page;
const [split] = state.steps;
page.press("+ Add an answer", page.card(split.uid));
const [answer] = split.outputFields;
answer.name = "tasks";
const card = () => page.card(split.uid);
const type = page.byClass("field-type-select", card())[0];
type.value = "list";
type.listeners.change();
same([answer.max_items, answer.fields.length], ["20", 1]);
const problem = () => { const found = context.answersProblem(split.outputFields); return found && [found.row, found.field, found.text]; };
same(problem(), [answer.fields[0].uid, "name", "Enter a name for every answer."]);
answer.fields[0].name = "task";
assert.equal(problem(), null);
page.press("+ Add a part", card());
answer.fields[1].name = "task";
same(problem(), [answer.fields[1].uid, "name", 'Answer "task" is listed more than once.']);
answer.fields[1].name = "size";
answer.fields[1].kind = "number";
const parts = page.byClass("field-type-select", card());
assert.equal(parts[0].children.some(({ value }) => value === "list"), true);
assert.equal(parts[1].children.some(({ value }) => value === "list"), false, "a list has no lists inside");
for (const [most, wrong] of [["", true], ["0", true], ["51", true], ["1.5", true], ["1", false], ["50", false]]) {
  answer.max_items = most;
  assert.equal(problem()?.[1] === "max_items", wrong, most);
}
const { output } = saved(page).workflows.plan.steps[0];
same(output, { fields: [{ name: "tasks", type: "list", required: true, max_items: 50, fields: [{ name: "task", type: "string", required: true, max_bytes: 2000 }, { name: "size", type: "integer", required: true }] }] });
assert.equal(daemonSays(saved(page)), "");
answer.fields = [];
same(problem(), [answer.uid, "fields", "Say what each item of the list has."]);

// Neither a decision nor a tool reads a list.
context.addStep("decision", state.steps);
same(context.ruleSources(state.steps[1]).map(({ field }) => field.name), ["task"]);
`)
}

// The template that divides a task publishes as it opens, or once the person says who gets the tasks.
func TestSplitTemplate(t *testing.T) {
	t.Parallel()
	runSendPage(t, `
const open = (config) => {
  const page = flowPage(config, "plan");
  page.state = page.context.workflowEditorState = page.context.buildInitialEditorState("", "split-task", null);
  page.context.renderEditorSteps();
  return page;
};
const valid = (page) => vm.runInContext("validateWorkflowFormBeforePublish()", page.context);
let page = open(base([agent("work", "reader")]));
assert.equal(page.state.steps[0].profile, "reader");
assert.equal(valid(page), true);
assert.equal(daemonSays(saved(page)), "");

const other = base([agent("work", "reader")]);
other.workflows = { build: { ...small, inputs: { task: small.inputs.task } }, plan: other.workflows.plan };
page = open(other);
const send = page.state.steps[1];
same(page.context.sendStepProblem(send).field, "target");
assert.equal(valid(page), false);
choose(select(page, send.uid, "send-step-target"), "build");
assert.equal(valid(page), true);
same(saved(page).workflows["split-task"].steps[1], { id: "send", type: "workflow", workflow: "build", for_each: "split.tasks", with: { task: { from: "item.task" } } });
assert.equal(daemonSays(saved(page)), "");
`)
}

// What may not fit in the other workflow shows next to its field. What may be missing stops the
// publication and the rest does not, as in the daemon.
func TestSendStepNotes(t *testing.T) {
	t.Parallel()
	runSendPage(t, `
const field = (name, more) => ({ name, ...text(80, { required: true }), ...more });
// The daemon refuses and warns where the editor does.
const agrees = (page, note, name) => {
  const { refused, warnings } = daemonAnswers(saved(page));
  assert.equal(/ is optional: make it required/.test(refused), Boolean(note?.refused), name + ": " + refused);
  assert.equal(Boolean(refused), Boolean(note?.refused), name + ": " + refused);
  assert.equal(warnings.some((one) => one.startsWith("workflow plan step send: ")), Boolean(note && !note.refused), name + ": " + warnings);
};
const missing = [/An item may come without “from”/, /split may leave out “from”/];
for (const [name, target, from, want] of [
  ["it fits", { required: true, max_bytes: 80 }, {}, null],
  ["longer", { max_bytes: 10 }, {}, /“from” can have up to 80 bytes, and build takes 10/],
  ["optional to optional", {}, { required: false }, null],
  ["optional to required", { required: true }, { required: false }, missing],
  ["choices that fit", { enum: ["a", "b"] }, { enum: ["b"] }, null],
  ["other choices", { enum: ["a", "b"] }, { enum: ["b", "c", "d"] }, /build does not take c and d/],
  ["any text to choices", { enum: ["a", "b"] }, {}, /build only takes a or b/],
  ["choices are as long as the longest one", { max_bytes: 4 }, { enum: ["ñandú"] }, /up to 7 bytes, and build takes 4/],
  ["short choices", { max_bytes: 4 }, { enum: ["yes"] }, null],
  ["numbers", { type: "integer", max_bytes: undefined, required: true }, { type: "integer", max_bytes: undefined }, null],
  ["numbers to choices", { type: "integer", max_bytes: undefined, enum: ["1", "2"] }, { type: "integer", max_bytes: undefined, enum: ["2", "3"] }, /build does not take 3/],
]) {
  const input = { ...text(80), ...target };
  for (const each of [true, false]) {
    const config = base([
      agent("split", "reader", { output: { fields: [each ? list({ fields: [field("from", from)] }) : field("from", from)] } }),
      { id: "send", type: "workflow", workflow: "build", ...(each && { for_each: "split.tasks" }), with: { to: { from: each ? "item.from" : "split.from" } } },
    ]);
    config.workflows.build = { projects: ["app"], inputs: { to: input }, steps: [agent("work", "reader")] };
    const page = flowPage(config, "plan");
    const send = page.state.steps[1];
    const note = page.context.sendInputNote(send, page.context.sendInputs(send)[0]);
    if (want) assert.match(note.text, want === missing ? missing[each ? 0 : 1] : want, name);
    else assert.equal(note, null, name);
    const shown = page.byClass("step-input-note", page.card(send.uid));
    same(shown.map((node) => node.children[0]), note ? [note.text] : [], name);
    const problem = page.context.sendStepProblem(send);
    same(problem && [problem.field, problem.input], want === missing ? ["input", "to"] : null, name);
    agrees(page, note, name);
  }
}

// The data of the task with the same name goes by itself, and it may not fit either.
const page = flowPage(base([{ id: "send", type: "workflow", workflow: "implement" }], { task: text(9000) }), "plan");
const [send] = page.state.steps;
const note = () => page.context.sendInputNote(send, page.context.sendInputs(send).find(({ name }) => name === "task"));
assert.match(note().text, /A task may come without “task”.*Tick Required/);
agrees(page, note(), "optional data of the task");
page.state.inputs[0].required = true;
assert.match(note().text, /up to 9,000 bytes, and implement takes 8,000/);
agrees(page, note(), "longer data of the task");

// What comes back from another send is always there, and may be longer.
const chained = flowPage(base([{ id: "first", type: "workflow", workflow: "implement" }, { id: "send", type: "workflow", workflow: "implement", with: { task: { from: "first.result" } } }]), "plan");
const [, second] = chained.state.steps;
const back = chained.context.sendInputNote(second, chained.context.sendInputs(second).find(({ name }) => name === "task"));
assert.match(back.text, /up to 65,536 bytes/);
agrees(chained, back, "result of another send");
`)
}
