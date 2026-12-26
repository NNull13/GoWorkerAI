package main

import "testing"

func TestCockpitAfterEmptyStart(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, focused } = makeWindow();
const logic = require(process.argv[1]);
const config = logic.starterManifest({ start: "empty", projects: [{ root: "/work/shop", name: "shop" }] });
const tabs = [];
Object.assign(context, {
  GoWorkerLogic: logic, currentConfig: config, currentSnapshot: { workflows: config.workflows },
  storedChoice: () => "", setTab: (tab) => tabs.push(tab),
  icon: () => new context.FakeNode("icon"),
});
load(context, ...process.argv.slice(2));
context.patchChildren = (target, children) => target.replaceChildren(...children);
vm.runInContext("renderFirstSteps([], []);", context);
const rows = $("first-steps-list").children;
assert.deepEqual(rows.map(({dataset}) => dataset.key), ["project", "workflow", "task", "approve"]);
assert.match(rows[0].className, /is-done/);
assert.match(rows[1].className, /is-next/);
rows[1].children.at(-1).onclick();
assert.deepEqual(tabs, ["workflows"]);
assert.equal(focused.at(-1), $("tab-workflows"));
`, "logic.js", "app/ui.js", "app/views/cockpit.js")
}
