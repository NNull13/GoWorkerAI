package main

import "testing"

// fakeWindow is a small stand-in for the page: elements that keep their children, their
// text and their listeners, found by id, and the stubs that the views call around them.
const fakeWindow = `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");

function makeWindow() {
  const registry = {};
  const focused = [];
  class FakeNode {
    constructor(tag) {
      this.tag = tag;
      this.children = [];
      this.dataset = {};
      this.style = { setProperty() {} };
      this.listeners = {};
      this.attributes = {};
      this.value = "";
      this.className = "";
      this.textContent = "";
      this.hidden = false;
    }
    set id(value) {
      this._id = value;
      registry[value] = this;
    }
    get id() { return this._id; }
    append(...nodes) { this.children.push(...nodes); }
    contains(node) { return this === node || this.children.some((child) => child.contains?.(node)); }
    replaceChildren(...nodes) { this.children = nodes; }
    hasChildNodes() { return this.children.length > 0; }
    setAttribute(name, value) { this.attributes[name] = value; }
    removeAttribute(name) { delete this.attributes[name]; }
    addEventListener(name, listener) { this.listeners[name] = listener; }
    dispatchEvent(event) { this.listeners[event.type]?.(event); }
    focus() { focused.push(this); }
    close() {}
  }
  const $ = (id) => registry[id] ??= new FakeNode(id);
  const calls = [];
  const context = vm.createContext({
    document: { createElement: (tag) => new FakeNode(tag), createElementNS: (_, tag) => new FakeNode(tag), querySelectorAll: () => [] },
    $, calls, focused, FakeNode, structuredClone, setTimeout: () => 0, clearTimeout: () => {},
    t: (key, params) => key + (params ? JSON.stringify(params) : ""),
    tn: (key) => key,
    has: () => false,
    formatNumber: String, formatDate: String, formatUTC: String,
    statusTones: {},
    setFeedback: () => {},
    errorText: () => "failed",
    inputLabelText: (name) => name,
    taskEvents: new Map(),
  });
  return { context, $, calls, focused };
}

function load(context, ...files) {
  for (const file of files) vm.runInContext(fs.readFileSync(file, "utf8"), context);
}
`

