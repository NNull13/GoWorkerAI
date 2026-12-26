package main

import "testing"

func TestFirstMembersBringTheirWorkflowButNoGrant(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
context.GoWorkerLogic = logic;
context.setRadioValue = () => {};
context.refreshDrawerChips = () => {};
load(context, process.argv[2]);
const run = (source) => vm.runInContext(source, context);
const shop = { name: "shop", root: "/work/shop" };
for (const [projects, role, workflow] of [
  [[], "coordinator", ""], [[], "implementer", ""], [[], "designer", ""], [[], "reviewer", ""],
  [[shop], "coordinator", ""], [[shop], "implementer", "implement"], [[shop], "designer", "design"], [[shop], "reviewer", "review-pr"],
]) {
  const name = role + " on " + projects.length;
  const empty = logic.starterManifest({ projects, start: "empty" });
  context.currentConfig = empty;
  context.teamDrawerState = { isNew: true, filled: {} };
  context.role = role;
  $("member-workflow").checked = true;
  run('chooseMemberRole(role)');
  assert.equal($("member-tools").value, "", name);
  assert.equal($("member-workflow-row").hidden, !workflow, name);
  context.added = logic.applyMemberEdit(empty, { isNew: true, name: role, role: logic.roleName(role), adapter: "fake" });
  const config = run("withMemberWorkflow(added, role)");
  assert.deepEqual(Object.keys(config.workflows ?? {}), workflow ? [workflow] : [], name);
  assert.equal(config.tools, undefined, name);
  $("member-workflow").checked = false;
  assert.equal(run("withMemberWorkflow(added, role)"), context.added, name + ", left out");
}
`, "logic.js", "app/views/member_role.js")
}
