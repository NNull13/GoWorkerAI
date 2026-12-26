package main

import "testing"

// flightHub is a hub with one task in each state, and the words that the Cockpit says about them.
const flightHub = `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const now = Date.parse("2026-12-26T15:00:00Z");
const ago = (seconds) => new Date(now - seconds * 1000).toISOString();
const workflows = {w: {steps: [
  {id: "implement", type: "agent", role: "Implementer", timeout: "10m"}, {id: "review", type: "agent", role: "Reviewer"}, {id: "approve", type: "approval"},
]}, split: {steps: [{id: "send", type: "workflow", workflow: "w"}]}, goal: {steps: [{id: "plan", type: "agent", role: "Coordinator"}]}};
const member = (name, extra = {}) => ({name, role: name === "rex" ? "Reviewer" : "Implementer", adapter: "codex", access: "edit_and_run", running: [], queued: [], ...extra});
const task = (id, status, step = 0, extra = {}) => ({id, seq: 1, workflow: "w", status, step, inputs: {title: id}, ...extra});
const story = (...events) => events.map(([kind, step, data = {}], i) => ({seq: i + 1, kind, step, data, at: ago(100 - i)}));
const given = (name, step = 0) => ["member_assigned", step, {member: name}];
const helpers = {
  t: (key, params) => key + (params ? JSON.stringify(params) : ""), tn: (key, params) => key + JSON.stringify(params),
  span: (ms) => ms / 1000 + "s", clock: (ms) => new Date(ms).toISOString().slice(11, 16), provider: String, reason: (text) => "words of " + text,
};
function hub({tasks, members, events = {}, items = [], ready = [], paused = false, max_slots = 0}) {
  const eventsByTask = new Map(Object.entries(events));
  const matters = logic.attention({inbox: {items, ready}, tasks, eventsByTask, nowMs: now});
  const input = {tasks, members, workflows, eventsByTask, matters, nowMs: now, hub: {paused, max_slots}};
  const rows = logic.flightRows(input);
  return {rows, crew: logic.crewRows(input, rows)};
}
`

func TestAgentStates(t *testing.T) {
	t.Parallel()
	runNode(t, flightHub+`
const approval = {kind: "approval", task_id: "t", approval_id: "a", hash: "h"};
const reviewed = story(given("ada"), ["step_completed", 0], given("rex", 1), ["step_completed", 1], ["awaiting_approval", 2]);
for (const [name, state, first, second, input] of [
  ["free", "free", "team.activity.idle", undefined, {}],
  ["its work waits for you", "review", "crew.free_waits", undefined, {tasks: [task("t", "awaiting_approval", 2)], events: {t: reviewed}, items: [approval]}],
  ["working", "working", "outcome.working · 100s", "", {tasks: [task("t", "running")], events: {t: story(["running", 0], given("ada"))}, ada: {running: ["t"]}}],
  ["finishing", "finishing", "crew.finishing", "crew.saves", {tasks: [task("t", "running", 1, {workflow: "goal"})], events: {t: story(given("ada"), ["step_completed", 0])}}],
  ["waits for you to sign in", "waits", 'crew.waits{"age":"99s"}', "needs.do.login", {
    tasks: [task("t", "paused", 0, {reason: "login_required"})], events: {t: story(given("ada"), ["paused", 0])},
    items: [{kind: "paused", task_id: "t", reason: "login_required", status: "paused", step: 0}]}],
  ["paused until the quota is back", "paused", 'flight.paused_until{"time":"16:00"}', 'crew.paused_quota{"provider":"codex"}', {
    tasks: [task("t", "paused", 0, {reason: "provider_limit", resume_at: "2026-12-26T16:00:00Z"})], events: {t: story(given("ada"), ["paused", 0])}}],
  ["coordinating", "coordinating", 'crew.coordinating{"done":1,"total":2}', "two", {
    tasks: [task("t", "waiting", 0, {workflow: "goal"}), task("one", "succeeded", 3, {parent_id: "t"}), task("two", "queued", 0, {parent_id: "t"})],
    events: {t: story(given("ada"), ["waiting", 0])}}],
  ["next up", "queued", "crew.next_up", 'flight.starts_when{"member":"ada"}', {
    tasks: [task("t", "queued")], ada: {queued: ["t"], running: ["elsewhere"]}}],
  ["its last task failed", "failed", "crew.free_failed", "words of check_failed", {
    tasks: [task("t", "failed", 0, {reason: "check_failed"})], events: {t: story(given("ada"), ["failed", 0])},
    items: [{kind: "failure", task_id: "t", status: "failed", reason: "check_failed", step: 0}]}],
]) {
  const {tasks = [], ada, ...rest} = input;
  const {crew} = hub({tasks, members: [member("ada", ada), member("rex", {access: "read_only"})], ...rest});
  const [entry, reviewer] = crew;
  assert.equal(entry.state, state, name);
  assert.deepEqual(logic.crewWords(entry, helpers).slice(0, 2), second === undefined ? [first] : [first, second], name);
  assert.equal(reviewer.state, "free", name + ": the reviewer has nothing to do");
}

// With several failures, the member shows the one of its last task.
const twice = hub({members: [member("ada")], tasks: [task("one", "failed", 0, {seq: 1}), task("two", "failed", 0, {seq: 2})],
  events: Object.fromEntries(["one", "two"].map((id) => [id, story(given("ada"), ["failed", 0])])),
  items: ["one", "two"].map((id) => ({kind: "failure", task_id: id, status: "failed", reason: "check_failed", step: 0}))}).crew[0];
assert.deepEqual([twice.state, twice.row?.task.id], ["failed", "two"]);

// A step over its time says so, and a paused hub says that the member stops after this one.
const slow = {tasks: [task("t", "running")], events: {t: [{seq: 1, kind: "running", step: 0, at: ago(900)}]}, members: [member("ada", {running: ["t"]})]};
assert.equal(logic.crewWords(hub(slow).crew[0], helpers)[1], 'crew.over{"budget":"600s"}');
assert.equal(logic.crewWords(hub({...slow, paused: true}).crew[0], helpers)[1], "cabin.paused_step");
`, "logic.js")
}

