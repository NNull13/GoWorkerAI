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

// The editor draws the same steps as cards, from top to bottom: a place for a step on every line, and at
// the side the lines that go back.
const card = { w: 200, h: 58 };
const loopsOf = (step) => (step.id === "ok" ? [{ id: "one", kind: "revise", text: "again" }, { id: "gone", kind: "revise", text: "nowhere" }] : []);
for (const [name, steps] of Object.entries(flows)) {
  const map = logic.graphLayout(steps, { card, loopsOf });
  const west = -map.left, east = map.width - map.left;
  assert.equal(map.nodes.length, count[name] + 1, name + ": the start and every step");
  assert.equal(map.slots.length, count[name] + 1 + map.labels.length, name + ": a place before each step and at the end of each line");
  const boxes = [
    ...map.nodes.map((n) => [n.key, n.x - card.w / 2, n.x + card.w / 2, n.y - card.h / 2, n.y + card.h / 2]),
    ...map.labels.map((l) => [l.key, l.x, l.x + l.w, l.y - 12, l.y + 12]),
  ];
  for (const [i, a] of boxes.entries()) {
    assert.ok(a[1] >= west && a[2] <= east && a[3] >= 0 && a[4] <= map.height, name + ": " + a[0] + " is inside the graph");
    for (const b of boxes.slice(i + 1)) assert.ok(a[2] <= b[1] || b[2] <= a[1] || a[4] <= b[3] || b[4] <= a[3], name + ": " + a[0] + " is over " + b[0]);
  }
  for (const { x, y } of map.slots) {
    assert.ok(x > west && x < east && y > 0 && y < map.height, name + ": a place is inside the graph");
    assert.ok(boxes.every((b) => x + 11 <= b[1] || x - 11 >= b[2] || y + 11 <= b[3] || y - 11 >= b[4]), name + ": a place is on a line, not on a card");
  }
  for (const { d } of [...map.edges, ...map.loops]) assert.doesNotMatch(d, /NaN|undefined/, name);
  for (const loop of map.loops) assert.ok(map.nodes.every((n) => Math.abs(n.x - loop.x) > card.w / 2) && loop.x > west && loop.x < east, name + ": a loop goes beside the cards");
}
const trunk = logic.graphLayout(flows["a line"], { card, loopsOf });
assert.deepEqual(trunk.loops.map(({ from, id }) => [from, id]), [["ok", "one"]]);
assert.equal(new Set(trunk.nodes.map(({ x }) => x)).size, 1, "steps in a line go straight down");
assert.ok(trunk.nodes.every(({ y }, i) => !i || y > trunk.nodes[i - 1].y));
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
