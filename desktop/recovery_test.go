package main

import "testing"

// Only a recovery decision takes a task out of the banner: not a note, and not its age.
func TestRecoveryBannerListsRetainedTasks(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
Object.assign(context, {GoWorkerLogic: require(process.argv[1]), language: "en", recoveryKey: "", currentInbox: null, pendingRecoveryConfirm: null, pendingForceConfirm: false,
  element: (tag, className, text) => Object.assign(new context.FakeNode(tag), {className, textContent: text}),
  taskTitle: (task) => context.GoWorkerLogic.taskTitle(task), reasonText: (reason) => reason});
load(context, process.argv[2]);
const tasks = [{id: "t_1", workflow: "dev", status: "interrupted", handled: true, superseded: true}, {id: "t_2", workflow: "dev", status: "interrupted"}];
const ids = () => $("recovery-list").children.map((row) => row.children[0].children[0].textContent);
for (const [name, hub, title, want] of [
  ["retained and handled", {retained: ["t_1"]}, "recovery.task_title", ["t_1"]],
  ["retained, not in the page", {retained: ["t_0"]}, "recovery.task_title", ["t_0"]],
  ["held and retained", {held: [{project: "app", tasks: ["t_2"]}], retained: ["t_1"]}, "recovery.held_title", ["t_2", "t_1"]],
]) {
  context.renderRecoveryBanner({tasks, hub: {held: [], ...hub}});
  assert.equal($("recovery-banner").hidden, false, name);
  assert.equal($("recovery-title").textContent, title, name);
  assert.deepEqual(ids(), want, name);
}
// The buttons are what the daemon allows, also for a task that the page does not have.
const buttons = () => $("recovery-list").children.map((row) => row.children[1].children.map((button) => button.textContent.replace("recovery.", "")));
const hub = {held: [], retained: ["t_0", "t_1"]};
context.renderRecoveryBanner({tasks, hub});
assert.deepEqual(buttons(), [[], []], "nothing is offered before the inbox is read");
const item = (id, ...actions) => ({kind: "failure", task_id: id, retained: true, next_actions: actions.map((action) => "goworker recover " + action + " " + id)});
context.currentInbox = {items: [item("t_0", "show", "keep", "discard"), item("t_1", "show", "retry", "keep", "discard")]};
context.renderRecoveryBanner({tasks, hub});
assert.deepEqual(buttons(), [["keep", "discard"], ["retry", "keep", "discard"]]);
// Reading the inbox draws the banner again.
Object.assign(context, {currentSnapshot: {tasks, hub}, cockpitSoon() {}, storedChoice: () => null, renderBoard() {}, refreshTeamActivity() {},
  request: async () => ({items: [item("t_0", "show", "retry", "keep", "discard"), item("t_1", "show", "keep", "discard")]})});
load(context, process.argv[3]);
context.loadInbox().then(() => {
  assert.deepEqual(buttons(), [["retry", "keep", "discard"], ["keep", "discard"]]);
  context.renderRecoveryBanner({tasks, hub: {held: []}});
  assert.equal($("recovery-banner").hidden, true, "a recovered task leaves the banner");
});
`, "logic.js", "app/views/recovery.js", "app/views/cockpit.js")
}
