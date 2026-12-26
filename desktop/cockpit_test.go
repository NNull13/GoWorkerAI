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
assert.equal($("first-step").textContent, "first.workflow");
$("first-open").onclick();
assert.deepEqual(tabs, ["workflows"]);
assert.equal(focused.at(-1), $("tab-workflows"));
`, "logic.js", "app/ui.js", "app/views/cockpit.js")
}
