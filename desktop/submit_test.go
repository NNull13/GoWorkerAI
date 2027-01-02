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

// The line under the drawing counts the agents, and names each action with when it asks.
func TestNewTaskSaysWhatTheWorkflowDoes(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
context.localStorage = { getItem: () => null, setItem() {} };
context.navigator = { language: "en" };
context.document.addEventListener = () => {};
for (const name of ["t", "tn", "has", "formatNumber", "formatDate", "formatUTC"]) delete context[name];
context.GoWorkerLogic = require(process.argv[1]);
load(context, ...process.argv.slice(2));
const agent = { type: "agent" }, review = { type: "approval" };
const act = (action, approval) => ({ type: "action", action, approval });
const at = (path, decision = "route") => ({ in: [{ decision, path }] });
const inPath = at("big");
const choose = (...finishing) => ({ id: "route", type: "decision", paths: ["big", "else"].map((name) => ({ name, finish: finishing.includes(name) })) });
const pair = { type: "parallel", branches: [{ name: "a", steps: [agent] }, { name: "b", steps: [agent] }] };
for (const [name, steps, en, es] of [
  ["agents and a review", [agent, agent, review], "2 agents · With your review", "2 agentes · Con tu revisión"],
  ["an action alone asks by default", [act("merge")], "Merge into a branch (asks you first)", "Integrar en una rama (te pregunta antes)"],
  ["each way to ask", [agent, act("open_pull_request", "always"), act("tell_team", "by_rule"), act("log", "never")],
    "1 agent · Open a pull request (asks you first) · tell_team (asks you if its rules say so) · log (normally without asking)",
    "1 agente · Abrir un pull request (te pregunta antes) · tell_team (te pregunta si sus reglas lo dicen) · log (normalmente sin preguntar)"],
  ["the same action twice", [act("log", "never"), act("log", "never")], "log (normally without asking)", "log (normalmente sin preguntar)"],
  ["a review without agents", [{ type: "check" }, review], "With your review", "Con tu revisión"],
  ["agents in a path", [agent, choose(), { ...agent, ...inPath }], "Up to 2 agents", "Hasta 2 agentes"],
  ["branches", [{ type: "parallel", branches: [{ name: "a", steps: [agent] }, { name: "b", steps: [agent, act("log", "never")] }] }],
    "2 agents · log (normally without asking)", "2 agentes · log (normalmente sin preguntar)"],
  ["branches in a path", [agent, choose(), { type: "parallel", ...inPath, branches: [{ name: "a", steps: [agent, review] }, { name: "b", steps: [agent, act("log", "never")] }] }],
    "Up to 3 agents · Depending on the path: With your review · Depending on the path: log (normally without asking)",
    "Hasta 3 agentes · Según el camino: Con tu revisión · Según el camino: log (normalmente sin preguntar)"],
  ["an action in a path", [agent, choose(), { ...act("merge"), ...inPath }],
    "1 agent · Depending on the path: Merge into a branch (asks you first)", "1 agente · Según el camino: Integrar en una rama (te pregunta antes)"],
  ["a review in a path and another that always runs", [choose(), { ...review, ...inPath }, review], "With your review", "Con tu revisión"],
  ["an action after a path that finishes", [agent, choose("big"), act("merge")],
    "1 agent · Depending on the path: Merge into a branch (asks you first)", "1 agente · Según el camino: Integrar en una rama (te pregunta antes)"],
  ["a branch that finishes early", [{ type: "parallel", branches: [{ name: "a", steps: [choose("big"), agent] }, { name: "b", steps: [act("log", "never")] }] }, act("merge")],
    "Up to 1 agent · log (normally without asking) · Merge into a branch (asks you first)", "Hasta 1 agente · log (normalmente sin preguntar) · Integrar en una rama (te pregunta antes)"],
  ["branches in each path", [choose(), { ...pair, ...inPath }, { ...pair, ...at("else") }], "2 agents", "2 agentes"],
  ["paths with different agents", [choose(), { ...pair, ...inPath }, { ...agent, ...at("else") }, agent], "Up to 3 agents", "Hasta 3 agentes"],
  ["a path that finishes before more agents", [choose("big"), { ...pair, ...inPath }, agent], "Up to 2 agents", "Hasta 2 agentes"],
  ["every path finishes", [choose("big", "else"), { ...agent, ...inPath }, { ...agent, ...at("else") }], "1 agent", "1 agente"],
  ["the same action and a review in each path", [choose(), ...["big", "else"].flatMap((path) => [{ ...act("open_pull_request", "always"), ...at(path) }, { ...review, ...at(path) }])],
    "With your review · Open a pull request (asks you first)", "Con tu revisión · Abrir un pull request (te pregunta antes)"],
  ["an action that asks differently in each path", [choose(), { ...act("log", "never"), ...inPath }, { ...act("log"), ...at("else") }],
    "Depending on the path: log (normally without asking) · Depending on the path: log (asks you first)",
    "Según el camino: log (normalmente sin preguntar) · Según el camino: log (te pregunta antes)"],
  ["an action in the path that finishes and after the decision", [choose("big"), { ...act("merge"), ...inPath }, act("merge")],
    "Merge into a branch (asks you first)", "Integrar en una rama (te pregunta antes)"],
  ["a decision in a path", [choose(), { id: "inner", type: "decision", ...inPath, paths: [{ name: "x", finish: true }, { name: "else" }] },
    { ...act("merge"), in: [...inPath.in, ...at("x", "inner").in] }, { ...review, in: [...inPath.in, ...at("else", "inner").in] }, act("merge")],
    "Depending on the path: With your review · Merge into a branch (asks you first)", "Según el camino: Con tu revisión · Integrar en una rama (te pregunta antes)"],
  ["nothing to count", [{ type: "tool", tool: "log" }], "", ""],
]) {
  context.steps = steps;
  for (const [language, want] of [["en", en], ["es", es]]) {
    assert.equal(vm.runInContext("language = '" + language + "'; whoText(steps)", context), want, name + " in " + language);
  }
}
`, "logic.js", "i18n.js", "app/ui.js", "app/views/submit.js")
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

// The draft of New task comes back after a reload, in the mode where it was written. A failed
// sending keeps it, with its request ID, and a successful one removes it.
func TestNewTaskDraftSurvivesReload(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
const text = { type: "string", required: true, max_bytes: 8000 };
const workflows = {
  goal: { projects: ["shop", "blog"], inputs: { goal: text }, steps: [{ id: "plan", type: "agent", role: "Coordinator" }] },
  implement: { projects: ["shop", "blog"], inputs: { task: text, note: { type: "string", max_bytes: 100 }, board_id: { type: "string", max_bytes: 32 } }, steps: [{ id: "implement", type: "agent", role: "Implementer" }] },
  review: { projects: ["shop", "blog"], inputs: { task: text }, steps: [{ id: "review", type: "agent", role: "Reviewer" }] },
};
const tasks = [{ seq: 1, id: "t_1", workflow: "review", inputs: { board_id: "DOC-7", summary: "Guide" } }];
const members = [{ name: "lead", profile: "lead", role: "Coordinator", tools: ["task.submit"] }];
const stored = new Map();
const sessionStorage = {
  getItem: (key) => stored.get(key) ?? null,
  setItem: (key, value) => { stored.set(key, value); },
  removeItem: (key) => { stored.delete(key); },
};
class RequestError extends Error { constructor(payload) { super(payload.message); this.payload = payload; } }
let fails = false;

// open is a new page over the same browser storage, with New task open.
async function open(storage = sessionStorage) {
  const win = makeWindow();
  Object.assign(win.context, {
    GoWorkerLogic: logic, crypto: globalThis.crypto, Event, TextEncoder, currentSnapshot: { hub: { revision: "one" }, workflows, tasks }, members, RequestError,
    flowMap: () => new win.context.FakeNode("map"), pathName: String, addHint() {}, openTask() {},
    post: (body) => ({ method: "POST", body }),
    request: async (url, options) => {
      win.calls.push(JSON.parse(options.body));
      if (fails) throw new RequestError({ code: "DAEMON_UNAVAILABLE", message: "cannot reach the daemon" });
      return { id: "t_1" };
    },
  });
  if (storage) win.context.sessionStorage = storage;
  win.$("new-task-dialog").open = true;
  load(win.context, ...process.argv.slice(2));
  vm.runInContext("let currentMembers = members, catalogKey = '', newTaskOpener, submittedTaskId; renderSubmitForm(currentSnapshot);", win.context);
  await vm.runInContext("openNewTask()", win.context);
  win.field = (name) => [...win.$("submit-inputs").children, ...win.$("submit-more").children]
    .flatMap((label) => label.children).find((control) => control.dataset.input === name);
  // A person writes: the event reaches the control and then its form.
  win.write = (form, control, value) => {
    control.value = value;
    win.$(form).oninput({ target: control });
  };
  win.choose = (form, control, value) => {
    win.write(form, control, value);
    control.onchange?.();
    win.$(form).onchange({ target: control });
  };
  win.send = (form) => win.$(form).onsubmit({ preventDefault() {} });
  return win;
}

(async () => {
  const first = await open();
  assert.equal(stored.size, 0, "a form that nobody wrote in leaves no draft");
  const form = "submit-form";
  first.choose(form, first.$("submit-workflow"), "implement");
  first.choose(form, first.$("submit-project"), "blog");
  first.write(form, first.field("task"), "fix the login");
  first.write(form, first.field("note"), "only on phones");
  first.write(form, first.field("board_id"), "DOC-7");
  first.write(form, first.$("submit-acceptance"), "the tests pass");

  const check = (win, when) => {
    assert.equal(win.$("submit-form").hidden, false, when + ": the mode of the draft");
    assert.equal(win.$("submit-workflow").value, "implement", when);
    assert.equal(win.$("submit-project").value, "blog", when);
    assert.equal(win.field("task").value, "fix the login", when);
    assert.equal(win.field("note").value, "only on phones", when);
    assert.equal(win.field("board_id").value, "DOC-7", when);
    assert.equal(win.field("board_id").disabled, true, when + ": the list shows the reference");
    assert.equal(win.$("submit-acceptance").value, "the tests pass", when);
    assert.equal(win.$("submit-advanced").open, true, when + ": the optional text is in sight");
  };
  const second = await open();
  check(second, "after a reload");
  fails = true;
  await second.send(form);
  assert.equal(second.calls.length, 1);
  assert.equal(second.$("submit-feedback").textContent, "cannot reach the daemon", "the reason, without its code");
  check(second, "after a failure");
  const third = await open();
  check(third, "after a failure and a reload");
  fails = false;
  await third.send(form);
  assert.deepEqual(third.calls[0], second.calls[0], "the same request, with the same ID");
  assert.equal(stored.size, 0, "a sent task leaves no draft");
  const fourth = await open();
  assert.equal(fourth.$("ask-form").hidden, false);
  assert.equal(fourth.$("submit-acceptance").value, "");
  assert.equal(fourth.field("task").value, "");

  // Text of one workflow does not pass to the next one that is chosen.
  fourth.choose(form, fourth.$("submit-workflow"), "implement");
  fourth.write(form, fourth.field("task"), "old text");
  fourth.choose(form, fourth.$("submit-workflow"), "review");
  assert.equal(fourth.field("task").value, "");
  const fifth = await open();
  assert.equal(fifth.$("submit-workflow").value, "review");
  assert.equal(fifth.field("task").value, "");

  // Ask the team has its own draft; sending it leaves the other one.
  fifth.write("ask-form", fifth.$("ask-brief"), "open the shop");
  fifth.write("ask-form", fifth.$("ask-acceptance"), "it sells");
  fifth.choose("ask-form", fifth.$("ask-project"), "blog");
  const sixth = await open();
  assert.equal(sixth.$("ask-form").hidden, false, "the mode written last");
  assert.equal(sixth.$("ask-brief").value, "open the shop");
  assert.equal(sixth.$("ask-acceptance").value, "it sells");
  assert.equal(sixth.$("ask-project").value, "blog");
  await sixth.send("ask-form");
  assert.equal(sixth.calls[0].project, "blog");
  const seventh = await open();
  assert.equal(seventh.$("ask-brief").value, "");
  assert.equal(seventh.$("ask-acceptance").value, "");
  assert.equal(seventh.$("submit-workflow").value, "review");

  // A broken draft, or a browser without storage, does not break the form.
  stored.set([...stored.keys()][0], "{");
  assert.equal((await open()).$("ask-form").hidden, false);
  const plain = await open(null);
  plain.write("ask-form", plain.$("ask-brief"), "still works");
  await plain.send("ask-form");
  assert.equal(plain.calls.length, 1);
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/submit.js")
}
