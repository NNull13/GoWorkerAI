package main

import "testing"

func TestTeamAfterEmptyStart(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
Object.assign(context, {
  GoWorkerLogic: logic, teamConfigLoaded: true, currentTeam: { members: [] }, currentSnapshot: { tasks: [] },
  currentConfig: logic.starterManifest({ start: "empty", projects: [{ root: "/work/shop", name: "shop" }] }),
  renderTeamWork() {}, waitingMembers: () => new Map(),
});
$("team-grid").querySelectorAll = () => [];
load(context, process.argv[2]);
vm.runInContext("renderTeam();", context);
assert.equal($("team-empty").hidden, false);
assert.equal($("team-no-config").hidden, true);
assert.equal($("team-grid").hidden, false);
`, "logic.js", "app/views/team.js")
}
