package main

import "testing"

// The map places every step once, without one over another, and closes the paths that go on.
func TestFlowMapPlacesEveryStep(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const agent = (id) => ({ id, type: "agent" });
const nested = { id: "inner", type: "decision", paths: [{ name: "a", steps: [agent("a1")] }], else: { steps: [agent("a2")] } };
const flows = {
  "no steps": [],
  "a line": [agent("one"), { id: "test", type: "check" }, { id: "ok", type: "approval" }],
  "a decision": [agent("one"), { id: "route", type: "decision", paths: [{ name: "big", steps: [agent("draft")] }, { name: "none", then: "finish" }] }, { id: "ok", type: "approval" }],
  "a decision inside another": [{ id: "route", type: "decision", paths: [{ name: "big", steps: [agent("draft"), nested] }], else: { then: "finish" } }],
  "nine paths": [{ id: "route", type: "decision", paths: Array.from({ length: 9 }, (_, i) => ({ name: "p" + i, steps: [agent("s" + i)] })) }],
};
const count = { "no steps": 0, "a line": 3, "a decision": 4, "a decision inside another": 5, "nine paths": 10 };
for (const [name, steps] of Object.entries(flows)) for (const named of ["", "trunk", "all"]) {
  const map = logic.flowLayout(steps, { named });
  const where = name + ", named " + named;
  assert.equal(map.nodes.length, count[name], where + ": steps");
  const boxes = [
    ...map.nodes.map((n) => [n.id, n.x - 14, n.x + 14, n.y - 14, n.y + 14]),
    ...map.labels.map((l) => [l.key, l.x, l.x + l.w, l.y - 12, l.y + 12]),
  ];
  for (const [id, left, right, top, bottom] of boxes) {
    assert.ok(left >= 0 && top >= 0 && right <= map.width && bottom <= map.height, where + ": " + id + " is inside the map");
  }
  for (const [i, a] of boxes.entries()) for (const b of boxes.slice(i + 1)) {
    assert.ok(a[2] <= b[1] || b[2] <= a[1] || a[4] <= b[3] || b[4] <= a[3], where + ": " + a[0] + " is over " + b[0]);
  }
  for (const { d } of map.edges) assert.doesNotMatch(d, /NaN|undefined/, where);
}
// A path that ends the task has its own end, and when every path ends there the line does not go on.
const ends = (steps) => logic.flowLayout(steps).caps.filter(({ kind }) => kind === "end").length;
assert.equal(ends(flows["a line"]), 1);
assert.equal(ends(flows["a decision"]), 2);
assert.equal(ends([{ id: "route", type: "decision", paths: [{ name: "a", then: "finish" }], else: { then: "finish" } }]), 2);

// The editor draws cards, a place for a step on every line and the loops below them.
const card = { w: 200, h: 58 };
const loopsOf = (step) => (step.id === "ok" ? [{ id: "one", kind: "revise", text: "again" }, { id: "gone", kind: "revise", text: "nowhere" }] : []);
for (const [name, steps] of Object.entries(flows)) {
  const map = logic.flowLayout(steps, { card, loopsOf });
  const lists = 1 + map.labels.length;
  assert.equal(map.slots.length, count[name] + lists, name + ": a place before each step and at the end of each line");
  for (const { x, y } of map.slots) {
    assert.ok(x > 0 && x < map.width && y > 0 && y < map.height, name + ": a place is inside the graph");
    assert.ok(map.nodes.every((n) => Math.abs(n.x - x) > card.w / 2 || Math.abs(n.y - y) > card.h / 2), name + ": a place is on a line, not on a card");
  }
  for (const loop of map.loops) {
    assert.doesNotMatch(loop.d, /NaN|undefined/, name);
    assert.ok(loop.y > Math.max(...map.nodes.map((n) => n.y + card.h / 2)) && loop.y < map.height, name + ": a loop goes below the cards");
  }
}
assert.deepEqual(logic.flowLayout(flows["a line"], { card, loopsOf }).loops.map(({ from, id }) => [from, id]), [["ok", "one"]]);
`, "logic.js")
}

// The flat steps of a task give the same map as the workflow, with the path that it took.
func TestFlowMapOfATask(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
`+decidingSteps+`
const flat = (tree) => tree.flatMap((node) => [node.id, ...(node.paths ?? []).flatMap((path) => flat(path.steps))]);
assert.deepEqual(flat(logic.flowTree(steps)), steps.map(({ id }) => id), "every step once, in its order");
const taken = { route: "else" };
const states = Object.fromEntries(logic.stepProgress(steps, 6, "running", {}, taken).map((step) => [step.id, step.state]));
const map = logic.flowLayout(steps, { states, taken });
const state = Object.fromEntries(map.nodes.map((node) => [node.id, node.state]));
assert.deepEqual([state.route, state.draft, state.inner, state.answer, state.ok], ["done", "skipped", "skipped", "current", "pending"]);
const labels = Object.fromEntries(map.labels.filter(({ decision }) => decision === "route").map((label) => [label.key, label.state]));
assert.equal(labels.else, "done");
assert.ok(Object.entries(labels).every(([name, mark]) => name === "else" || mark === "skipped"), "only the path that it took is lit");
assert.ok(map.edges.some(({ state: mark }) => mark === "active"), "the line to the step at work moves");
assert.ok(logic.flowLayout(steps).edges.every(({ state: mark }) => !mark), "a workflow has no state");
`, "logic.js")
}