// Pressing an action twice, with the mouse and the keyboard, sends it once: the second
// request would answer with a conflict that hides the success of the first.
func TestSameActionIsNotSentTwiceWhileItRuns(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const cases = [
  ["the same address twice", ["./tasks/t_1/cancel", "./tasks/t_1/cancel"], 1],
  ["two tasks", ["./tasks/t_1/cancel", "./tasks/t_2/cancel"], 2],
  ["a cancel and a resume", ["./tasks/t_1/cancel", "./resume"], 2],
];
(async () => {
  for (const [name, urls, want] of cases) {
    const { context, calls } = makeWindow();
    const feedback = [];
    context.setFeedback = (text, tone) => feedback.push([text, tone]);
    const waiting = [];
    // The daemon refuses a second cancel of a task that is already cancelling.
    context.fetch = (url) => new Promise((resolve) => {
      const first = !calls.includes(url);
      calls.push(url);
      waiting.push(() => resolve(first
        ? {ok: true, json: async () => ({accepted: true})}
        : {ok: false, status: 409, json: async () => ({code: "CONFLICT"})}));
    });
    load(context, process.argv[1]);
    const sent = urls.map((url) => vm.runInContext("sendAction", context)(url, undefined, "done"));
    for (const answer of waiting) answer();
    const results = await Promise.all(sent);
    assert.equal(calls.length, want, name + ": requests");
    assert.equal(results[0], true, name + ": the first one worked");
    assert.deepEqual(feedback.at(-1), ["done", "green"], name + ": the last word is the success");
  }
  // Once the answer is in, the same action can be sent again.
  const { context, calls } = makeWindow();
  context.fetch = (url) => { calls.push(url); return Promise.resolve({ok: true, json: async () => ({})}); };
  load(context, process.argv[1]);
  const send = vm.runInContext("sendAction", context);
  await send("./resume", undefined, "ok");
  await send("./resume", undefined, "ok");
  assert.equal(calls.length, 2, "after the answer");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/api.js")
}

// A window that opens on a long history asks for the state at the start and once more at the end,
// not after every page. Later news ask again.
func TestLongHistoryRefreshesTheWindowOnce(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
(async () => {
  const { context } = makeWindow();
  const calls = [];
  const kinds = ["queued", "member_assigned", "config_published", "trigger_error"];
  let answered;
  const idle = new Promise((resolve) => { answered = resolve; });
  // Five pages of history, one more event later, a lost connection, and then nothing.
  const page = (seq, more) => ({ events: kinds.map((kind, i) => ({ seq: seq * 10 + i, kind })), next: seq * 10 + 3, ...(more && { more }) });
  const pages = [page(1, true), page(2, true), page(3, true), page(4, true), page(5), "live", { events: [{ seq: 60, kind: "ready" }], next: 60 }, "live", "lost", { events: [], next: 60 }];
  const count = (name) => calls.filter((call) => call === name).length;
  const seen = [];
  context.request = async (url) => {
    if (!url.startsWith("./api/feed")) return {};
    let next = pages.shift();
    if (next === "live") {
      await new Promise((resolve) => setImmediate(resolve));
      seen.push(["snapshot", "inbox", "roster", "triggers", "config"].map(count));
      next = pages.shift();
    }
    if (next === "lost") throw new Error("connection refused");
    if (next) return next;
    seen.push(["snapshot", "inbox", "roster", "triggers", "config"].map(count));
    answered();
    return new Promise(() => {});
  };
  const does = (name) => () => { calls.push(name); };
  Object.assign(context, {
    setImmediate, setTimeout: (run) => setImmediate(run), activeTab: "workflows", shownTaskId: null, autonomyEvents: [], maxAutonomyEvents: 100, maxTaskEvents: 1500, transcriptKinds: new Set(),
    stateKinds: new Set(["queued", "ready"]), GoWorkerLogic: { isAutonomyEvent: () => false },
    connectionStatus() {}, renderSnapshot() {}, cockpitSoon() {}, refreshTeamActivity() {},
  });
  const request = context.request;
  load(context, process.argv[1]);
  Object.assign(context, { request, loadSnapshot: does("snapshot"), loadInbox: does("inbox"), loadRoster: does("roster"), loadTriggers: does("triggers"), checkHomeConfig: does("config"), loadWorkflows() {} });
  void vm.runInContext("watchFeed", context)();
  await idle;
  assert.deepEqual(seen, [[2, 2, 1, 1, 1], [3, 3, 1, 1, 1], [4, 4, 1, 1, 1]], "after the history, after one more event, and after the connection came back");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/api.js")
}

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

// A language change draws the decision panel again. The decision that the person began,
// with its text, stays; another approval, or one that changed, starts clean.
func TestDecisionDraftSurvivesALanguageChange(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
const approval = {id: "ap_1", task_id: "t_1", hash: "h1", state: "pending", revisions: 0, max_revisions: 3, expires_at: "2030-01-01T00:00:00Z"};
const cases = [
  ["same approval", "reject", "no tests, ¡no! 😀 مرحبا", approval, "reject", "no tests, ¡no! 😀 مرحبا"],
  ["request changes", "changes", "x".repeat(300), approval, "changes", "x".repeat(300)],
  ["another approval", "reject", "text", {...approval, id: "ap_2"}, null, ""],
  ["the subject changed", "reject", "text", {...approval, hash: "h2"}, null, ""],
  ["decided meanwhile", "reject", "text", {...approval, state: "approved"}, null, ""],
];
for (const [name, mode, text, next, wantMode, wantText] of cases) {
  const {context, $, focused} = makeWindow();
  context.GoWorkerLogic = logic;
  context.request = () => new Promise(() => {});
  load(context, process.argv[2], process.argv[3]);
  Object.assign(context, { checksSignal: () => "", reviewerSignal: () => "", rulesSignal: () => "" });
  vm.runInContext('let activeApproval = null, shownApprovalKey = null, currentSnapshot = {tasks: [{id: "t_1", acceptance: "- It works\\n\\nIt is fast"}]}', context);
  vm.runInContext("renderApproval(" + JSON.stringify(approval) + ")", context);
  const criteria = $("decision-context").children[0].children[1];
  assert.deepEqual(criteria.children.map((line) => line.textContent), ["It works", "It is fast"], name + ": acceptance criteria");
  vm.runInContext('openDecisionMode("' + mode + '")', context);
  $("decision-text").value = text;
  const before = focused.length;
  // The language switch forgets the key and draws the same data again.
  vm.runInContext("shownApprovalKey = null; renderApproval(" + JSON.stringify(next) + ")", context);
  assert.equal(vm.runInContext("decisionMode", context), wantMode, name + ": mode");
  if (wantMode) {
    assert.equal($("decision-form").hidden, false, name + ": form open");
    assert.equal($("decision-text").value, wantText, name + ": text");
    assert.equal(focused.length, before, name + ": focus stays where it was");
  } else if (next.state === "pending") {
    assert.equal($("decision-form").hidden, true, name + ": form closed");
    assert.equal($("decision-text").value, "", name + ": text empty");
  }
}
`, "logic.js", "app/ui.js", "app/views/approval.js")
}

// Back returns through the tasks to the place where the first one was picked; choosing the
// Work tab starts again at the board.
func TestBackFromATask(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
function openWindow(tab) {
  const win = makeWindow();
  const {context} = win;
  context.window = {scrollY: 0, scrollTo: (x, y) => { context.window.scrollY = y; }};
  context.CSS = {escape: String};
  context.storedChoice = () => "";
  context.document.addEventListener = () => {};
  context.document.body = {};
  vm.runInContext('let activeTab = ' + JSON.stringify(tab) + ', selectedTaskId = null, filterProject = "", currentSnapshot = {tasks: [{id: "t_1"}, {id: "t_2"}]};', context);
  load(context, process.argv[1]);
  // The page itself is drawn elsewhere.
  vm.runInContext('renderBoard = () => {}; function selectTask(id) { selectedTaskId = id; renderWorkPage(); }' +
    'function setTab(next) { activeTab = next; selectedTaskId = null; taskTrail = []; if (next === "work") renderWorkPage(); }', context);
  win.$("work-board").querySelector = () => null;
  const run = (code) => vm.runInContext(code, context);
  return {...win, run, at: () => run('[activeTab, selectedTaskId, window.scrollY]')};
}
const same = (actual, want, message) => assert.deepEqual(JSON.parse(JSON.stringify(actual)), want, message);

for (const tab of ["work", "cockpit", "team"]) {
  const win = openWindow(tab);
  win.context.window.scrollY = 240;
  win.run('openTask("t_1")');
  same(win.at(), ["work", "t_1", 0], tab + ": the task opens at its start");
  assert.equal(win.$("work-overview").hidden, true);
  assert.equal(win.$("task-page").hidden, false);
  assert.equal(win.$("task-back-label").textContent, "work.back." + tab);
  win.run('openTask("t_2")');
  assert.equal(win.$("task-back-label").textContent, 'work.back.task');
  win.run('openTask("t_2")');
  win.run('openTask("gone")');
  same(win.at(), ["work", "t_2", 0], tab + ": the same task, or one that is not there, adds nothing");
  win.run('closeTask()');
  same(win.at(), ["work", "t_1", 0]);
  win.run('closeTask()');
  same(win.at(), [tab, null, 240], tab + ": back where it was, with its scroll");
}

const gone = openWindow("work");
gone.run('openTask("t_1"); openTask("t_2"); currentSnapshot.tasks = [{id: "t_2"}]; closeTask()');
same(gone.at(), ["work", null, 0], "a task that is not there any more gives way to the board");

const tab = openWindow("team");
tab.run('openTask("t_1"); setTab("work")');
same(tab.at(), ["work", null, 0]);
assert.equal(tab.$("work-overview").hidden, false);
assert.equal(tab.run('taskTrail.length'), 0);
`, "app/views/board.js")
}

func TestTriggerForm(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const win = makeWindow();
const {context, $} = win;
const run = (code) => vm.runInContext(code, context);
context.CSS = {escape: String};
vm.runInContext('let currentConfig = null;', context);
load(context, process.argv[1]);
const text = (name, required) => ({name, schema: {type: "string", required}, control: {tagName: "TEXTAREA", value: ""}});
context.form = {definition: {}, rules: [], match: "all", fields: [text("issue", true), text("summary", false)], source: "schedule", textField: null};
$("trigger-sources").children = [];
$("trigger-match").children = [];
$("trigger-form").querySelectorAll = () => [];
run('triggerForm = form; syncTriggerRepeat = syncTriggerMail = () => {}; element = () => ({});');
const values = () => context.form.fields.map(({control}) => control.value);

run('setTriggerSource("git")');
assert.deepEqual(values(), ["triggers.default.git", "{{.title}}"], "commits propose a text");
run('setTriggerSource("github")');
assert.deepEqual(values(), ["triggers.default.github", "{{.title}}"], "a proposed text follows the source");
context.form.fields[0].control.value = "Mine";
run('setTriggerSource("git")');
assert.deepEqual(values(), ["Mine", "{{.title}}"], "what the person wrote stays");
// A condition on what the other source does not have moves to its first field.
context.form.rules.push({field: "files", is: "contains", value: "docs/"});
run('renderTriggerRules = () => {}; setTriggerSource("github")');
assert.equal(context.form.rules[0].field, "title");
run('setTriggerSource("git")');
run('setTriggerSource("schedule")');
assert.deepEqual(values(), ["Mine", ""], "a schedule proposes nothing");
run('setTriggerSource("mail")');
assert.deepEqual(values(), ["Mine", "{{.subject}}"], "a mail has a subject, not a title");

// A workflow that starts from a pull request gets its number and not a text.
context.form.definition.starts_from = "issue";
context.form.fields[0].control.value = "";
run('setTriggerSource("pull_request")');
assert.equal(values()[0], "{{.number}}");
context.form.definition = {};
context.form.fields[0].control.value = "Mine";

// A webhook proposes a limit per day, asks for it, and says nothing of a title that it may not have.
const limits = () => [$("trigger-max-open").value, $("trigger-max-day").value, $("trigger-max-day").required];
Object.assign($("trigger-max-open"), {value: "1"});
context.GoWorkerLogic = {sampleValues: (text) => text ? ["data.customer"] : []};
$("trigger-sample").value = "{}";
run('setTriggerSource("webhook")');
assert.deepEqual(values(), ["Mine", ""]);
assert.deepEqual(limits(), ["", "20", true]);
assert.equal($("trigger-values").children.length, 4, "the words, the fields of the example and the two of any request");
run('setTriggerSource("mail")');
assert.deepEqual(limits(), ["1", "", false]);
$("trigger-max-day").value = "5";
run('setTriggerSource("webhook")');
assert.deepEqual(limits(), ["", "5", true], "a limit that the person wrote stays");

context.errorText = () => "general";
const errorFor = (payload) => { context.payload = payload; return run('triggerErrorText({payload})'); };
assert.equal(errorFor({code: "CONFIG_INVALID", message: "cron requires five fields"}), "triggers.error.cron");
assert.equal(errorFor({code: "CONFIG_INVALID", message: "branch must name a local branch"}), "branch must name a local branch");
assert.equal(errorFor({code: "REVISION_CONFLICT", message: "x"}), "general");
`, "app/views/trigger_form.js")
}

func TestTriggerTrial(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const win = makeWindow();
const {context, $} = win;
const run = (code) => vm.runInContext(code, context);
context.triggerForm = {id: "in"};
context.readTrigger = () => context.definition;
context.definition = {source: "mail"};
context.triggerErrorText = (error) => error.message;
context.post = (body) => JSON.parse(body);
const drawn = [];
load(context, process.argv[1]);
run('renderTriggerTrial = (source, items) => { drawn.push([source, items]); }', context.drawn = drawn);
$("trigger-password").value = "secret";
let answers = [];
const sent = [];
context.request = (path, body) => { sent.push([path, body]); return new Promise((resolve, reject) => answers.push({resolve, reject})); };
(async () => {
  const first = run('tryTrigger()');
  assert.deepEqual(sent, [["./triggers/try", {id: "in", trigger: {source: "mail"}, password: "secret"}]]);
  assert.equal($("trigger-try").disabled, true);
  // The form changed while the first one was on its way.
  run('clearTriggerTrial()');
  assert.equal($("trigger-try").disabled, false);
  answers[0].resolve({items: [{item: "old"}]});
  await first;
  assert.deepEqual(drawn, [], "a late answer is not shown");

  context.definition = {source: "git"};
  const second = run('tryTrigger()');
  assert.equal(sent[1][1].password, undefined, "only a mailbox gets the password");
  answers[1].resolve({items: [{item: "new"}]});
  await second;
  assert.equal(JSON.stringify(drawn), JSON.stringify([["git", [{item: "new"}]]]));
  assert.equal($("trigger-try").disabled, false);

  const third = run('tryTrigger()');
  answers[2].reject(new Error("no branch"));
  await third;
  assert.equal($("trigger-error").textContent, "no branch");
  assert.equal($("trigger-try").disabled, false);

  context.definition = null;
  await run('tryTrigger()');
  assert.equal(sent.length, 3, "a form that lacks something asks nothing");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/trigger_trial.js")
}

// "Run with…" offers each item once, and none that the trigger refuses for its own safety.
func TestRunTriggerWithAnItem(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
const run = (code) => vm.runInContext(code, context);
context.element = (tag, className = "", text = "") => Object.assign(new context.FakeNode(tag), {className, textContent: text});
context.openTriggerHistories = new Set(["in"]);
context.triggerErrorText = (error) => error.message;
context.post = (body) => JSON.parse(body);
let draws = 0;
context.renderWorkflowTriggers = () => { draws++; };
const opened = [];
context.openTask = (id) => opened.push(id);
const items = [
  {item: "a", title: "new", starts: true, inputs: {brief: "x"}}, {item: "b", title: "old", starts: true, inputs: {}, task_id: "t_1"},
  {item: "c", title: "other", starts: false, reason: "conditions"}, {item: "d", by: "eve", starts: false, reason: "sender_not_verified"},
];
context.request = async () => ({items});
const started = [];
context.triggerAction = async (trigger, action, button, body) => { started.push([trigger.id, action, body.item]); return {id: "t_9"}; };
load(context, process.argv[1]);
(async () => {
  context.trigger = {id: "in", source: "mail", paused: false};
  await run("toggleTriggerItems(trigger)");
  assert.equal(draws, 2, "one while it reads and one with the items");
  assert.equal(context.openTriggerHistories.size, 0, "the history gives its place");
  const buttons = () => run("triggerItemsNode(trigger)").children[1].children.map((row) => row.children.filter((node) => node.tag === "button"));
  assert.deepEqual(buttons().map((row) => row.length), [1, 1, 1, 0]);
  buttons()[1][0].onclick();
  assert.deepEqual(opened, ["t_1"]);
  await buttons()[2][0].onclick();
  assert.deepEqual(started, [["in", "start", "c"]]);
  buttons()[2][0].onclick();
  assert.deepEqual(opened, ["t_1", "t_9"], "an item that started opens its task");
  context.trigger.paused = true;
  assert.equal(buttons()[0][0].disabled, true);

  await run("toggleTriggerItems(trigger)");
  context.request = async () => { throw new Error("no network"); };
  await run("toggleTriggerItems(trigger)");
  assert.equal(run("triggerItemsNode(trigger)").children[0].textContent, "no network");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/trigger_trial.js")
}

func TestTriggerPassword(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const win = makeWindow();
const {context, $} = win;
const run = (code) => vm.runInContext(code, context);
load(context, process.argv[1]);
context.GoWorkerLogic = {needsMailServer: () => false};
context.errorText = () => "general";
context.mailErrorText = (message) => message === "refused" ? "wrong password" : null;
context.post = (body) => body;
context.loadTriggers = () => {};
const sent = [];
context.request = async (url, body) => { sent.push([url, body]); if (context.failure) throw context.failure; };
const fill = (address, server, password) => { for (const [name, value] of Object.entries({address, server, password, verifier: ""})) $("trigger-" + name).value = value; };
context.trigger = {source: "mail", mail: {address: "me@gmail.com", from: ["a@b.co"]}};

run('triggerForm = {source: "mail", trigger: null}');
fill("me@gmail.com", "", "");
run('syncTriggerMail()');
assert.equal($("trigger-password").required, true, "a new mailbox needs its password");
run('triggerForm = {source: "mail", id: "in", trigger}; syncTriggerMail()');
assert.equal($("trigger-password").required, false, "an edit keeps the password");
fill("me@gmail.com", "imap.other.com", "");
run('syncTriggerMail()');
assert.equal($("trigger-password").required, true, "another server needs it again");

(async () => {
  assert.equal(await run('saveTriggerPassword("in", trigger)'), true);
  assert.deepEqual(sent, [], "an empty password is not sent");
  fill("me@gmail.com", "", "abcd efgh");
  assert.equal(await run('saveTriggerPassword("in", trigger)'), true);
  assert.deepEqual(sent, [["./triggers/in/password", JSON.stringify({password: "abcd efgh"})]]);

  run('triggerForm = {source: "mail", trigger: null}');
  context.failure = {payload: {message: "refused"}};
  assert.equal(await run('saveTriggerPassword("in", trigger)'), false);
  assert.equal(run('triggerForm.id'), "in", "the form goes on with the saved trigger, so trying again adds no second one");
  assert.equal($("trigger-password").required, true);
  assert.equal($("trigger-save").disabled, false);
  assert.match($("trigger-error").textContent, /mail_kept/);
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/trigger_form.js")
}

func TestWebhookPanel(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
const run = (code) => vm.runInContext(code, context);
context.element = (tag, className = "", text = "") => Object.assign(new context.FakeNode(tag), {className, textContent: text});
context.GoWorkerLogic = {webhookExample: (address, key) => address + " " + key};
context.openTriggerHistories = new Set(["in"]);
context.renderWorkflowTriggers = () => {};
context.post = (body) => body;
let settings = 0;
context.openSettings = () => { settings++; };
const sent = [];
let status = {listening: false, addresses: [], triggers: [{id: "in", path: "/hooks/in", has_key: false}]};
context.request = async (url) => { sent.push(url); return url === "./webhooks" ? status : {key: "whsec_new"}; };
load(context, process.argv[1]);
run('renderWebhookState = () => {}');
context.loadTriggers = () => run("loadWebhooks()");
context.trigger = {id: "in", source: "webhook"};
const all = (node) => [node, ...node.children.filter((child) => child.children).flatMap(all)];
const panel = () => all(run("webhookPanelNode(trigger)"));
const texts = () => panel().map((node) => node.textContent).filter(Boolean);
const button = (name) => panel().find((node) => node.tag === "button" && node.textContent === name);

(async () => {
  run("toggleWebhookPanel(trigger)");
  await run("loadWebhooks()");
  assert.equal(context.openTriggerHistories.size, 0, "the history gives its place");
  button("webhooks.open_settings").onclick();
  assert.equal(settings, 1);
  assert.equal(button("webhooks.key_create"), undefined, "nothing to connect while it is off");

  status = {...status, reach: "network", listening: true, addresses: ["https://10.0.0.2:8765", "https://127.0.0.1:8765"], certificate: "PEM"};
  await run("loadWebhooks()");
  assert.ok(texts().includes("https://10.0.0.2:8765/hooks/in"));
  assert.ok(button("webhooks.certificate_copy"));
  await button("webhooks.key_create").onclick();
  assert.equal(sent.at(-2), "./triggers/in/key");
  assert.ok(texts().includes("whsec_new"), "the key shows once it is made");

  status.triggers = [{id: "in", path: "/hooks/in", has_key: true, refused: "wrong_key", refused_at: "x"}];
  run("toggleWebhookPanel(trigger); toggleWebhookPanel(trigger)");
  await run("loadWebhooks()");
  assert.ok(!texts().some((text) => text.includes("whsec_new")), "a closed panel forgets the key");
  assert.ok(texts().some((text) => text.includes("webhooks.refused.wrong_key")));

  sent.length = 0;
  await button("webhooks.key_replace").onclick();
  assert.deepEqual(sent, [], "the first press only asks");
  await button("webhooks.key_replace_confirm").onclick();
  assert.equal(sent[0], "./triggers/in/key");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/webhooks.js")
}

func TestWebhookSettings(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
const run = (code) => vm.runInContext(code, context);
$("webhooks-state").classList = {toggle: () => {}};
context.request = async () => ({reach: "computer", port: 8765, listening: false, error: "port 8765 cannot be opened"});
context.setTimeout = () => {};
vm.runInContext('let currentConfig = null;', context);
load(context, process.argv[1]);
const published = [];
context.publishConfig = async (config, handlers) => { published.push(config); await (context.failure ? handlers.onError(context.failure) : handlers.onPublished({})); };
context.adoptConfig = async (response, config) => { context.next = config; run("currentConfig = next"); };
context.GoWorkerLogic = {withWebhooks: (config, form) => ({webhooks: form.reach ? {reach: form.reach, port: Number(form.port), public_url: form.address} : undefined})};
const save = () => run("saveWebhookSettings({preventDefault() {}})");

(async () => {
  run("openWebhookSettings()");
  assert.equal($("settings-webhooks").hidden, true, "nothing to choose before there is a configuration");
  run("currentConfig = {}; openWebhookSettings()");
  assert.equal($("webhooks-reach").value, "", "off by default");
  assert.equal($("webhooks-outside").hidden, true);

  $("webhooks-reach").value = "outside";
  $("webhooks-port").value = "9000";
  run("syncWebhookSettings()");
  assert.equal($("webhooks-tunnel").textContent, "tailscale funnel 9000");
  await save();
  assert.equal(published.length, 0, "the internet needs the address of the tunnel");
  assert.equal($("webhooks-error").textContent, "webhooks.error.address");

  $("webhooks-reach").value = "computer";
  await save();
  assert.equal(published[0].webhooks.reach, "computer");
  await run("loadWebhooks()");
  assert.match($("webhooks-state").textContent, /webhooks.state.error.*cannot be opened/);

  context.failure = {payload: {code: "CONFIG_INVALID", message: "INVALID_VALUE at webhooks.port: port must be 1024 to 65535"}};
  await save();
  assert.equal($("webhooks-error").textContent, "webhooks.error.port");
  assert.equal($("webhooks-save").disabled, false);
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/webhooks.js")
}

// Leaving a drawer with changes asks first, by its buttons and by Escape. Without changes it just closes.
func TestDrawerAsksBeforeLosingWork(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const cases = [
  ["a button, nothing changed", false, "click", {}, 1, 0],
  ["a button, with changes", true, "click", {}, 0, 1],
  ["Escape, nothing changed", false, "keydown", {key: "Escape"}, 1, 0],
  ["Escape, with changes", true, "keydown", {key: "Escape"}, 0, 1],
  ["the browser asks to close, with changes", true, "cancel", {}, 0, 1],
  ["another key", true, "keydown", {key: "a"}, 0, 0],
  ["Escape that closed a menu", true, "keydown", {key: "Escape", defaultPrevented: true}, 0, 0],
  ["Escape while writing with an input method", true, "keydown", {key: "Escape", isComposing: true}, 0, 0],
];
for (const [name, changed, type, event, wantClosed, wantAsked] of cases) {
  const { context, $, focused } = makeWindow();
  load(context, process.argv[1]);
  const asked = [];
  let closed = 0, prevented = false;
  context.openFlowDialog = (question) => {
    asked.push(question);
    $("flow-dialog-actions").lastChild = new context.FakeNode("stay");
  };
  $("drawer").close = () => { closed += 1; };
  vm.runInContext("(changed) => guardDrawer($('drawer'), () => changed, [$('close')])", context)(changed);
  $(type === "click" ? "close" : "drawer").dispatchEvent({ type, preventDefault: () => { prevented = true; }, ...event });
  assert.deepEqual([closed, asked.length], [wantClosed, wantAsked], name);
  assert.equal(prevented, wantClosed + wantAsked > 0, name + ": the browser does not close it by itself");
  if (!asked.length) continue;
  assert.equal(focused.at(-1).tag, "stay", name + ": Enter keeps the work");
  asked[0].actions[0][2]();
  assert.equal(closed, 1, name + ": discarding closes it");
}
`, "app/ui.js")
}

// A change of language forgets what was drawn, so a running task never keeps the result of another.
func TestLanguageChangeForgetsTheWorkOfAnotherTask(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.request = () => new Promise(() => {});
context.document.getElementById = $;
load(context, process.argv[1], process.argv[2], process.argv[3]);
const run = (code) => vm.runInContext(code, context);
run('renderTaskWork({id: "t_1", status: "succeeded"}, null)');
$("work-section").hidden = false;
$("task-work").children = ["the result of t_1"];
const reset = fs.readFileSync(process.argv[4], "utf8").match(/^  shown\w+Key = .*;$/gm);
assert.ok(reset.length >= 3);
run(reset.join("\n"));
run('renderTaskWork({id: "t_2", status: "running"}, null)');
assert.deepEqual([$("work-section").hidden, $("task-work").children.length], [true, 0]);
`, "app/state.js", "app/ui.js", "app/views/approval.js", "app/main.js")
}

// The palette finds by any words, in any order, without accents. What waits for the person comes first.
func TestPaletteFindsAndRuns(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const did = [];
context.GoWorkerLogic = require(process.argv[1]);
context.label = (status) => status;
context.taskTitle = (task) => task.title;
context.openTask = (id) => did.push(id);
context.openWorkflowEditor = (name) => did.push("edit " + name);
context.openSettings = () => did.push("settings");
context.setTab = (name) => did.push("tab " + name);
context.document.getElementById = $;
load(context, process.argv[2], process.argv[3]);
const run = (code) => vm.runInContext(code, context);
run('var tabNames = ["cockpit"]; currentConfig = {workflows: {"revisión-legal": {}}}; currentSnapshot = {tasks: [{id: "t_1", title: "Exportar a CSV", status: "running"}, {id: "t_2", title: "Revisión del año", status: "awaiting_approval"}]};');
$("palette-list").querySelectorAll = () => [];
for (const id of Array.from({ length: 12 }, (_, i) => "palette-row-" + i)) $(id).scrollIntoView = () => {};
context.element = (tag, className, text = "") => Object.assign(new context.FakeNode(tag), { className, textContent: text, scrollIntoView() {} });
context.icon = () => new context.FakeNode("svg");
const find = (words) => { $("palette-input").value = words; return run("renderPalette()"); };
assert.equal(find("")[0].name, "Revisión del año", "what waits comes first");
const names = (words) => [...find(words).map(({ name }) => name)];
assert.deepEqual(names("REVISION"), ["Revisión del año", "revisión-legal"]);
assert.deepEqual(names("ano revision"), ["Revisión del año"], "in any order, without accents");
assert.deepEqual(names("csv"), ["Exportar a CSV"]);
assert.deepEqual([names("zzz").length, $("palette-empty").hidden], [0, false]);
run("runPalette(paletteCommands()[0])");
run('runPalette(paletteCommands().find(({ group }) => group === "palette.flows"))');
assert.deepEqual(did, ["t_2", "tab workflows", "edit revisión-legal"]);
`, "logic.js", "app/state.js", "app/palette.js")
}

// The last block of JSON of an agent becomes a list of values, with the digits that it wrote.
func TestSplitAnswer(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { splitAnswer } = require(process.argv[1]);
const fence = String.fromCharCode(96).repeat(3);
const block = (json) => fence + "json\n" + json + "\n" + fence;
for (const [name, summary, text, values] of [
  ["only words", "All done.", "All done.", []],
  ["nothing", undefined, "", []],
  ["words and values", "Read it.\n" + block('{"amount":1850.00,"n":-3,"note":"3 chairs, \\"red\\" 1.50","ok":true}') + "\n", "Read it.",
    [["amount", "1850.00"], ["n", "-3"], ["note", '3 chairs, "red" 1.50'], ["ok", true]]],
  ["only values", block('{"kind":"ad"}'), "", [["kind", "ad"]]],
  ["a missing value and a list", block('{"a":null,"b":[1,2]}'), "", [["b", "1, 2"]]],
  ["a block in the middle", block('{"a":1}') + "\nMore words.", block('{"a":1}') + "\nMore words.", []],
  ["broken", "Hi\n" + block('{"a":'), "Hi\n" + block('{"a":'), []],
  ["a list alone", block("[7]"), fence + "json\n[7]\n" + fence, []],
]) assert.deepEqual(splitAnswer(summary), { text, values }, name);
`, "logic.js")
}

// After a decision the next approval opens. A key pressed for the last one does not decide on it.
func TestNextApprovalWaitsForANewKey(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.GoWorkerLogic = require(process.argv[1]);
context.request = () => new Promise(() => {});
context.document.getElementById = $;
Object.assign(context, { checksSignal: () => "", reviewerSignal: () => "", rulesSignal: () => "" });
let now = 1_000_000;
context.Date = class extends Date { static now() { return now; } };
load(context, process.argv[2], process.argv[3], process.argv[4]);
const run = (code) => vm.runInContext(code, context);
const approval = (n) => ({ id: "ap_" + n, task_id: "t_" + n, hash: "h", state: "pending", expires_at: "2030-01-01T00:00:00Z" });
context.state = { tasks: [1, 2].map((n) => ({ id: "t_" + n, status: "awaiting_approval", inputs: { task: "Task " + n } })), approvals: [approval(1), approval(2)] };
context.selectTask = (id) => { context.next = approval(id.slice(2)); run("renderApproval(next)"); };
run("currentSnapshot = state; renderApproval(state.approvals[0])");
const next = run("jumpToNextApproval(state.approvals[0])");
assert.equal(next.id, "t_2");
run('openDecisionMode("approve")');
assert.equal(run("decisionMode"), null, "the key that came with the last decision does nothing");
now += 601;
run('openDecisionMode("approve")');
assert.equal(run("decisionMode"), "approve");
context.next = approval(2);
assert.equal(run("jumpToNextApproval(next)")?.id, "t_1");
run("currentSnapshot.approvals = []");
assert.equal(run("jumpToNextApproval(next)"), null);
`, "logic.js", "app/state.js", "app/ui.js", "app/views/approval.js")
}

