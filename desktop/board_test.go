package main

import (
	"testing"
)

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
  context.daemonLive = () => true;
  win.asked = [];
  context.request = async (url) => {
    win.asked.push(url);
    if (!url.endsWith("/t_new")) throw new Error("not found");
    return {id: "t_new"};
  };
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

// A task that the list lacks is read by its ID, also when the list has no older page.
(async () => {
  const late = openWindow("work");
  late.run('openTask("t_new")');
  await new Promise(setImmediate);
  assert.deepEqual(late.asked, ["./tasks/t_new"]);
  same(late.at(), ["work", "t_new", 0]);
  late.context.daemonLive = () => false;
  late.run('openTask("t_other")');
  assert.equal(late.asked.length, 1, "nothing is asked while the daemon is away");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/board.js")
}

func TestBoardRowStatesWithoutInbox(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), storedChoice: () => "", icon: (name) => ({name}),
  has: () => true,
});
load(context, process.argv[2], process.argv[3], process.argv[4]);
vm.runInContext('let currentSnapshot = {workflows: {}}', context);
for (const [group, task, word, glyph, tone] of [
  ["working", {status: "awaiting_approval"}, "status.awaiting_approval", "approval", "amber"],
  ["working", {status: "paused", reason: "provider_limit"}, "status.paused", "pause", "amber"],
  ["queued", {status: "ready"}, "status.queued", "schedule", "neutral"],
  ["done", {status: "interrupted"}, "status.interrupted", "failed", "red"],
  ["done", {status: "failed", handled: true}, "outcome.failed", "failed", "neutral"],
  ["done", {status: "cancelled"}, "outcome.cancelled", "stop", "neutral"],
  ["done", {status: "succeeded", integration: {state: "failed"}}, "delivery.failed", "failed", "red"],
]) {
  context.task = {id: "t", ...task};
  const cell = vm.runInContext('boardRowState(' + JSON.stringify(group) + ', task, null, [])', context);
  const state = cell.children[0];
  assert.equal(state.children[1].textContent, word, word);
  assert.equal(state.children[0].name, glyph, word);
  assert.ok(state.className.includes("tone-" + tone), word);
}
`, "logic.js", "app/ui.js", "app/views/relay.js", "app/views/board.js")
}

func TestBoardGroupsAndFinishedFold(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
let choice = "";
Object.assign(context, {storedChoice: () => choice, storeChoice: (_, value) => { choice = value; }, icon: (name) => ({name})});
load(context, process.argv[1], process.argv[2]);
context.storeChoice = (_, value) => { choice = value; };
vm.runInContext('renderBoard = () => {}', context);
assert.deepEqual(Array.from(vm.runInContext('boardColumnOrder', context)), ["queued", "working", "needs", "done"]);
for (const name of ["queued", "working", "needs"]) {
  context.name = name;
  const heading = vm.runInContext('boardHeading(name, 2, true)', context);
  assert.equal(heading.children[0].textContent, "work.board." + name);
  assert.equal(heading.children.length, 2);
}

assert.equal(vm.runInContext('boardHeading("done", 2)', context).children.length, 2, "nothing more to see");
const toggle = vm.runInContext('boardHeading("done", 9, true)', context).children[2];
assert.equal(toggle.attributes["aria-expanded"], "false");
assert.equal(toggle.textContent, "work.board.show_all");
toggle.onclick();
assert.equal(choice, "open");
const open = vm.runInContext('boardHeading("done", 9, true)', context).children[2];
assert.equal(open.textContent, "work.board.show_less");
open.onclick();
assert.equal(choice, "");
`, "app/ui.js", "app/views/board.js")
}

func TestBoardFocusAndOpenRow(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
Object.assign(context, {storedChoice: () => "", icon: (name) => ({name}), CSS: {escape: String}, setTab: () => {}, openTask: (id) => { context.opened = id; }});
load(context, process.argv[1], process.argv[2]);
context.openTask = (id) => { context.opened = id; };
vm.runInContext('let filterProject = "p";', context);
const row = new context.FakeNode("button");
const column = {querySelector: (selector) => selector.includes('present') ? row : null};
$("work-board").querySelector = () => column;
vm.runInContext('openBoardGroup("needs", ["missing", "present"])', context);
assert.equal(focused.at(-1), row);
vm.runInContext('openBoardGroup("needs", ["missing"])', context);
assert.equal(focused.at(-1), $("board-heading-needs"));
Object.assign(context, {currentSnapshot: {tasks: []}, currentMembers: [], taskTitle: () => "Task",
  boardCardState: () => ({line: new context.FakeNode("div"), tone: "tone-blue"}),
  GoWorkerLogic: {taskProjects: () => [], taskOrigin: () => ({kind: "operator"}), taskRuns: () => [], taskPips: () => ["done", "now", ""], stepCount: () => 3}});
vm.runInContext('boardCardWho = () => "ada"', context);
const card = vm.runInContext('boardCard("queued", {id:"t"}, {children:[]}, null)', context);
assert.equal(card.tag, "article");
assert.equal(card.dataset.task, "t");
const [state, title, steps, menu] = card.children;
assert.equal(title.className, "board-card-title");
assert.deepEqual(Array.from(steps.children[0].children, (pip) => pip.className || ""), ["is-done", "is-now", ""]);
assert.equal(steps.children[1].textContent, "ada");
assert.equal(menu.className, "board-card-menu");
assert.equal(menu.attributes["aria-haspopup"], "menu");
assert.equal(menu.attributes["aria-expanded"], "false");
title.onclick();
assert.equal(context.opened, "t");
`, "app/ui.js", "app/views/board.js")
}

func TestBoardPips(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const {taskPips} = require(process.argv[1]);
const runs = (...states) => states.map((state, step) => ({step, state}));
assert.deepEqual(taskPips(runs("live"), "running"), ["now"]);
assert.deepEqual(taskPips(runs("done", "live", "todo"), "running"), ["done", "now", ""]);
assert.deepEqual(taskPips(runs("done", "done", "done", "done", "done", "live", "todo", "todo"), "running"), ["done", "done", "done", "done", "done", ""]);
assert.deepEqual(taskPips(runs("failed"), "failed", 3), ["now", "", ""]);
assert.deepEqual(taskPips([], "succeeded", 2), ["done", "done"]);
// A step that runs again counts once, as it is now.
assert.deepEqual(taskPips([{step: 0, state: "back"}, {step: 1, state: "done"}, {step: 0, state: "live"}], "running"), ["now", "done"]);
`, "logic.js")
}