func TestTaskStates(t *testing.T) {
	t.Parallel()
	runNode(t, flightHub+`
const members = [member("ada", {running: ["working"], queued: ["queued"]}), member("rex", {access: "read_only"})];
const at = (id, ...events) => [id, story(...events)];
const input = {members, tasks: [
  task("failed", "failed", 0, {reason: "check_failed"}), task("undelivered", "succeeded", 3), task("queued", "queued"),
  task("paused", "paused", 0, {reason: "provider_limit", resume_at: "2026-12-26T16:00:00Z"}),
  task("coordinating", "waiting", 0, {workflow: "split"}), task("part", "queued", 0, {parent_id: "coordinating", seq: 2}),
  task("finishing", "running", 3), task("working", "running"), task("decide", "awaiting_approval", 2), task("ready", "succeeded", 3), task("over", "cancelled"),
], events: Object.fromEntries([
  at("failed", given("ada"), ["failed", 0]), at("undelivered", ["succeeded", 3], ["delivery_started", 3], ["delivery_failed", 3]),
  at("paused", given("ada"), ["paused", 0]), at("coordinating", ["tasks_sent", 0, {tasks: ["part"]}], ["waiting", 0]), at("finishing", given("rex", 1), ["step_completed", 1]),
  at("working", given("ada")), at("decide", given("ada"), given("rex", 1), ["awaiting_approval", 2]), at("ready", ["succeeded", 3]),
]), items: [
  {kind: "approval", task_id: "decide", approval_id: "a", hash: "h"},
  {kind: "failure", task_id: "failed", status: "failed", reason: "check_failed", step: 0},
  {kind: "delivery", task_id: "undelivered", status: "succeeded", reason: "conflict", conflicts: ["a.go"], step: 3},
], ready: [{kind: "ready", task_id: "ready", status: "succeeded", step: 3}]};
const {rows} = hub(input);
const words = Object.fromEntries(rows.map((row) => [row.task.id, [row.state, ...logic.flightWords(row, helpers)]]));
assert.deepEqual(rows.map((row) => row.task.id), ["decide", "working", "finishing", "coordinating", "paused", "queued", "part", "failed", "undelivered"]);
assert.deepEqual(words, {
  decide: ["decide", "notices.decide · 98s", "flight.ready"],
  working: ["working", 'outcome.working · flight.step{"n":1,"total":3,"past":false}', 'flight.reviews{"member":"rex"}'],
  finishing: ["finishing", "crew.finishing", "flight.ready"],
  coordinating: ["coordinating", 'flight.waits_tasks{"count":1}', "flight.children"],
  paused: ["paused", 'flight.paused_until{"time":"16:00"}', 'flight.resumes{"member":"ada"}'],
  queued: ["queued", 'flight.place{"n":1}', 'flight.starts_when{"member":"ada"}'],
  part: ["queued", 'flight.place{"n":2}', ""],
  failed: ["failed", "outcome.failed · 14:58", "flight.failed_next"],
  undelivered: ["failed", "outcome.delivery_failed · 14:58", "resolve.send"],
});
// A failed resolution cannot be tried again: its work goes back to the team.
const again = hub({members, tasks: [task("fix", "failed")], events: {fix: story(["queued", 0, {resolve: {of: "undelivered"}}], ["failed", 0])},
  items: [{kind: "failure", task_id: "fix", status: "failed", reason: "check_failed", step: 0}]});
assert.equal(logic.flightWords(again.rows[0], helpers)[1], "resolve.send");
assert.equal(rows[0].member.name, "ada", "the change is of who made it, not of who reviewed it");
assert.equal(logic.flightWords(hub({...input, paused: true}).rows.find((row) => row.state === "queued"), helpers)[1], "cabin.paused_queue");
`, "logic.js")
}

// While a person points at a list its rows stay where they are, and what they say goes on changing.
func TestHeldOrder(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
load(context, process.argv[1]);
context.cockpitSoon = () => {};
const list = $("list");
list.children = ["b", "a", "gone"].map((key) => Object.assign(new context.FakeNode("li"), {dataset: {key}}));
const rows = ["new", "a", "b", "other"].map((id) => ({id}));
const order = (busy) => {
  list.matches = () => busy;
  return context.heldOrder(list, rows, ({id}) => id).map(({id}) => id);
};
assert.deepEqual(order(false), ["new", "a", "b", "other"]);
assert.deepEqual(order(true), ["b", "a", "new", "other"]);
`, "app/views/flight.js")
}
