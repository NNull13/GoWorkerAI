package main

import (
	"testing"
)

// The last block of JSON of an agent becomes a list of values, with the digits that it wrote.
func TestSplitAnswer(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { splitAnswer } = require(process.argv[1]);
const fence = String.fromCharCode(96).repeat(3);
const block = (json) => fence + "json\n" + json + "\n" + fence;
for (const [name, summary, text, values] of [
  ["only words", "All done.", "All done.", []],
  ["nothing", undefined, "", []],
  ["words and values", "Read it.\n" + block('{"amount":1850.00,"n":-3,"note":"3 chairs, \\"red\\" 1.50","ok":true}') + "\n", "Read it.",
    [["amount", "1850.00"], ["n", "-3"], ["note", '3 chairs, "red" 1.50'], ["ok", true]]],
  ["only values", block('{"kind":"ad"}'), "", [["kind", "ad"]]],
  ["a missing value and a list", block('{"a":null,"b":[1,2]}'), "", [["b", "1, 2"]]],
  ["a block in the middle", block('{"a":1}') + "\nMore words.", block('{"a":1}') + "\nMore words.", []],
  ["broken", "Hi\n" + block('{"a":'), "Hi\n" + block('{"a":'), []],
  ["a list alone", block("[7]"), fence + "json\n[7]\n" + fence, []],
]) assert.deepEqual(splitAnswer(summary), { text, values }, name);
`, "logic.js")
}

// The first steps follow what the person did.
func TestFirstSteps(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { firstSteps } = require(process.argv[1]);
for (const [name, given, want] of [
  ["nothing yet", {}, ""],
  ["a project", { workflows: { w: {} } }, "project"],
  ["a task at work", { workflows: { w: {} }, tasks: [{ status: "running" }] }, "project task"],
  ["a task that ended well", { workflows: { w: {} }, tasks: [{ status: "succeeded" }] }, "project task approve"],
  ["an approved result", { tasks: [{ status: "running" }], approvals: [{ state: "approved" }] }, "project task approve"],
]) assert.equal(firstSteps(given).filter(({ done }) => done).map(({ id }) => id).join(" "), want, name);
`, "logic.js")
}

// An empty change that no check looked at is one reason to decide and not two.
func TestUncheckedResultIsOneReason(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { riskEntries } = require(process.argv[1]);
const empty = "elevated risk: diff: the change is empty";
const keys = (reasons, codes) => riskEntries({ reasons, codes }).map((entry) => entry.key === "autonomy.why.unchecked");
assert.deepEqual(keys([empty, "no check passed", "unconfined"], ["elevated_risk", "check_not_passed", "unconfined"]), [true, false]);
assert.deepEqual(keys([empty], ["elevated_risk"]), [false], "with checks, the empty change is still said");
assert.deepEqual(keys(["no check passed"], ["check_not_passed"]), [false]);
`, "logic.js")
}

// A long first line is cut for a title. The cut never splits a character that takes two
// UTF-16 units, which the window would draw as a broken one.
func TestTaskTitleCutKeepsCharactersWhole(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const lone = /[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/;
const cases = [
  ["short line", "short", "short"],
  ["exactly 80 units", "a".repeat(80), "a".repeat(80)],
  ["long plain line", "a".repeat(100), "a".repeat(79) + "…"],
  ["emoji across the cut", "a".repeat(78) + "😀 tail", "a".repeat(78) + "…"],
  ["emoji before the cut", "a".repeat(77) + "😀 tail", "a".repeat(77) + "😀…"],
  ["right-to-left text", "ש".repeat(100), "ש".repeat(79) + "…"],
  ["markup is kept as text", "<b>" + "a".repeat(100), "<b>" + "a".repeat(76) + "…"],
];
for (const [name, brief, want] of cases) {
  const title = logic.taskTitle({workflow: "w", inputs: {brief}});
  assert.equal(title, want, name);
  assert.ok(!lone.test(title), name + ": no broken character");
}
`, "logic.js")
}