func TestTimelineRows(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const {timelineRows} = require(process.argv[1]);
const hour = 3600000, now = Date.parse("2026-12-26T12:00:00Z");
const at = (hours) => new Date(now - hours * hour).toISOString();
const events = new Map([
  ["a", [{seq: 1, kind: "queued", at: at(3)}, {seq: 2, kind: "member_assigned", step: 0, at: at(2), data: {member: "ada"}}, {seq: 3, kind: "awaiting_approval", at: at(1)}]],
  ["b", [{seq: 4, kind: "member_assigned", step: 0, at: at(5), data: {member: "bo"}}, {seq: 5, kind: "failed", at: at(4)}]],
]);
const tasks = [{id: "b", status: "failed"}, {id: "a", status: "awaiting_approval"}, {id: "c", status: "running"}];
const data = timelineRows({tasks, eventsByTask: events, workflows: {}, members: [], nowMs: now, rangeMs: 6 * hour});
assert.deepEqual(data.rows.map((row) => row.taskId), ["a", "b"], "a task without events has no row");
assert.deepEqual(data.rows[0].spans.map((span) => [span.kind, span.who, (now - span.from) / hour, (now - span.to) / hour]), [["w", "", 3, 2], ["blue", "ada", 2, 1], ["you", "", 1, 0]]);
assert.deepEqual(data.rows[1].spans.map((span) => span.kind), ["blue", "red"]);
assert.equal(data.running, 0);
assert.equal(data.partial, true);
assert.equal(timelineRows({tasks: [tasks[0]], eventsByTask: events, nowMs: now, rangeMs: hour}).rows.length, 0);
`, "logic.js")
}

// The board says why tasks are still pending when their project has no place left, and links to
// the tasks that take the places.
func TestBoardNamesWhoFillsAProject(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, calls} = makeWindow();
Object.assign(context, {storedChoice: () => "", tn: (key, params) => key + JSON.stringify(params)});
load(context, process.argv[1], process.argv[2], process.argv[3]);
vm.runInContext('openTask = (id) => calls.push(id); taskTitle = (task) => task.title; let currentSnapshot = {tasks: [{id: "t_1", title: "One"}, {id: "t_2", title: "Two"}, {id: "t_3", title: "Three"}]}', context);
const toggled = [];
vm.runInContext('FakeNode', context).prototype.classList = {toggle: (...args) => toggled.push(args)};
const draw = (full) => {
  context.full = {project: "shop", max_parallel: 2, waiting: 4, ...full};
  return vm.runInContext("fullProjectLine(full)", context).children;
};

const mixed = draw({tasks: ["t_1", "t_2"], awaiting_approval: ["t_2"]});
assert.deepEqual(mixed.map((node) => node.textContent), ['queue.full{"count":4,"project":"shop"}', 'queue.full_approval{"count":1}', "Two", 'queue.full_other{"count":1}', "One"]);
mixed[2].onclick();
assert.deepEqual(calls, ["t_2"]);

const busy = draw({tasks: ["t_3"], awaiting_approval: []});
assert.deepEqual(busy.map((node) => node.textContent), ['queue.full{"count":4,"project":"shop"}', 'queue.full_other{"count":1}', "Three"]);
assert.deepEqual(toggled, [["is-yours", true], ["is-yours", false]]);

// The list of tasks is older than the status of the hub: a task that it lacks keeps its link.
const late = draw({tasks: ["t_1", "t_new"], awaiting_approval: ["t_1", "t_new"]});
assert.deepEqual(late.map((node) => node.textContent), ['queue.full{"count":4,"project":"shop"}', 'queue.full_approval{"count":2}', "One", "t_new"]);
late[3].onclick();
assert.deepEqual(calls, ["t_2", "t_new"]);
`, "app/ui.js", "app/views/task.js", "app/views/board.js")
}
