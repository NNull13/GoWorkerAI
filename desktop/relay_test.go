package main

import "testing"

// The relay tells who had a task, in order, and how each turn ended. The stories are the ones of real tasks.
func TestTaskRuns(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const base = Date.parse("2026-12-25T01:00:00Z");
const members = [{name: "ada", role: "Implementer", access: "edit_and_run"}, {name: "rex", role: "Reviewer", access: "read_only"}];
const workflows = {w: {steps: [
  {id: "implement", type: "agent", role: "Implementer", check: true}, {id: "review", type: "agent", role: "Reviewer"}, {id: "approve", type: "approval"},
]}};
// story numbers the events and puts them one second apart.
const story = (...events) => events.map(([kind, step, data = {}], i) => ({seq: i + 1, kind, step, data, at: new Date(base + i * 1000).toISOString()}));
const run = (status, step, events, extra = {}) => logic.taskRuns({task: {id: "t", workflow: "w", status, step, ...extra}, events, workflows, members, nowMs: base + 60000});
const short = (runs) => runs.map((r) => r.who + ":" + r.state + ":" + r.round + ":" + r.ms / 1000 + (r.fixes ? "+" + r.fixes : "")).join(" ");
const ada = ["member_assigned", 0, {member: "ada"}], rex = ["member_assigned", 2, {member: "rex"}];
const made = ["step_completed", 0], reviewed = ["step_completed", 2], asked = ["awaiting_approval", 3];

const switched = run("awaiting_approval", 3, story(
  ada, ["model_selected", 0, { provider: "fake" }],
  ["model_fallback", 0, { from_provider: "fake", to_provider: "claude" }],
  ["model_fallback", 0, { from_provider: "claude", to_provider: "claude" }], made,
  ["member_assigned", 2, { member: "rex", provider: "codex" }], reviewed, asked,
));
assert.deepEqual(switched.map(({ providers }) => providers), [["fake", "claude"], ["codex"], undefined]);

const auto = (outcome, facts = []) => ["approval_auto", 0, {outcome, facts}];
const byRules = {actor: {kind: "auto"}};
assert.equal(short(run("succeeded", 4, story(ada, made, rex, reviewed, asked, auto("approve"), ["approval_approved", 3, byRules], ["succeeded", 4]))),
  "ada:done:1:1 rex:done:1:1 rules:ok:1:1", "the rules approve");
const back = run("awaiting_approval", 3, story(ada, made, rex, reviewed, ["review_revise", 2, {findings: "No npm install. Add it."}], ada, made, rex, reviewed, asked));
assert.equal(short(back), "ada:done:1:1 rex:back:1:1 ada:done:2:1 rex:done:2:1 you:need:2:0");
assert.equal(back[1].reason, "No npm install.");
assert.equal(short(run("queued", 0, story(ada, made, rex, reviewed, asked, auto("request_changes", ["AWS key"]), ["approval_changes_requested", 3, byRules]))),
  "ada:done:1:1 rex:done:1:1 rules:back:1:1 Implementer:todo:2:0 Reviewer:todo:2:0 you:todo:2:0".replace("Implementer", "ada").replace("Reviewer", "rex"), "the rules send it back once");
assert.equal(short(run("rejected", 3, story(ada, made, rex, reviewed, asked, ["approval_rejected", 3, {reason: "Only a trial"}], ["rejected", 3]))),
  "ada:done:1:1 rex:done:1:1 you:failed:1:1");

// A check that fails gives the work back to the same member, in the same turn.
const fix = (n) => [["check_failed", 1], ["fix_attempt_started", 0, {attempt: n}], ["fix_attempt_completed", 0]];
const broken = run("failed", 1, story(ada, made, ...fix(1), ...fix(2), ["check_failed", 1], ["failed", 1, {reason: "check_failed: exit status 1"}]));
assert.equal(short(broken), "ada:failed:1:3+2");
assert.equal(broken[0].reason, "check_failed: exit status 1");

// A restart of the daemon loses the turn; a pause keeps what was done before it.
assert.equal(short(run("running", 0, story(ada, ["ready", 0, {orphaned: true}], ["running", 0], ada))), "ada:live:1:57 rex:todo:1:0 you:todo:1:0");
assert.equal(short(run("running", 0, story(ada, ["paused", 0, {reason: "provider_limit"}], ["ready", 0], ["running", 0], ada))), "ada:live:1:57 rex:todo:1:0 you:todo:1:0");
assert.equal(short(run("paused", 0, story(ada, ["paused", 0, {reason: "provider_limit"}]), {reason: "provider_limit"})), "ada:held:1:1 rex:todo:1:0 you:todo:1:0");
assert.equal(short(run("paused", 0, story(ada, ["paused", 0, {reason: "login_required"}]), {reason: "login_required"})).split(" ")[1], "you:need:1:0");
assert.equal(short(run("cancelled", 0, story(ada, ["cancelled", 0]))), "ada:stopped:1:1");
assert.equal(short(run("queued", 0, [])), "ada:todo:1:0 rex:todo:1:0 you:todo:1:0");
assert.deepEqual(logic.taskRuns({task: {id: "t", workflow: "gone", status: "queued", step: 0}, workflows, nowMs: base}), []);

// A tool has its turn, with what it handed over or why it failed.
const tool = {id: "tell", type: "tool", tool: "chat"};
const use = (on_failure, status, step, ...events) => logic.taskRuns({task: {id: "t", workflow: "x", status, step}, events: story(...events), workflows: {x: {steps: [{...tool, on_failure}, {id: "ok", type: "approval"}]}}, members, nowMs: base + 60000});
const told = use("continue", "awaiting_approval", 1, ["step_completed", 0, {output: '{"ok":true}'}], ["awaiting_approval", 1]);
assert.deepEqual([short(told), told[0].text], ["chat:done:1:0 you:need:1:0", '{"ok":true}']);
const untold = use("continue", "awaiting_approval", 1, ["step_completed", 0, {output: '{"ok":false,"error":"No signal. Try later."}'}], ["awaiting_approval", 1]);
assert.deepEqual([untold[0].state, untold[0].reason], ["failed", "No signal."]);
assert.equal(short(use("stop", "succeeded", 1, ["step_completed", 0, {output: '{"ok":false}'}])), "chat:done:1:0");
assert.equal(use("stop", "failed", 0, ["running", 0], ["failed", 0, {reason: "tool_failed: no key"}])[0].reason, "tool_failed: no key");
assert.equal(short(use("stop", "running", 0, ["running", 0])), "chat:live:1:0 you:todo:1:0");

// A step that sends work has its turn while it waits for the tasks, with what came back from them.
const sendTo = (status, step, ...events) => logic.taskRuns({task: {id: "t", workflow: "x", status, step}, events: story(...events), workflows: {x: {steps: [{id: "send", type: "workflow", workflow: "implement"}, {id: "ok", type: "approval"}]}}, members, nowMs: base + 60000});
const sends = [["workflow_sending", 0], ["tasks_sent", 0, {step: "send", tasks: ["t_1"], wait: true}], ["waiting", 0, {reason: "waiting for workflow tasks t_1"}]];
assert.deepEqual(sendTo("queued", 0).map(({who, kind, state}) => [who, kind, state])[0], ["implement", "workflow", "todo"]);
assert.deepEqual(sendTo("waiting", 0, ...sends).map(({who, state}) => [who, state]), [["implement", "live"], ["you", "todo"]]);
const sent = sendTo("awaiting_approval", 1, ...sends, ["ready", 0], ["step_completed", 0, {output: '{"ok":true,"total":1}'}], ["awaiting_approval", 1]);
assert.deepEqual([sent.map(({who, state}) => who + ":" + state).join(" "), sent[0].text], ["implement:done you:need", '{"ok":true,"total":1}']);
assert.equal(sendTo("awaiting_approval", 1, ...sends, ["step_completed", 0, {output: '{"ok":false}'}], ["awaiting_approval", 1])[0].state, "failed", "it goes on after a failure");
const lost = sendTo("failed", 0, ...sends, ["failed", 0, {reason: "sent_task_failed: 1 of 1 tasks failed (t_1)"}]);
assert.deepEqual([lost.length, lost[0].state, lost[0].reason], [1, "failed", "sent_task_failed: 1 of 1 tasks failed (t_1)"]);

// A parallel step has one too, under its own name, and a branch tells the story of its own steps.
const pair = {id: "both", type: "parallel", branches: [{name: "a", label: "The code", steps: [{id: "look", type: "agent"}]}, {name: "b", steps: [{id: "see", type: "agent"}]}]};
const besides = (workflow, status, step, ...events) => logic.taskRuns({task: {id: "t", workflow, status, step}, events: story(...events), workflows: {x: {steps: [pair, {id: "ok", type: "approval"}]}}, members, nowMs: base + 60000}).map(({who, kind, state}) => [who, kind, state]);
const branched = [["tasks_sent", 0, {step: "both", tasks: ["t_1", "t_2"], wait: true}], ["waiting", 0, {reason: "waiting for workflow tasks t_1, t_2"}]];
assert.deepEqual(besides("x", "waiting", 0, ...branched), [["both", "parallel", "live"], ["you", "you", "todo"]]);
assert.deepEqual(besides("x · The code", "running", 0, ["member_assigned", 0, {member: "ada"}]), [["ada", "member", "live"]]);

const folded = logic.foldRuns([1, 1, 2, 3, 3].map((round) => ({round})));
assert.deepEqual([folded.hidden, folded.runs.length], [1, 3]);

// The finished tab puts the last one to end first, whatever its place in the list.
const done = story(ada, made, rex, reviewed, asked, auto("approve"), ["approval_approved", 3, byRules], ["succeeded", 4]);
const after = (seconds, events, ...more) => [...events, ...more.map((kind, i) => ({seq: 90 + i, kind, step: 4, at: events.at(-1).at}))]
  .map((event) => ({...event, at: new Date(Date.parse(event.at) + seconds * 1000).toISOString()}));
const tasks = [{id: "old", status: "succeeded", integration: {state: "delivered"}}, {id: "ship", status: "succeeded"}, {id: "stuck", status: "succeeded"}, {id: "gate", status: "awaiting_approval", step: 3}, {id: "live", status: "running", step: 0}, {id: "new", status: "queued", step: 0}]
  .map((task) => ({step: 4, workflow: "w", inputs: {}, ...task}));
const eventsByTask = new Map([["old", done], ["ship", after(5, done)], ["stuck", after(3, done, "delivery_started", "delivery_failed")], ["gate", story(ada, made, rex, reviewed, asked)], ["live", story(ada)]]);
const list = (hours) => logic.whoWorked({tasks, eventsByTask, workflows, members, ready: new Set(["ship"]), nowMs: base + 2 * 3600000, windowMs: hours * 3600000});
assert.deepEqual(list(6).rows.map((row) => [row.task.id, row.outcome]), [["ship", "to_deliver"], ["stuck", "delivery_failed"], ["old", "delivered"]]);
// The work of a delivery that conflicted arrives with the task that resolved it.
const fixed = {id: "fix", workflow: "w", status: "succeeded", step: 3, resolves: "stuck", integration: {state: "delivered"}};
assert.equal(logic.whoWorked({tasks: [...tasks, fixed], eventsByTask, workflows, members, ready: new Set(), nowMs: base + 2 * 3600000, windowMs: 6 * 3600000}).rows.find((row) => row.task.id === "stuck").outcome, "delivered");
assert.deepEqual(list(6).agents.map(({name, tasks}) => [name, tasks]), [["ada", 3], ["rex", 3]]);
assert.deepEqual(list(1).rows.map((row) => row.task.id), [], "only recent finished tasks belong in the log");

// A task that waits belongs to the member who made the change, not to the one who read it last.
const waiting = logic.waitingByMember({ids: new Set(["gate", "ship"]), tasks, eventsByTask, members});
assert.deepEqual([...waiting].map(([name, list]) => [name, list.map(({id}) => id)]), [["ada", ["gate", "ship"]]]);
assert.equal(logic.waitingByMember({ids: undefined, tasks, eventsByTask, members}).size, 0);
`, "logic.js")
}
