package main

import (
	"testing"
)

// The advanced form reads spaces as no text, folds what is optional, offers the references in use,
// and is empty for the next task after sending one.
func TestAdvancedForm(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
const workflows = {w: {projects: ["p"], inputs: {
  brief: {type: "string", required: true, max_bytes: 100},
  note: {type: "string", max_bytes: 100},
  count: {type: "integer"},
  amount: {type: "decimal"},
}}, r: {projects: ["p"], inputs: {
  brief: {type: "string", required: true, max_bytes: 100},
  board_id: {type: "string", required: true, max_bytes: 32},
}}};

function openForm(workflow = "w", tasks = []) {
  const win = makeWindow();
  const {context} = win;
  win.$("submit-workflow").value = workflow;
  context.GoWorkerLogic = logic;
  context.crypto = require("node:crypto").webcrypto;
  context.Event = Event;
  context.TextEncoder = TextEncoder;
  context.setTab = () => {};
  context.post = (body) => ({method: "POST", body});
  context.selectTask = () => {};
  context.formatNumber = String;
  context.request = async (url, options) => { win.calls.push(options.body); return {id: "t_9"}; };
  context.flowMap = () => new context.FakeNode("map");
  context.pathName = String;
  load(context, process.argv[2], process.argv[3]);
  vm.runInContext('let currentSnapshot = {tasks: ' + JSON.stringify(tasks) + ', workflows: ' + JSON.stringify(workflows) + '}, currentMembers = [], catalogKey = "", submittedTaskId = null', context);
  vm.runInContext("renderSubmitForm(currentSnapshot)", context);
  const fields = {};
  for (const label of [...win.$("submit-inputs").children, ...win.$("submit-more").children]) {
    for (const control of label.children) if (control.dataset.input) fields[control.dataset.input] = control;
  }
  return {win, fields};
}
const submit = (win) => win.$("submit-form").onsubmit({preventDefault() {}});

(async () => {
  const blank = openForm();
  blank.fields.brief.value = "   \n ";
  await submit(blank.win);
  assert.equal(blank.win.calls.length, 0, "spaces alone are not a brief");
  assert.equal(blank.win.$("submit-feedback").textContent, 'submit.field_required{"name":"brief"}');
  assert.equal(blank.win.focused.at(-1), blank.fields.brief, "focus goes to the empty field");
  assert.equal(blank.fields.brief.value, "   \n ", "what was typed stays after the error");

  const sent = openForm();
  sent.fields.brief.value = "fix the login";
  sent.fields.note.value = "  \t";
  await submit(sent.win);
  assert.equal(sent.win.calls.length, 1, "one request: " + sent.win.$("submit-feedback").textContent);
  assert.deepEqual(JSON.parse(sent.win.calls[0]).inputs, {brief: "fix the login"}, "a note of spaces is left out");
  const priced = openForm();
  priced.fields.brief.value = "file the invoice";
  priced.fields.amount.value = "1000,50";
  await submit(priced.win);
  assert.ok(priced.win.calls[0].includes('"amount":1000.50'), "an amount goes as it was written: " + priced.win.calls[0]);
  for (const [name, control] of Object.entries(sent.fields)) assert.equal(control.value, "", name + " is empty after success");

  // What the workflow does not need waits folded, and opens when it has the mistake.
  const wrong = openForm();
  assert.deepEqual(wrong.win.$("submit-inputs").children.map((label) => label.children[1].dataset.input), ["brief"]);
  wrong.fields.brief.value = "fix the login";
  wrong.fields.count.value = "two";
  await submit(wrong.win);
  assert.equal(wrong.win.$("submit-advanced").open, true, "the folded field shows its mistake");
  assert.equal(wrong.win.focused.at(-1), wrong.fields.count);

  // A reference is picked from the ones already used, or written.
  const reference = openForm("r", [{seq: 1, workflow: "r", inputs: {board_id: "DOC-7", summary: "Guide"}}]);
  const code = reference.fields.board_id;
  const select = reference.win.$("submit-inputs").children[1].children[1];
  const pick = (value) => { select.value = value; select.onchange(); };
  assert.deepEqual(select.children.map((node) => node.value), ["", " ", "DOC-7"]);
  assert.equal(code.hidden, true, "nothing to write until it is asked for");
  reference.fields.brief.value = "write it";
  await submit(reference.win);
  assert.equal(reference.win.calls.length, 0, "the reference is missing");
  assert.equal(reference.win.focused.at(-1), select, "focus goes to the list, not to the hidden text");
  pick(" ");
  assert.equal(code.hidden, false);
  assert.equal(code.value, "");
  assert.equal(reference.win.focused.at(-1), code);
  pick("DOC-7");
  assert.equal(code.hidden, true);
  await submit(reference.win);
  assert.deepEqual(JSON.parse(reference.win.calls[0]).inputs, {brief: "write it", board_id: "DOC-7"});
  assert.equal(select.value, "", "the next task starts without a reference");
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/submit.js")
}

func TestNewTaskWhenNobodyLaunchesTasks(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
const text = { type: "string", required: true, max_bytes: 8000 };
const workflows = {
  goal: { projects: ["shop"], inputs: { goal: text }, steps: [{ id: "plan", type: "agent", role: "Coordinator" }] },
  implement: { projects: ["shop"], inputs: { task: text }, steps: [{ id: "implement", type: "agent", role: "Implementer" }] },
};
const open = async (members) => {
  const win = makeWindow();
  Object.assign(win.context, {
    GoWorkerLogic: logic, crypto, currentSnapshot: { hub: { revision: "one" }, workflows, tasks: [] }, members,
    icon: () => new win.context.FakeNode("icon"), option: (value) => ({ value }), flowMap: () => new win.context.FakeNode("map"), pathName: String, addHint() {},
  });
  win.$("new-task-dialog").open = true;
  win.$("submit-inputs").querySelector = () => null;
  win.$("submit-workflow").value = "implement";
  load(win.context, ...process.argv.slice(2));
  vm.runInContext("let currentMembers = members, catalogKey = '', newTaskOpener; renderSubmitForm(currentSnapshot);", win.context);
  await vm.runInContext("openNewTask()", win.context);
  return win;
};
const lead = { name: "lead", profile: "lead", role: "Coordinator" };
const dev = { name: "dev", profile: "dev", role: "Implementer", tools: [] };
(async () => {
  for (const [name, members, asks] of [
    ["a coordinator that launches tasks", [{ ...lead, tools: ["task.submit"] }, dev], true],
    ["a coordinator that cannot", [{ ...lead, tools: [] }, dev], false],
    ["no coordinator", [dev], false],
    ["no team", [], false],
  ]) {
    const { $, focused } = await open(members);
    assert.equal($("submit-modes").hidden, !asks, name);
    assert.equal($("ask-form").hidden, !asks, name);
    assert.equal($("submit-form").hidden, asks, name);
    assert.equal(focused.at(-1), $(asks ? "ask-brief" : "submit-workflow"), name);
  }
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/submit.js")
}

func TestNewTaskWithNoWorkflows(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
const logic = require(process.argv[1]);
const projects = [{root: "/work/shop", name: "shop"}];
context.GoWorkerLogic = logic;
context.currentSnapshot = { hub: { revision: "empty" }, workflows: logic.starterManifest({projects, start: "empty"}).workflows };
$("new-task-dialog").showModal = () => { $("new-task-dialog").open = true; };
$("submit-project-notice").hidden = true;
$("submit-form").onsubmit = () => { throw new Error("stale form"); };
$("submit-workflow").onchange = () => { throw new Error("stale handler"); };
load(context, ...process.argv.slice(2));
const run = (code) => vm.runInContext(code, context);
run("let currentMembers = [], catalogKey = '', newTaskOpener; renderSubmitForm(currentSnapshot);");
assert.equal($("submit-empty").textContent, "submit.no_workflows");
assert.equal($("submit-empty").hidden, false);
assert.equal($("submit-form").hidden, true);
assert.equal($("ask-form").hidden, true);
assert.equal($("submit-form").onsubmit, null);
assert.equal($("submit-workflow").onchange, null);
(async () => {
  await run('openNewTask()');
  assert.equal(focused.at(-1), $("dialog-close"));
  run("currentMembers = null");
  context.loadRoster = async () => { $("new-task-dialog").open = false; };
  focused.length = 0;
  await run("openNewTask()");
  assert.deepEqual(focused, [], "closing during roster load keeps focus out of the closed dialog");
  run("currentMembers = []");
  context.currentSnapshot.workflows = logic.starterManifest({ projects: [], members: logic.proposeTeam([]) }).workflows;
  $("submit-project-notice").hidden = false;
  run("renderSubmitForm(currentSnapshot)");
  await run('openNewTask("implement")');
  assert.equal($("submit-form").hidden, true);
  assert.equal($("ask-form").hidden, true);
  assert.equal(focused.at(-1), $("submit-connect-project"));
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/submit.js")
}
