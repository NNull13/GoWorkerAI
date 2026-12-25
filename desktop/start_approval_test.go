package main

import "testing"

func TestStartApprovalInTheWindow(t *testing.T) {
	t.Parallel()
	runNode(t, decidingSteps+decisionPage+`
const waiting = (id, extra = {}) => ({id, seq: Number(id.slice(2)), workflow: "intake", project: "app", status: "paused", reason: "start_approval", inputs: {task: "Task " + id}, ...extra});

// The page of the task asks, with the task that created it.
const { context, $, calls } = decisionPage("en");
Object.assign(context, {
  actionsSending: new Set(), selectedTaskId: "t_2", connectionError: null, daemonLive: () => true, refreshState() {}, renderBoard() {}, queueMicrotask() {},
  taskTitle: (task) => task.inputs.task, workflowName: (id) => id,
  sendAction: async (...args) => { calls.push(JSON.parse(JSON.stringify(args.slice(0, 2)))); return true; },
});
const parent = {id: "t_1", seq: 1, workflow: "goal", project: "app", status: "waiting", inputs: {task: "The goal"}};
context.currentSnapshot.tasks = [parent, waiting("t_2", {parent_id: "t_1"}), waiting("t_3")];
context.renderPathPanel(context.currentSnapshot.tasks[1]);
assert.match(text($("path-panel")), /Should this task start\?It was created by: The goal\./);
context.renderPathPanel(context.currentSnapshot.tasks[2]);
assert.match(text($("path-panel")), /You did not create it yourself/);

// The board lists what waits, oldest first, and answers all of it at once.
context.currentSnapshot.hub = {start_approval: true};
context.renderStartApproval(context.currentSnapshot.tasks);
assert.equal($("start-approval").checked, true);
assert.equal($("start-waiting").hidden, false);
const [head, list] = $("start-waiting").children;
assert.match(text(head), /2 tasks wait for your approval to start/);
assert.deepEqual(list.children.map((row) => row.dataset.key), ["t_2", "t_3"]);
(async () => {
  await head.children[1].onclick();
  assert.deepEqual(calls, ["t_2", "t_3"].map((id) => ["./tasks/" + id + "/start", {decision: "approve"}]));
  $("start-approval").checked = false;
  await $("start-approval").onchange();
  assert.deepEqual(calls.at(-1), ["./start-approval", {on: false}]);
  context.renderStartApproval([parent]);
  assert.equal($("start-waiting").hidden, true);
})().catch((error) => { console.error(error); process.exitCode = 1; });
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js", "app/views/start_approval.js")
}

func TestCockpitLeadsToATaskThatWaitsToStart(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const waiting = {id: "t_2", workflow: "intake", project: "app", status: "paused", reason: "start_approval"};
const [alert] = logic.cockpitAlerts({tasks: [waiting], inbox: {items: [{kind: "paused", task_id: "t_2", reason: "start_approval", next_actions: ["goworker approve t_2", 'goworker reject t_2 --reason "..."']}]}});
assert.equal(alert.kind, "start_approval");
assert.deepEqual(alert.actions.map(({ kind }) => kind), ["start"]);
`, "logic.js")
}