// Every script runs in the order of the page without the help of a later one: a missing name there
// leaves the window empty.
func TestScriptsRunInTheOrderOfThePage(t *testing.T) {
	t.Parallel()
	runNode(t, `
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const root = path.dirname(process.argv[1]);
// Anything that a script asks of the page answers with something that it can call, read and set.
const page = () => new Proxy(function () {}, {
  get: (target, name) => {
    if (name === Symbol.toPrimitive) return () => "";
    if (name === Symbol.iterator) return function* () {};
    return target[name] ??= page();
  },
  set: (target, name, value) => { target[name] = value; return true; },
  apply: () => page(),
  construct: () => page(),
  getOwnPropertyDescriptor: (target, name) => Reflect.getOwnPropertyDescriptor(target, name),
});
const context = vm.createContext({
  document: page(), navigator: { platform: "", language: "en" }, localStorage: { getItem: () => null, setItem() {} },
  fetch: () => new Promise(() => {}), setInterval() {}, setTimeout() {}, clearTimeout() {}, addEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }), Notification: page(), Node: page(), CSS: page(), AbortController, URLSearchParams, URL, TextEncoder, structuredClone, console,
});
context.window = context.globalThis = vm.runInContext("this", context);
for (const [, src] of fs.readFileSync(process.argv[1], "utf8").matchAll(/<script defer src="([^"]+)"/g)) {
  vm.runInContext(fs.readFileSync(path.join(root, src), "utf8"), context, { filename: src });
}
vm.runInContext('patchChildren = () => {}; currentSnapshot = { hub: {}, tasks: [], approvals: [], workflows: {} }; renderCockpit()', context);
`, "index.html")
}

