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

func TestStarterChoices(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const projects = [{ root: "/work/shop", name: "shop", check: null }];
const ids = ["codex", "claude", "antigravity"];
for (const signedIn of [[], ...ids.map((id) => [id]), ...ids.map((id) => ids.filter((other) => other !== id))]) {
  const report = { providers: ids.map((id) => ({ id, installed: true, auth: signedIn.includes(id) ? "signed_in" : "signed_out" })) };
  const members = logic.proposeTeam(logic.providerChoices(report));
  const manifest = logic.starterManifest({ projects, members });
  assert.deepEqual(Object.keys(manifest.team), logic.STANDARD_ROLES);
  for (const { adapter } of Object.values(manifest.profiles)) assert.ok(adapter === "fake" || signedIn.includes(adapter));
  assert.equal(manifest.profiles.implementer.adapter, signedIn[0] ?? "fake");
  assert.equal(Boolean(manifest.workflows["big-goal"]), signedIn.some((id) => id !== "antigravity"));
  assert.deepEqual(manifest.workflows["write-tests"].steps.map(({ id }) => id), ["write", "review"]);
  assert.deepEqual(manifest.workflows["write-tests"].steps[1].of, ["write"]);
  assert.equal(manifest.workflows["write-tests"].steps[0].allow_empty, signedIn.length === 0 || undefined);

  const only = logic.starterManifest({ projects, members, excluded: new Set([...Object.keys(manifest.workflows), ...logic.extraStarters]) });
  assert.deepEqual(Object.keys(only.workflows), ["implement"]);
  assert.equal(manifest.workflows["review-angles"], undefined, "it comes only when the person ticks it");
  assert.deepEqual(only.tools[0].workflows, ["implement"]);

  const empty = logic.starterManifest({ projects, members, start: "empty" });
  assert.deepEqual(Object.keys(empty), ["apiVersion", "projects"]);
  assert.deepEqual(empty.projects, { shop: { root: "/work/shop" } });
}
const members = logic.proposeTeam([]);
const checked = logic.starterManifest({ projects: [{ ...projects[0], check: ["go", "test"] }], members });
assert.equal(checked.workflows["write-tests"].steps[0].check, true);
const trimmed = logic.starterManifest({ projects, members: logic.proposeTeam([{id: "codex", state: "ready"}]), excluded: new Set(["design"]) });
assert.doesNotMatch(trimmed.workflows["big-goal"].steps[0].prompt, /design for/);
assert.deepEqual(trimmed.tools[0].workflows, ["implement"]);

const empty = logic.starterManifest({ projects, start: "empty" });
const edit = logic.applyWorkflowEdit(empty, { isNew: true, name: "my-workflow", projects: ["shop"] });
assert.deepEqual(Object.keys(edit.workflows), ["my-workflow"]);
const unchecked = logic.providerChoices({ providers: [
  { id: "codex", installed: true, auth: "signed_out" },
  { id: "claude", installed: false },
  { id: "antigravity", installed: true, auth: "unknown" },
] });
assert.equal(logic.proposeTeam(unchecked).find(({ role }) => role === "implementer").provider, "antigravity");
`, "logic.js")
}

func TestAttachFirstProject(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const members = logic.proposeTeam([{ id: "codex", state: "ready" }]);
const project = { name: "shop", root: "/work/shop", setup: ["npm", "ci"], check: ["npm", "test"] };
const projectless = logic.starterManifest({ projects: [], members });
assert.deepEqual(Object.keys(projectless.team), logic.STANDARD_ROLES);
assert.ok(Object.values(projectless.workflows).every(({ projects }) => projects.length === 0));
const canonical = structuredClone(projectless);
delete canonical.projects;
for (const workflow of Object.values(canonical.workflows)) delete workflow.projects;
assert.deepEqual(logic.withProjects(canonical, [project]), logic.starterManifest({ projects: [project], members }));
assert.deepEqual(projectless.projects, {});
const empty = logic.starterManifest({ projects: [], start: "empty" });
assert.deepEqual(empty, { apiVersion: "goworker/v1" });
assert.deepEqual(logic.withProjects(empty, [project]).projects.shop.root, project.root);
assert.equal(logic.withProjects(empty, [project]).workflows, undefined);
`, "logic.js")
}

