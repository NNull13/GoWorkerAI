package main

import (
	"testing"
)

func TestDecisionExplainsRevisionLimit(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
for (const [name, workflow, revisions, max, hint, canRequest] of [
  ["one round left", "implement", 1, 2, undefined, true],
  ["limit reached", "implement", 2, 2, 'approvals.revisions_retry{"retry":"task.retry"}', false],
  ["branch cannot retry", "parallel · branch", 2, 2, "errors.REVISION_LIMIT", false],
  ["revisions not offered", "implement", 0, 0, undefined, false],
]) {
  const { context, $ } = makeWindow();
  context.GoWorkerLogic = logic;
  context.request = () => new Promise(() => {});
  Object.assign(context, { checksSignal: () => "", reviewerSignal: () => "", rulesSignal: () => "" });
  load(context, process.argv[2], process.argv[3]);
  context.task = { id: "t_1", workflow };
  context.approval = { id: "ap_1", task_id: "t_1", hash: "h1", state: "pending", revisions, max_revisions: max, expires_at: "2030-01-01T00:00:00Z" };
  vm.runInContext('let activeApproval = null, shownApprovalKey = null, currentSnapshot = {tasks: [task]}; renderApproval(approval)', context);
  const panel = $("decision-panel");
  assert.equal(panel.children.find((child) => child.className === "decision-why-person")?.textContent, hint, name + ": limit hint");
  assert.equal(panel.children[0].children[1].children.some((child) => child.dataset.mode === "changes"), canRequest, name + ": request changes button");
}
`, "logic.js", "app/ui.js", "app/views/approval.js")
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

// The words of a decision come back after another task was read, and after a reload, until the
// decision is sent or cancelled.
func TestUnsentDecisionStaysWithItsApproval(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
const stored = new Map();
const approval = (n) => ({ id: "ap_" + n, task_id: "t_" + n, hash: "h", state: "pending", revisions: 0, max_revisions: 2, subject: {}, expires_at: "2030-01-01T00:00:00Z" });
function open() {
  const { context, $ } = makeWindow();
  Object.assign(context, {
    GoWorkerLogic: logic, checksSignal: () => "", reviewerSignal: () => "", rulesSignal: () => "", post: (body) => body,
    request: (url) => url.endsWith("/request-changes") ? Promise.resolve({}) : new Promise(() => {}),
    sessionStorage: { getItem: (key) => stored.get(key) ?? null, setItem: (key, value) => { stored.set(key, value); }, removeItem: (key) => { stored.delete(key); } },
    one: approval(1), two: approval(2),
  });
  context.document.getElementById = $;
  load(context, ...process.argv.slice(2));
  const run = (code) => vm.runInContext(code, context);
  run("currentSnapshot = { tasks: [], approvals: [] }; renderApproval(one)");
  const find = (node, id) => node.id === id ? node : (node.children ?? []).map((child) => find(child, id)).find(Boolean);
  // The panel makes its form anew for each approval.
  const dom = (id) => find($("decision-panel"), id) ?? $(id);
  context.document.getElementById = dom;
  return { run, text: () => dom("decision-text") };
}
(async () => {
  const first = open();
  first.run('openDecisionMode("changes")');
  first.text().value = "say Buenas";
  first.text().dispatchEvent(new Event("input"));
  first.run("renderApproval(two)");
  assert.equal(first.run("decisionMode"), null, "another approval starts clean");
  first.run("renderApproval(one)");
  assert.equal(first.text().value, "say Buenas");
  for (const time of ["first", "second"]) {
    const again = open();
    again.run("shownApprovalKey = null; decisionMode = null; renderApproval(one)");
    assert.equal(again.text().value, "say Buenas", time + " reload");
    assert.equal(again.run("decisionMode"), "changes", time + " reload");
  }
  const last = open();
  last.run("shownApprovalKey = null; decisionMode = null; renderApproval(one)");
  await last.run("submitDecision(one)");
  assert.equal(stored.size, 0, "a sent decision leaves nothing");
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/state.js", "app/ui.js", "app/views/approval.js")
}

// decisionScript loads the approval view with stubs for the window around it and
// runs each case: it sends a decision, lets the person act, then answers the request.
const decisionScript = `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const logic = require(process.argv[1]);
const source = fs.readFileSync(process.argv[2], "utf8");

function openView() {
  const dom = {"decision-text": {value: ""}, "decision-confirm": {disabled: false}};
  const view = vm.createContext({GoWorkerLogic: logic, t: (key) => key, tn: (key) => key, $: (id) => dom[id], calls: [], selected: [], waiting: []});
  vm.runInContext(` + "`" + `
    let activeApproval = null, activeTab = "work", selectedTaskId = "t_1", taskEvents = new Map();
    const currentSnapshot = {
      tasks: [{id: "t_1"}, {id: "t_2"}, {id: "t_3"}],
      approvals: ["1", "2", "3"].map((n) => ({id: "ap_" + n, task_id: "t_" + n, state: "pending"})),
    };
    const post = (body) => ({method: "POST", body});
    const setFeedback = () => {};
    const storedDrafts = () => ({}), storeDrafts = () => {};
    const errorText = () => "failed";
    const selectTask = (id) => selected.push(id);
    const request = (url) => new Promise((resolve) => { calls.push(url); waiting.push(resolve); });
  ` + "`" + `, view);
  vm.runInContext(source, view);
  vm.runInContext('decisionMode = "approve"', view);
  return view;
}

const approval = {id: "ap_1", task_id: "t_1", hash: "h"};
const cases = [
  ["one send", () => {}, 1, ["t_2"]],
  ["a shortcut pressed twice", (view) => { view.again = view.submitDecision(approval); }, 1, ["t_2"]],
  ["moved to another task", (view) => vm.runInContext('selectedTaskId = "t_3"', view), 1, []],
  ["moved to another tab", (view) => vm.runInContext('activeTab = "cockpit"', view), 1, []],
];
(async () => {
  for (const [name, act, requests, selected] of cases) {
    const view = openView();
    const first = view.submitDecision(approval);
    act(view);
    for (const answer of view.waiting) answer({accepted: true});
    await Promise.all([first, view.again]);
    assert.equal(view.calls.length, requests, name + ": requests");
    assert.deepEqual(view.selected, selected, name + ": task opened after the answer");
    assert.equal(view.$("decision-confirm").disabled, false, name + ": button free again");
  }
})().catch((error) => { console.error(error); process.exit(1); });
`

// A decision is sent once, even when the keyboard shortcut repeats while the button is
// disabled, and its answer moves the person to the next approval only if they are still
// looking at the task that was decided.
func TestDecisionIsSentOnceAndKeepsThePersonWhereTheyAre(t *testing.T) {
	t.Parallel()
	runNode(t, decisionScript, "logic.js", "app/views/approval.js")
}

// A task that only sent work says that the changes are in the tasks that did it.
func TestChangesOfSentWork(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
load(context, ...process.argv.slice(1));
const done = { delivery: { branch: "goworker/t_2" } };
for (const [name, batches, work, want] of [
  ["the sent tasks have changes", [{ tasks: [{}, done] }], {}, "review.changes_in_sent"],
  ["they changed nothing", [{ tasks: [{}] }], {}, undefined],
  ["branches bring theirs", [{ branches: ["a"], tasks: [done] }], {}, undefined],
  ["it sent nothing", [], {}, undefined],
  ["the change cannot be read", [{ tasks: [done] }], { diff_unavailable: true }, "review.diff_unavailable"],
]) {
  Object.assign(context, { sentBatchesOf: () => batches, work, parent: context.element("div"), renderWords() {} });
  assert.equal(vm.runInContext("renderWork(parent, work, {})", context), Boolean(want), name);
  assert.equal(context.parent.children[0]?.textContent, want, name);
}
Object.assign(context, { work: {}, parent: context.element("div") });
assert.equal(vm.runInContext("renderWork(parent, work, undefined)", context), false, "a task that the window does not know");
`, "app/ui.js", "app/views/approval.js")
}