// What an agent did stands under the name of its step, and what arrives while the person reads
// above is counted and not scrolled to.
func TestAgentActivity(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.document.getElementById = $;
context.GoWorkerLogic = require(process.argv[1]);
context.timestamp = () => "";
context.formatTime = String;
const list = $("transcript-list");
Object.defineProperty(list, "childElementCount", { get: () => list.children.length });
const audit = $("event-list");
Object.defineProperty(audit, "childElementCount", { get: () => audit.children.length });
Object.assign(list, { scrollHeight: 500, clientHeight: 100, scrollTop: 400 });
load(context, process.argv[2], process.argv[3], process.argv[4]);
const say = (step, text, kind = "agent_message") => ({ kind, at: "2026-01-01T00:00:00Z", data: { step_id: step, text } });
context.first = [say("read", "One"), say("read", "ls", "agent_tool_call"), say("write", "Two")];
const run = (code) => vm.runInContext(code, context);
run("appendEvents(first, true)");
assert.deepEqual(list.children.map((row) => row.className), ["transcript-step", "transcript-entry is-words", "transcript-entry", "transcript-step", "transcript-entry is-words"]);
assert.equal($("transcript-new").hidden, true);
for (const [given, want] of [
  [{command: "go test ./...\nls", description: "Run"}, "go test ./...\nls"],
  [{file_path: "a.go"}, "a.go"],
  [{file_path: "a.go", old: "x\ny", all: true}, "file_path: a.go\nold:\nx\ny\nall: true"],
  [["a"], '["a"]'],
]) assert.equal(context.GoWorkerLogic.toolCallText(JSON.stringify(given)), want);
assert.equal(context.GoWorkerLogic.toolCallText('{"command":"cut'), '{"command":"cut');
context.calls = [say("read", '{"command":"ls -la"}', "agent_tool_call")];
run("appendEvents(calls, true)");
assert.equal(list.children.at(-1).children.at(-1).textContent, "ls -la");
run("appendEvents(first, true)");
list.scrollTop = 100;
context.more = [say("write", "Three"), say("write", "Four")];
run("appendEvents(more)");
assert.equal(list.scrollTop, 100, "the reader stays where they are");
assert.equal(run("unreadEntries"), 2);
assert.equal($("transcript-new").hidden, false);
list.scrollTop = 400;
run("initTranscript()");
list.listeners.scroll();
assert.equal($("transcript-new").hidden, true, "reaching the end clears the count");
run("appendEvents(first, true)");
assert.equal(list.children[0].className, "transcript-step", "another reading starts with its step");
`, "logic.js", "app/state.js", "app/ui.js", "app/views/task.js")
}

// The first steps follow what the person did.
func TestFirstSteps(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { firstSteps } = require(process.argv[1]);
for (const [name, given, want] of [
  ["nothing yet", {}, ""],
  ["a project", { workflows: { w: {} } }, "project"],
  ["a task at work", { workflows: { w: {} }, tasks: [{ status: "running" }] }, "project task"],
  ["a task that ended well", { workflows: { w: {} }, tasks: [{ status: "succeeded" }] }, "project task approve"],
  ["an approved result", { tasks: [{ status: "running" }], approvals: [{ state: "approved" }] }, "project task approve"],
]) assert.equal(firstSteps(given).filter(({ done }) => done).map(({ id }) => id).join(" "), want, name);
`, "logic.js")
}

