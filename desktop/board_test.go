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
