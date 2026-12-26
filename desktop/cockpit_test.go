package main

import "testing"

func TestCockpitRemembersHiddenSectionsAndRecoversFromDamagedStorage(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const saved = new Map([["goworker.cockpit.free", "damaged"]]);
const open = () => {
  const {context, $} = makeWindow();
  Object.assign(context, {
    GoWorkerLogic: require(process.argv[1]), localStorage: {
      getItem: (key) => saved.get(key), setItem: (key, value) => saved.set(key, value),
    },
  });
  load(context, ...process.argv.slice(2));
  context.renderCockpit = () => context.renderCockpitSection("free", "free-toggle", "free-list", true);
  context.renderCockpit();
  return $;
};
const first = open();
assert.equal(first("free-list").hidden, false);
first("free-toggle").onclick();
assert.equal(first("free-toggle").attributes["aria-expanded"], "false");
assert.equal(first("free-list").hidden, true);
const second = open();
assert.equal(second("free-list").hidden, true);
second("free-toggle").onclick();
assert.equal(open()("free-list").hidden, false);
`, "logic.js", "app/ui.js", "app/views/cockpit.js")
}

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

func TestCockpitRefreshKeepsFocus(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
context.storedChoice = () => "";
load(context, process.argv[1]);
const section = $("cockpit"), old = $("old"), next = $("next"), fallback = $("attention-heading");
for (const node of [old, next, fallback]) {
  node.closest = () => null;
  node.isConnected = true;
}
old.dataset.focus = next.dataset.focus = "task/action";
section.append(old);
context.document.activeElement = old;
const saved = context.rememberCockpitFocus(section);
section.querySelectorAll = () => [next];
context.restoreCockpitFocus(section, saved);
assert.equal(focused.length, 0, "unchanged focused control");
old.isConnected = false;
context.restoreCockpitFocus(section, saved);
assert.equal(focused.pop(), next, "same action after redraw");
next.disabled = true;
context.restoreCockpitFocus(section, saved);
assert.equal(focused.pop(), fallback, "action no longer available");
assert.equal(context.rememberCockpitFocus(section) !== null, true);
context.document.activeElement = $("elsewhere");
assert.equal(context.rememberCockpitFocus(section), null, "background redraw leaves other tabs alone");
`, "app/views/cockpit.js")
}