// An empty change that no check looked at is one reason to decide and not two.
func TestUncheckedResultIsOneReason(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { riskEntries } = require(process.argv[1]);
const empty = "elevated risk: diff: the change is empty";
const keys = (reasons, codes) => riskEntries({ reasons, codes }).map((entry) => entry.key === "autonomy.why.unchecked");
assert.deepEqual(keys([empty, "no check passed", "unconfined"], ["elevated_risk", "check_not_passed", "unconfined"]), [true, false]);
assert.deepEqual(keys([empty], ["elevated_risk"]), [false], "with checks, the empty change is still said");
assert.deepEqual(keys(["no check passed"], ["check_not_passed"]), [false]);
`, "logic.js")
}

// The picker takes in several folders, each once, and keeps what the person types in each card.
func TestProjectPicker(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
class RequestError extends Error { constructor(payload) { super(payload.message); this.payload = payload; } }
const go = { id: "go", name: "Go", check: ["go", "test", "./..."] };
const known = (root, language) => ({ root, name: root.split("/").at(-1), subfolder: false, language, languages: [go] });
const folders = { "/work/api": known("/work/api", "go"), "/work/api/cmd": known("/work/api", "go"), "/old/api": known("/old/api", ""), "/work/web": known("/work/web", "") };
Object.assign(context, {
  RequestError, has: () => true, post: (body) => body, option: (value, text) => ({ value, text }),
  GoWorkerLogic: require(process.argv[1]),
  request: async (url, body) => {
    if (url === "./project/choose") return { paths: context.paths };
    const found = folders[JSON.parse(body).path];
    if (!found) throw new RequestError({ code: "PROJECT_NOT_FOUND" });
    return found;
  },
});
load(context, ...process.argv.slice(2));
const picker = vm.runInContext('projectPicker("pick", { existing: () => ({ web: { root: "/work/web" } }) })', context);
const type = (path) => { $("pick-folder").value = path; return picker.settle(); };
const error = () => $("pick-folder-error").textContent;
const names = () => picker.projects().map(({ name }) => name).join(" ");
(async () => {
  assert.equal($("pick-list").hidden, true);
  assert.equal(await picker.settle(), true, "nothing typed is nothing to correct");
  context.paths = ["/work/api", "/old/api"];
  await $("pick-choose").listeners.click();
  await new Promise(setImmediate);
  assert.equal(names(), "api api-2", "two folders with one name");
  assert.equal(JSON.stringify(picker.projects().map(({ check }) => check)), JSON.stringify([["go", "test", "./..."], null]));
  assert.equal(await type("/work/api/cmd"), false);
  assert.match(error(), /projects.repeated.*\/work\/api/);
  assert.equal(await type("/work/web"), false, "the team has it");
  assert.equal(await type("/nowhere"), false);
  assert.match(error(), /PROJECT_NOT_FOUND/);
  assert.equal($("pick-folder").value, "/nowhere", "what the person typed stays to correct it");
  $("pick-check-1").value = "make test";
  $("pick-check-1").listeners.input();
  picker.render();
  assert.equal($("pick-check-1").value, "make test", "a redraw keeps the words");
  assert.equal(picker.projects()[1].check.join(" "), "make test");
  assert.equal(picker.fail("projects.api-2.check.argv", "no"), true);
  assert.equal(picker.fail("projects.other", "no"), false);
  picker.clear();
  assert.equal(names(), "");
})().catch((failure) => { console.error(failure); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/project_picker.js")
}

// The first screen shows the way of a change, and who does each step once the person chose.
func TestOnboardingMap(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
let drawn = [];
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]),
  pathName: () => "",
  has: () => true,
  flowMap: (steps, { name }) => { drawn = steps.map((step) => name(step).filter(Boolean).join("=")); return new context.FakeNode("div"); },
});
load(context, ...process.argv.slice(2));
const draw = (given) => {
  Object.assign(context, { given });
  vm.runInContext("onboardingStep = given.step; onboardingPicker = { projects: () => given.projects ?? [] }; onboardingMembers = given.members ?? null; renderOnboardingMap();", context);
  return drawn.map((text) => text.replace(/onboarding\.(role|map)\./g, "")).join(" ");
};
const shop = { root: "/work/shop", name: "shop", check: null };
const tested = (check) => ({ ...shop, check });
assert.equal(draw({ step: 1 }), "implementer tests reviewer you=decide", "the promise, before any choice");
assert.equal(draw({ step: 1, projects: [tested(["go", "test", "./..."])] }), "implementer tests=go test ./... reviewer you=decide");
assert.equal(draw({ step: 1, projects: [tested(["go", "test"]), shop] }), "implementer tests=go test reviewer you=decide", "one of two has tests");
assert.equal(draw({ step: 1, projects: [tested(["go", "test"]), tested(["npm", "test"])] }), "implementer tests reviewer you=decide", "each project has its own");
assert.equal(draw({ step: 1, projects: [shop] }), "implementer reviewer you=decide", "a project without tests runs none");
assert.match(draw({ step: 2, projects: [shop] }), /reviewer=onboarding.simulated/);
assert.equal(draw({ step: 2, projects: [shop], members: [{ role: "implementer" }] }), "implementer=onboarding.simulated you=decide", "a team without a reviewer");
`, "logic.js", "app/views/onboarding.js")
}