func TestWorkflowLauncher(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const role = (name, profile) => ({ profile, role: name, description: name });
const base = {
  apiVersion: "goworker/v1", projects: { shop: {}, web: {} },
  profiles: { lead: { adapter: "claude", tools: ["mail"] }, dev: { adapter: "claude" } },
  team: { lead: role("Coordinator", "lead"), dev: role("Implementer", "dev") },
};
const agent = (who = { profile: "dev" }) => ({ id: "work", type: "agent", ...who });
const approval = { id: "review", type: "approval" };
const decision = (...paths) => ({ id: "route", type: "decision", paths });
const path = (steps, finish = false) => ({ steps, finish });
for (const [name, change, steps, want] of [
  ["a reviewed change", {}, [agent(), approval], "lead"],
  ["nobody coordinates", { team: { dev: base.team.dev } }, [agent(), approval], ""],
  ["no team", { team: undefined }, [agent(), approval], ""],
  ["the team launches tasks already", { tools: [{ name: "task.submit", kind: "hub", workflows: ["other"] }] }, [agent(), approval], ""],
  ["another tool does not count", { tools: [{ name: "mail", kind: "mail" }] }, [agent(), approval], "lead"],
  ["the coordinator does a step", {}, [agent({ profile: "lead" }), approval], ""],
  ["the coordinator does a step by role", {}, [agent({ role: "Coordinator" }), approval], ""],
  ["the coordinator does a step of a path", {}, [decision(path([agent({ profile: "lead" })]), path([])), approval], ""],
  ["another coordinator is free", { team: { ...base.team, pilot: role("Coordinator", "dev") } }, [agent({ profile: "lead" }), approval], "pilot"],
  ["nobody reviews", {}, [agent()], ""],
  ["work after the review", {}, [agent(), approval, agent()], ""],
  ["a tool after the review", {}, [agent(), approval, { id: "send", type: "tool" }], "lead"],
  ["a path ends without a review", {}, [agent(), decision(path([], true), path([])), approval], ""],
  ["a path ends after its review", {}, [agent(), decision(path([approval], true), path([])), approval], "lead"],
  ["no steps", {}, [], ""],
]) assert.deepEqual(logic.workflowLaunchers({ ...base, ...change }, steps), want ? [want] : [], name);

// Once the team launches tasks, whoever does is asked for each workflow, and always for one that they launch.
const launching = { ...base, profiles: { ...base.profiles, lead: { adapter: "claude", tools: ["task.submit"] } }, team: { ...base.team, ann: role("Planner", "lead") }, tools: [{ name: "task.submit", kind: "hub", workflows: ["other"] }] };
for (const [name, change, steps, want, id] of [
  ["a reviewed change", {}, [agent(), approval], ["ann", "lead"]],
  ["one who launches does a step", {}, [agent({ profile: "lead" }), approval], []],
  ["nobody reviews", {}, [agent()], []],
  ["it sends work", {}, [{ id: "send", type: "workflow" }, approval], []],
  ["the list is full", { tools: [{ ...launching.tools[0], workflows: Array.from({ length: 16 }, (_, i) => "w" + i) }] }, [agent(), approval], []],
  ["there is no list", { tools: [{ name: "task.submit", kind: "hub" }] }, [agent(), approval], []],
  ["one of the list that lost its review", {}, [agent()], ["ann", "lead"], "other"],
]) assert.deepEqual(logic.workflowLaunchers({ ...launching, ...change }, steps, id), want, name);

const published = { ...base, workflows: { fix: { projects: ["shop"], steps: [] }, all: { projects: ["shop", "web"], steps: [] }, loose: { steps: [] } } };
for (const [workflow, projects] of [["fix", undefined], ["all", ["shop", "web"]], ["loose", undefined]]) {
  const next = logic.withLauncher(published, "lead", workflow);
  assert.deepEqual(next.tools, [{ name: "task.submit", kind: "hub", workflows: [workflow], ...(projects && { projects }), max_children: 3 }]);
  assert.deepEqual([next.profiles.lead.tools, next.profiles.dev.tools], [["mail", "task.submit"], undefined]);
}
assert.equal(published.tools, undefined);
assert.deepEqual(published.profiles.lead.tools, ["mail"]);
`, "logic.js")
}

// What a task sent is counted by step, and a cancel says every task that stops with it.
func TestSentTasks(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const workflows = {plan: {steps: [{id: "split", type: "agent"}, {id: "send", type: "workflow", workflow: "build"}]}, build: {steps: [{id: "again", type: "workflow", workflow: "leaf"}]}, leaf: {steps: [{id: "do", type: "agent"}]}};
const sent = (seq, step, tasks, wait) => ({seq, kind: "tasks_sent", step: step === "send" ? 1 : 0, data: {step, tasks, ...(wait && {wait})}});
const task = (id, workflow, status, more) => ({id, workflow, status, source: "workflow", ...more});
const plan = task("p", "plan", "waiting", {source: "operator", step: 1, reason: "waiting for workflow tasks a, b, c"});
const tasks = [plan, task("a", "build", "waiting", {parent_id: "p", step: 0}), task("b", "build", "succeeded", {parent_id: "p"}), task("a1", "leaf", "running", {parent_id: "a", step: 0}), task("a2", "leaf", "running", {parent_id: "a", step: 0})];
const events = new Map([["p", [sent(9, "send", ["a", "b", "c"], true), sent(3, "send", ["old"], true)]], ["a", [sent(2, "again", ["a1"], true)]]]);
const batches = (of) => logic.sentBatches({task: of, tasks, events: events.get(of.id), workflows});
const [batch] = batches(plan);
assert.deepEqual({...batch, tasks: batch.tasks.map(({id, status}) => [id, status])}, {step: "send", target: "build", waits: true, tasks: [["a", "waiting"], ["b", "succeeded"], ["c", undefined]], total: 3, left: 2, succeeded: 1}, "the last batch counts");
assert.deepEqual(batches(tasks[3]), []);
const open = new Set(["running", "waiting"]);
assert.deepEqual(logic.stoppedWith(plan, batches, open).map(({id}) => id), ["a", "a1"], "a2 goes on: nobody waits for it");
events.set("p", [sent(9, "send", ["a", "b"], false)]);
assert.deepEqual(logic.stoppedWith(plan, batches, open), [], "nobody waits, so nothing stops");
assert.deepEqual(tasks.slice(0, 2).concat({parent_id: "p", source: "agent"}, {parent_id: "p", source: "recovery"}).map(logic.parentLink), ["launched", "part", "launched", "retry"]);
for (const [reason, code, params] of [
  ["waiting for workflow tasks a, b", "send_waiting", {}], ["waiting to resume sending work", "send_paused", {}],
  ["sent_task_failed: 2 of 5 tasks failed (a, b)", "send_failed", {failed: "2", total: "5"}],
]) {
  const found = logic.failureReason(reason);
  assert.equal(found.code, code);
  for (const [name, value] of Object.entries(params)) assert.equal(found.params[name], value);
}

// Work that a task sent is under that task, and nobody works on a task that only waits for it.
const nowMs = Date.parse("2026-12-26T02:00:00Z");
const queued = (at) => [{seq: 1, kind: "queued", at}];
const started = logic.intake({tasks: tasks.slice(1, 3), eventsByTask: new Map([["a", queued("2026-12-26T01:59:00Z")], ["b", queued("2026-12-26T01:58:00Z")]]), nowMs, windowMs: 3600000});
assert.deepEqual(started.groups.map(({kind, name, count}) => [kind, name, count]), [["workflow", "p", 2]]);
`, "logic.js")
}

