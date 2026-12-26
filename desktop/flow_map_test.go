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
const many = (n) => ({ id: "many", type: "parallel", branches: Array.from({ length: n }, (_, i) => ({ name: "b" + i, steps: [agent("s" + i)] })) });
const flows = {
  "no steps": [],
  "a line": [agent("one"), { id: "test", type: "check" }, { id: "ok", type: "approval" }],
  "a decision": [agent("one"), { id: "route", type: "decision", paths: [{ name: "big", steps: [agent("draft")] }, { name: "none", then: "finish" }] }, { id: "ok", type: "approval" }],
  "a decision inside another": [{ id: "route", type: "decision", paths: [{ name: "big", steps: [agent("draft"), nested] }], else: { then: "finish" } }],
  "nine paths": [{ id: "route", type: "decision", paths: Array.from({ length: 9 }, (_, i) => ({ name: "p" + i, steps: [agent("s" + i)] })) }],
  "two branches": [agent("one"), many(2), { id: "ok", type: "approval" }],
  "three branches": [many(3)],
  "eight branches": [agent("one"), many(8), { id: "ok", type: "approval" }],
  "a decision in a branch": [{ id: "both", type: "parallel", branches: [{ name: "a", steps: [nested, agent("more")] }, { name: "b", steps: [] }] }],
  "branches in a path": [{ id: "route", type: "decision", paths: [{ name: "big", steps: [agent("draft"), many(2)] }], else: { then: "finish" } }],
};
const count = { "no steps": 0, "a line": 3, "a decision": 4, "a decision inside another": 5, "nine paths": 10, "two branches": 5, "three branches": 4, "eight branches": 11, "a decision in a branch": 5, "branches in a path": 5 };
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
// the side the lines that go back. Where there is no room at the side, the branches go down.
const card = { w: 200, h: 58 };
const straight = (d) => {
  let [x, y] = [0, 0];
  return [...d.matchAll(/([MVHQC])([^MVHQC]*)/g)].flatMap(([, kind, rest]) => {
    const n = rest.trim().split(/[ ,]+/).map(Number), from = [x, y];
    if (kind === "V") y = n[0]; else if (kind === "H") x = n[0]; else [x, y] = n.slice(-2);
    return "VH".includes(kind) ? [[...from, x, y]] : [];
  });
};
const loopsOf = (step) => (step.id === "ok" ? [{ id: "one", kind: "revise", text: "again" }, { id: "gone", kind: "revise", text: "nowhere" }] : []);
for (const [flow, steps] of Object.entries(flows)) for (const room of [Infinity, 340]) {
  const name = flow + ", room " + room;
  const map = logic.graphLayout(steps, { card, loopsOf, room });
  const west = -map.left, east = map.width - map.left;
  assert.equal(map.nodes.length, count[flow] + 1, name + ": the start and every step");
  assert.equal(map.slots.length, count[flow] + 1 + map.labels.length, name + ": a place before each step and at the end of each line");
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
  // The straight parts of a line touch a card only where they start or end.
  for (const { d } of map.edges) for (const [x1, y1, x2, y2] of straight(d)) for (const [id, left, right, top, bottom] of boxes) {
    const inside = Math.max(x1, x2) > left + 1 && Math.min(x1, x2) < right - 1 && Math.max(y1, y2) > top + 1 && Math.min(y1, y2) < bottom - 1;
    assert.ok(!inside, name + ": a line goes over " + id);
  }
  for (const loop of map.loops) assert.ok(map.nodes.every((n) => Math.abs(n.x - loop.x) > card.w / 2) && loop.x > west && loop.x < east, name + ": a loop goes beside the cards");
}
const branches = (n, room) => logic.graphLayout(flows[n], { card, room });
const tops = (map) => new Set(map.labels.map(({ y }) => y)).size;
for (const n of ["two branches", "three branches", "eight branches"]) {
  const wide = branches(n, Infinity), narrow = branches(n, 340);
  assert.equal(tops(wide), 1, n + " go side by side");
  assert.equal(tops(narrow), narrow.labels.length, n + " go one under another");
  assert.ok(narrow.width <= 340, n + " fit in a narrow window: " + narrow.width);
  for (const map of [wide, narrow]) {
    assert.deepEqual(map.adds.map(({ key }) => key), ["many"]);
    assert.equal(map.slots.filter(({ last }) => last).length, map.labels.length, "each branch ends with a place for a step");
    assert.equal(map.caps.length, 1, "the branches come together");
  }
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
