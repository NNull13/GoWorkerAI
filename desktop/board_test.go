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
assert.deepEqual(Array.from(vm.runInContext('boardColumnOrder', context)), ["needs", "working", "queued", "done"]);
for (const name of ["needs", "working", "queued"]) {
  context.name = name;
  const heading = vm.runInContext('boardHeading(name, 2)', context);
  assert.equal(heading.children[0].textContent, "work.board." + name);
}

const heading = vm.runInContext('boardHeading("done", 2)', context);
const toggle = heading.children[0];
assert.equal(toggle.attributes["aria-expanded"], "false");
assert.equal(toggle.children[1].textContent, "work.board.done");
toggle.onclick();
assert.equal(choice, "open");
assert.equal(vm.runInContext('boardHeading("done", 2)', context).children[0].attributes["aria-expanded"], "true");
toggle.onclick();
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
Object.assign(context, {currentSnapshot: {tasks: []}, currentMembers: [], taskTitle: () => "Task", boardRowState: () => row,
  GoWorkerLogic: {taskProjects: () => [], taskOrigin: () => ({kind: "operator"}), taskRuns: () => []}});
const card = vm.runInContext('boardCard("queued", {id:"t"}, {children:[]}, null)', context);
assert.equal(card.tag, "button");
assert.equal(card.type, "button");
card.onclick();
assert.equal(context.opened, "t");
`, "app/ui.js", "app/views/board.js")
}