// A workflow that sends work follows the new names of what the other one asks for, and keeps the project that it uses.
func TestSendersFollowTheirTarget(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const text = { type: "string", max_bytes: 80 };
const send = (more) => ({ id: "send", type: "workflow", workflow: "build", ...more });
const config = {
  projects: { app: { root: "/a" }, docs: { root: "/d" } },
  workflows: {
    build: { projects: ["app", "docs"], inputs: { task: text, note: text }, steps: [{ id: "do", type: "agent", profile: "dev" }] },
    plain: { projects: ["app"], inputs: { task: text }, steps: [send()] },
    says: { projects: ["app"], inputs: {}, steps: [{ id: "route", type: "decision", paths: [{ name: "a", steps: [send({ project: "docs", with: { task: { value: "x" }, note: { from: "task.id" } } })] }] }] },
    other: { projects: ["app"], inputs: { task: text }, steps: [send({ workflow: "plain" })] },
  },
};
const edit = (inputs) => logic.applyWorkflowEdit(config, { originalName: "build", name: "build", inputs });
const { workflows } = edit([{ ...text, originalName: "task", name: "goal" }, { ...text, originalName: "note", name: "note" }]);
assert.deepEqual(workflows.plain.steps[0].with, { goal: { from: "input.task" } }, "it went by its name, and now it says so");
assert.deepEqual(workflows.says.steps[0].paths[0].steps[0].with, { goal: { value: "x" }, note: { from: "task.id" } });
assert.deepEqual(workflows.other, config.workflows.other);
const swapped = edit([{ ...text, originalName: "task", name: "note" }, { ...text, originalName: "note", name: "task" }]).workflows.says.steps[0].paths[0].steps[0].with;
assert.deepEqual(swapped, { note: { value: "x" }, task: { from: "task.id" } });
assert.deepEqual(logic.projectUses(config, "docs"), ["says"]);
`, "logic.js")
}

// A task with parallel branches counts them by name, and each branch reads as a part of its task.
func TestParallelBranches(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const branch = (name, label, ...ids) => ({name, label, steps: ids.map((id) => ({id, type: "agent"}))});
const workflows = {plan: {steps: [{id: "one", type: "agent"}, {id: "both", type: "parallel", branches: [branch("code", "The code", "write", "read"), branch("unit-tests", "", "test"), branch("late", "Late", "wait")]}, {id: "ok", type: "approval"}]}};
const plan = {id: "p", workflow: "plan", status: "waiting", step: 1, inputs: {summary: "Pay it"}};
const part = (id, label, status, step = 0) => ({id, workflow: "plan · " + label, status, step, parent_id: "p", source: "workflow", inputs: plan.inputs});
const tasks = [plan, part("a", "The code", "running", 1), part("b", "unit-tests", "succeeded", 1)];
const events = [{seq: 1, kind: "tasks_sent", step: 1, data: {step: "both", tasks: ["a", "b", "gone"], wait: true}}];
assert.deepEqual(logic.branchOf(tasks[1]), {workflow: "plan", label: "The code"});
assert.deepEqual(logic.branchOf({workflow: "plan · one · two"}), {workflow: "plan", label: "one · two"});
assert.equal(logic.branchOf(plan), null);
assert.deepEqual(tasks.map(logic.taskTitle), ["Pay it", "The code · Pay it", "unit-tests · Pay it"]);
assert.equal(logic.taskTitle({...tasks[1], inputs: {board_id: "GW-7"}}), "The code · GW-7 · plan");

const batches = logic.sentBatches({task: plan, tasks, events, workflows});
assert.deepEqual(batches.map(({branches, total, left, succeeded, waits}) => ({branches, total, left, succeeded, waits})), [{branches: ["The code", "Unit tests", "Late"], total: 3, left: 2, succeeded: 1, waits: true}]);
const states = (own, more) => logic.branchStates({steps: workflows.plan.steps, states: {both: own}, batches: more ?? batches, taken: () => ({})});
assert.deepEqual(states("current"), {write: "done", read: "current", test: "done", wait: "pending"});
assert.deepEqual(states("done", []), {write: "done", read: "done", test: "done", wait: "done"});
assert.deepEqual(states("skipped", []), {write: "skipped", read: "skipped", test: "skipped", wait: "skipped"});

// When a branch fails, only its task asks for the person: the daemon leaves the branches out and says so.
const failed = [{...plan, status: "failed"}, ...["a", "b", "c"].map((id) => ({...part(id, "The code", "failed"), superseded: true}))];
const needs = new Set(logic.attention({inbox: {items: [{kind: "failure", task_id: "p"}]}, tasks: failed}).notices.map((row) => row.taskId));
assert.deepEqual([...needs], ["p"]);
for (const known of [needs, null]) {
  const columns = logic.boardColumns(failed, known);
  assert.deepEqual([columns.needs.map(({id}) => id), columns.done.length], [["p"], 3]);
}

const ids = (name) => logic.workflowSteps(workflows, name)?.map(({id}) => id);
assert.deepEqual([ids("plan"), ids("plan · The code"), ids("plan · unit-tests"), ids("plan · other"), ids("gone")], [["one", "both", "ok"], ["write", "read"], ["test"], undefined, undefined]);
workflows.plan.steps[1].branches[2].label = "The code";
assert.equal(ids("plan · The code"), undefined, "nobody can tell which one it is");
for (const status of ["failed", "rejected", "cancelled"]) assert.deepEqual([logic.canRetry({workflow: "plan", status}), logic.canRetry(part("a", "The code", status))], [true, false]);

for (const [reason, code, params] of [
  ["branch_conflict: unit-tests (goworker/t1) and code (goworker/t2) changed a.go, docs/b c.md and 2 more; branch work: unit-tests (goworker/t1), code (goworker/t2)", "branch_conflict", {first: "Unit tests", second: "Code", files: "a.go, docs/b c.md and 2 more", works: "goworker/t1, goworker/t2"}],
  ["the workspace changed since the works started: .env", "branch_blocked", {files: ".env"}],
  ["the works change the submodule lib/x, which cannot be combined", "branch_submodule", {file: "lib/x"}],
]) {
  const found = logic.failureReason(reason);
  assert.equal(found.code, code);
  for (const [name, value] of Object.entries(params)) assert.equal(found.params[name], value);
}
`, "logic.js")
}

