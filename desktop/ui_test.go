package main

import (
	"testing"
)

// Leaving a drawer with changes asks first, by its buttons and by Escape. Without changes it just closes.
func TestDrawerAsksBeforeLosingWork(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const cases = [
  ["a button, nothing changed", false, "click", {}, 1, 0],
  ["a button, with changes", true, "click", {}, 0, 1],
  ["Escape, nothing changed", false, "keydown", {key: "Escape"}, 1, 0],
  ["Escape, with changes", true, "keydown", {key: "Escape"}, 0, 1],
  ["the browser asks to close, with changes", true, "cancel", {}, 0, 1],
  ["another key", true, "keydown", {key: "a"}, 0, 0],
  ["Escape that closed a menu", true, "keydown", {key: "Escape", defaultPrevented: true}, 0, 0],
  ["Escape while writing with an input method", true, "keydown", {key: "Escape", isComposing: true}, 0, 0],
];
for (const [name, changed, type, event, wantClosed, wantAsked] of cases) {
  const { context, $, focused } = makeWindow();
  load(context, process.argv[1]);
  const asked = [];
  let closed = 0, prevented = false;
  context.openFlowDialog = (question) => {
    asked.push(question);
    $("flow-dialog-actions").lastChild = new context.FakeNode("stay");
  };
  $("drawer").close = () => { closed += 1; };
  vm.runInContext("(changed) => guardDrawer($('drawer'), () => changed, [$('close')])", context)(changed);
  $(type === "click" ? "close" : "drawer").dispatchEvent({ type, preventDefault: () => { prevented = true; }, ...event });
  assert.deepEqual([closed, asked.length], [wantClosed, wantAsked], name);
  assert.equal(prevented, wantClosed + wantAsked > 0, name + ": the browser does not close it by itself");
  if (!asked.length) continue;
  assert.equal(focused.at(-1).tag, "stay", name + ": Enter keeps the work");
  asked[0].actions[0][2]();
  assert.equal(closed, 1, name + ": discarding closes it");
}
`, "app/ui.js")
}

func TestAgentWordsReadAsText(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
load(context, process.argv[1]);
const flat = (node) => typeof node === "string" ? node : "<" + node.tag + ">" + node.textContent + node.children.map(flat).join("") + "</" + node.tag + ">";
for (const [text, want] of [
  ["Done in \x60a.go\x60.", "<p>Done in <code>a.go</code>.</p>"],
  ["**Fix in \x60a.go\x60:** ok", "<p><strong>Fix in <code>a.go</code>:</strong> ok</p>"],
  ["## Result\n- one\n  * two\n3 - 2", "<p><strong>Result</strong>\n• one\n  • two\n3 - 2</p>"],
  ["a\n\x60\x60\x60go\n- x\n\x60\x60\x60\nb", "<p>a</p><pre>- x\n</pre><p>b</p>"],
  ["2 ** 3 ** 4 and \x60**raw**\x60", "<p>2 ** 3 ** 4 and <code>**raw**</code></p>"],
]) assert.equal(context.proseNode(text).children.map(flat).join(""), want, text);
`, "app/ui.js")
}

func TestMenuKeyboard(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
load(context, process.argv[1]);
const menu = $("menu"), summary = $("summary"), first = $("first"), last = $("last");
menu.firstChild = summary;
menu.querySelectorAll = (selector) => {
  assert.equal(selector, "button:enabled:not([hidden])");
  return [first, last];
};
context.menuKeys(menu);
for (const [key, from, target] of [
  ["ArrowUp", summary, last], ["ArrowDown", last, first], ["ArrowUp", first, last], ["Escape", last, summary],
]) {
  let prevented = false, stopped = false;
  menu.onkeydown({key, target: from, currentTarget: menu, preventDefault: () => {prevented = true;}, stopPropagation: () => {stopped = true;}});
  assert.equal(focused.at(-1), target, key);
  assert.equal(prevented, true, key);
  assert.equal(stopped, key === "Escape", key);
  assert.equal(menu.open, key !== "Escape", key);
}
menu.onkeydown({key: "Escape", currentTarget: menu, preventDefault() {assert.fail("closed menu ate Escape");}});
`, "app/ui.js")
}

func TestTaskDecisionOrder(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict"), fs = require("node:fs");
const html = fs.readFileSync(process.argv[1], "utf8");
const ids = ["decision-panel", "decision-signals", "signal-evidence", "decision-context", "approval-section"];
const positions = ids.map(id => html.indexOf('id="' + id + '"'));
assert.ok(positions.every((position, i) => position >= 0 && (!i || position > positions[i-1])));
`, "index.html")
}
