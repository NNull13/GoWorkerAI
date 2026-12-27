package main

import "testing"

func TestCalmStrip(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
const now = Date.parse("2026-12-26T15:00Z");
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), currentSnapshot: {hub: {}, tasks: []}, currentInbox: {items: []},
  currentMembers: [], activeTab: "cockpit", providerName: String, clockTime: () => "16:00",
  taskTitle: ({ id }) => id,
});
load(context, ...process.argv.slice(2));
const healthy = {id: "codex", members: ["reviewer"], windows: [{at: now + 1000}]};
const exhausted = {...healthy, exhausted: true, renewsAt: new Date(now + 3600000).toISOString()};
const queued = {id: "queued", status: "queued", seq: 1};
for (const [name, tasks, gauges, detail] of [
  ["nothing", [], [], ""],
  ["normal renewal", [], [healthy], ""],
  ["provider renewal already shown in its card", [], [exhausted], ""],
  ["unknown renewal", [], [{...exhausted, renewsAt: null}], ""],
  ["next queued task", [queued], [healthy], 'cockpit.calm.next{"title":"queued"}'],
  ["renewal already shown in the crew", [{status: "paused", resume_at: exhausted.renewsAt}], [exhausted], ""],
  ["paused task shown in crew", [{status: "paused", resume_at: exhausted.renewsAt}], [], ""],
]) {
  context.currentSnapshot.tasks = tasks;
  const status = context.renderStatus({}, gauges, now);
  assert.equal(context.calmWords(status).join("|"), "cockpit.calm.clear|" + detail, name);
}
context.currentInbox = null;
assert.equal(context.calmWords({}).join("|"), "load.connecting|");
`, "logic.js", "app/views/status.js", "app/views/attention.js")
}