// Without the daemon the window says whether what it shows is old, and how to start it.
func TestNoticeWithoutConnection(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const classes = { toggle: () => {} };
for (const id of ["load-notice"]) $(id).classList = classes;
vm.runInContext("let connectionError = null, currentSnapshot = null;", context);
load(context, process.argv[1]);
const show = (code) => { vm.runInContext(code + "; renderConnection();", context); return [$("load-notice").hidden, $("load-note").textContent, $("load-command").textContent, $("new-task-button").disabled]; };
assert.deepEqual(show(""), [false, "", "", true], "connecting");
assert.deepEqual(show("connectionError = { payload: { command: 'goworker serve' } }"), [false, "load.retrying", "goworker serve", true], "nothing read yet");
assert.deepEqual(show("currentSnapshot = {}"), [false, "load.stale", "goworker serve", true], "the last state stays on the page");
assert.deepEqual(show("connectionError = null"), [true, "", "", false], "back again");
`, "app/views/hub.js")
}

func TestAgentWordsReadAsText(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
load(context, process.argv[1]);
const flat = (node) => typeof node === "string" ? node : "<" + node.tag + ">" + node.textContent + node.children.map(flat).join("") + "</" + node.tag + ">";
for (const [text, want] of [
  ["Done in \x60a.go\x60.", "<p>Done in <code>a.go</code>.</p>"],
  ["**Fix in \x60a.go\x60:** ok", "<p><strong>Fix in <code>a.go</code>:</strong> ok</p>"],
  ["## Result\n- one\n  * two\n3 - 2", "<p><strong>Result</strong>\n• one\n  • two\n3 - 2</p>"],
  ["a\n\x60\x60\x60go\n- x\n\x60\x60\x60\nb", "<p>a</p><pre>- x\n</pre><p>b</p>"],
  ["2 ** 3 ** 4 and \x60**raw**\x60", "<p>2 ** 3 ** 4 and <code>**raw**</code></p>"],
]) assert.equal(context.proseNode(text).children.map(flat).join(""), want, text);
`, "app/ui.js")
}

// A delivery comes after the end of a task and does not make it longer.
func TestTaskTimeEndsWithTheTask(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.spanText = (ms) => ms / 1000 + "s";
context.cancellableStatuses = new Set(["running"]);
context.waitsToStart = () => false;
context.GoWorkerLogic = { stepPosition: () => ({}), takenPaths: () => ({}) };
vm.runInContext('var shownTaskId = "t_1", currentSnapshot = {tasks: [{id: "t_1", status: "succeeded"}]};', context);
const source = fs.readFileSync(process.argv[1], "utf8");
vm.runInContext(source.slice(source.indexOf("function updateSummaryTimes"), source.indexOf("// detailKinds are")), context);
const at = (second) => new Date(second * 1000).toISOString();
const events = [{kind: "queued", at: at(0)}, {kind: "succeeded", at: at(33)}];
for (const later of [[], [{kind: "delivered", at: at(400)}]]) {
  context.updateSummaryTimes([...events, ...later]);
  assert.match($("task-summary-times").textContent, /task.took.*"33s"/);
}
`, "app/views/task.js")
}
