package main

import "testing"

func TestAddingMemberToEmptyTeamDoesNotAddWorkflowOrGrant(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
context.GoWorkerLogic = logic;
context.setRadioValue = () => {};
context.refreshDrawerChips = () => {};
load(context, process.argv[2]);
const run = (source) => vm.runInContext(source, context);
for (const projects of [[], [{ name: "shop", root: "/work/shop" }]]) {
  const empty = logic.starterManifest({ projects, start: "empty" });
  for (const role of logic.STANDARD_ROLES) {
    context.currentConfig = empty;
    context.teamDrawerState = { isNew: true, filled: {} };
    context.role = role;
    run('chooseMemberRole(role)');
    assert.equal($("member-tools").value, "", role);
    assert.equal($("member-workflow-row").hidden, true, role);
    context.added = logic.applyMemberEdit(empty, { isNew: true, name: role, role: logic.roleName(role), adapter: "fake" });
    assert.equal(run("withMemberWorkflow(added, role)"), context.added);
    assert.equal(context.added.workflows, undefined);
    assert.equal(context.added.tools, undefined);
  }
}
`, "logic.js", "app/views/member_role.js")
}