// A task that waits for a usage limit can go on before it ends, once the published configuration changed.
func TestLimitBannerOffersTheNewConfiguration(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
for (const [name, reason, active, hint, button] of [
  ["same configuration", "provider_limit", "r1", "task.banner.paused_sooner", "ada"],
  ["new configuration", "provider_limit", "r2", "task.banner.paused_changed", "./tasks/t_1/repin"],
  ["spent budget", "budget", "r2", undefined, undefined],
]) {
  const { context, $ } = makeWindow();
  const sent = [];
  const events = new Map([["t_1", [{ kind: "member_assigned", data: { member: "ada" } }]]]);
  Object.assign(context, { GoWorkerLogic: logic, taskEvents: events, icon: () => context.element("span"), loadTeam() {}, openTeamDrawer: (name) => sent.push(name), sendAction: (path) => sent.push(path), setInterval: () => 1, clearInterval() {}, timestamp: () => "", formatDate: () => "" });
  load(context, process.argv[2], process.argv[3]);
  context.task = { id: "t_1", status: "paused", reason, revision: "r1" };
  context.active = active;
  vm.runInContext("var quotaCountdownTimer = null, currentSnapshot = {hub: {revision: active}}; renderStopBanner(task)", context);
  const [stack, action] = $("task-stop-banner").children;
  const text = stack.children[1];
  assert.equal(text?.textContent, hint, name);
  Promise.resolve(action?.onclick()).then(() => assert.equal(sent[0], button, name));
}

`, "logic.js", "app/ui.js", "app/views/task.js")
}

// A task that never changed a file has no section for its change, before or after its decision.
func TestTaskWithoutChangesHidesTheirSection(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
(async () => {
  for (const [name, work, status, hidden] of [
    ["only actions", {}, "succeeded", true],
    ["only words", { summary: "done" }, "succeeded", true],
    ["a pruned change", { diff_unavailable: true }, "succeeded", false],
    ["a failed read", null, "succeeded", false],
  ]) {
    const { context, $ } = makeWindow();
    load(context, ...process.argv.slice(1));
    Object.assign(context, {
      renderWords() {}, rememberApprovalChanges() {}, setDecisionChecks() {}, sentBatchesOf: () => [], retryButton: () => "",
      request: async () => { if (!work) throw Error(); return { ...work, approval: { task_id: "t_1", state: "approved" } }; },
      review: context.element("div"), task: { id: "t_1", status, delivery: work?.diff_unavailable && {} },
    });
    context.errorText = () => "failed";
    context.review.isConnected = true;
    vm.runInContext('var currentSnapshot = { tasks: [] }, activeApproval = { id: "a" }, shownApprovalKey = "a", shownWorkKey = "w"', context);
    await vm.runInContext('loadApprovalReview("a", review)', context);
    assert.equal($("approval-section").hidden, hidden, name + ": approval");
    $("work-section").hidden = true;
    await vm.runInContext('loadTaskWork(task, "w")', context);
    assert.equal($("work-section").hidden, hidden, name + ": ended");
    if (!work) {
      assert.equal($("task-work").children[0].textContent, "failed");
      context.request = async () => ({});
      await vm.runInContext('loadTaskWork(task, "w")', context);
      assert.equal($("work-section").hidden, true, "empty retry hides the section");
      assert.equal($("task-work").children.length, 0, "empty retry clears the error");
    }
  }
})().catch((error) => { console.error(error); process.exitCode = 1; });
`, "app/ui.js", "app/views/approval.js")
}