func TestAttention(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { attention, returnTime, canRetry, cabinStatus } = require(process.argv[1]);
const nowMs = Date.parse("2026-12-26T15:30Z");
const approval = {kind:"approval", task_id:"a", approval_id:"ap", hash:"old"};
const failure = {kind:"failure", task_id:"b", status:"failed", reason:"checks", step:0};
const ready = {kind:"ready", task_id:"r", status:"succeeded", step:2};
const at = new Date(nowMs - 1000).toISOString();
const eventsByTask = {b:[{kind:"failed", at}], r:[{kind:"succeeded", at}]};
const inbox = {items:[approval, failure], ready:[ready]};
const state = (stored, time = nowMs) => attention({inbox, stored, eventsByTask, nowMs:time});
const { decisions:[a], notices:[b,r] } = state();
const save = (row, action, until = action === "dismiss" ? null : nowMs + 3600000) => ({[row.key]:{print:row.print, action, at:nowMs, until}});
for (const [name, stored, later] of [
  ["dismiss cannot hide a decision", save(a,"dismiss"), 0],
  ["later", save(a,"later"), 1],
  ["tomorrow", save(a,"later",returnTime(0, nowMs)), 1],
  ["wrong type", save(a,"later","tomorrow"), 0],
  ["too long", save(a,"later",nowMs+86400001), 0],
  ["damaged", {[a.key]: null}, 0],
]) {
  const result = state(stored);
  assert.equal(result.decisions.length, 1, name);
  assert.equal(result.later.length, later, name);
}
const postponed = save(a,"later");
assert.equal(state(postponed, returnTime(1, nowMs)).decisions[0].returned, true);
approval.hash = "new";
assert.equal(state(postponed).decisions[0].changed, true);
assert.equal(state(postponed).later.length, 0);
approval.hash = "";
assert.equal(state(postponed).decisions[0].print, "");
const hidden = {...save(b,"dismiss"), ...save(r,"dismiss")};
assert.equal(state(hidden).dismissed.length, 2);
assert.deepEqual(state(save(r,"dismiss")).notices.map(row => row.kind), ["failed"]);
eventsByTask.b.push({kind:"failed", at:new Date(nowMs).toISOString()}, {kind:"agent_message",at});
assert.equal(state(hidden).notices[0].changed, true);
eventsByTask.b = [];
assert.equal(state(hidden).notices[0].print, "");
assert.equal(canRetry({status:"failed", resolves:"t"}), false);
for (const [item, want] of [
  [{kind:"failure",status:"interrupted",holds:"repo"}, "decisions"],
  [{kind:"failure",status:"interrupted"}, "notices"],
  [{kind:"trigger",trigger_id:"mail"}, "notices"],
  [{kind:"delivery",conflicts:["a"]}, "notices"],
  [{kind:"budget"}, "decisions"], [{kind:"budget",resume_at:at}, null],
  [{kind:"coordinator"}, "decisions"], [{kind:"autonomy_paused"}, null], [{kind:"disk",reason:"full"}, null],
  [{kind:"paused",reason:"login_required"}, "decisions"],
  [{kind:"paused",reason:"provider_limit",resume_at:at}, null],
]) {
  const result = attention({inbox:{items:[item]},nowMs});
  assert.deepEqual(Object.keys(result).filter(k => result[k].length), want ? [want] : [], JSON.stringify(item));
}
const tasks = [{id:"first",seq:1,status:"queued"}, {id:"later",seq:2,status:"queued"}];
const members = [{name:"dev", queued:["first"]}];
const gauge = {id:"codex", exhausted:true, members:["dev"], renewsAt:new Date(nowMs+60000).toISOString()};
const status = gauges => cabinStatus({tasks, members, gauges, nowMs});
assert.equal(status([gauge]).next.provider, "codex");
assert.equal(status([{...gauge, members:[]}]).next.member, "dev");
assert.equal(status([]).next.task.id, "first");
`, "logic.js")
}