func TestFailedStepShowsOnlyAvailableOutput(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
(async () => {
  for (const [reply, agent, count] of [
    [{}, false, 0], [{status: "failed"}, false, 0],
    [{status: "failed", unavailable: true}, false, 1],
    [{status: "failed", output: "failure"}, false, 2],
    [{status: "failed", output: "failure"}, true, 1],
    [null, false, 1],
  ]) {
    const {context} = makeWindow();
    Object.assign(context, {GoWorkerLogic: require(process.argv[1]), request: async () => { if (!reply) throw Error(); return reply; }});
    load(context, process.argv[2], process.argv[3]);
    context.errorText = () => "failed";
    context.detail = context.element("div");
    await vm.runInContext('loadFailedStep("t", detail, ' + agent + ')', context);
    assert.equal(context.detail.children.length, count);
  }
})().catch((error) => { console.error(error); process.exitCode = 1; });
`, "logic.js", "app/ui.js", "app/views/approval.js")
}

func TestApprovalEvidenceRedrawAndStaleResponse(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
(async () => {
  const {context, $} = makeWindow();
  Object.assign(context, {rememberApprovalChanges() {}, setDecisionChecks() {}, renderWork() {}, appendField() {}, currentSnapshot: {tasks: []}});
  load(context, process.argv[1], process.argv[2]);
  Object.assign(context, {rememberApprovalChanges() {}, setDecisionChecks() {}, renderWork() {}, appendField() {}});
  vm.runInContext('let activeApproval = {id:"a"}, shownApprovalKey = "a/1";', context);
  context.review = context.element("div");
  context.review.isConnected = true;
  const result = {approval: {task_id:"t", state:"approved", subject:{evidence:[{step:"check", log:"log"}]}}};
  context.request = async () => result;
  await vm.runInContext('loadApprovalReview("a", review)', context);
  assert.equal($("approval-evidence").children.length, 1);
  assert.equal(context.review.children.length, 0);
  await vm.runInContext('loadApprovalReview("a", review)', context);
  assert.equal($("approval-evidence").children.length, 1);
  let resolve;
  context.request = () => new Promise(r => { resolve = r; });
  const pending = vm.runInContext('loadApprovalReview("a", review)', context);
  vm.runInContext('shownApprovalKey = "b/1"; activeApproval = {id:"b"}', context);
  $("approval-evidence").replaceChildren();
  resolve(result);
  await pending;
  assert.equal($("approval-evidence").children.length, 0);
})().catch(error => { console.error(error); process.exitCode = 1; });
`, "app/ui.js", "app/views/approval.js")
}
