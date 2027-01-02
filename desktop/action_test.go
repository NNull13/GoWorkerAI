package main

import "testing"

// An approval with an action shows it, sends the corrected data, and asks for the name of a protected
// branch and for what is missing.
func TestApprovalOfAnAction(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
const approval = (action) => ({ id: "ap_1", task_id: "t_1", hash: "h1", state: "pending", revisions: 0, max_revisions: 0, expires_at: "2030-01-01T00:00:00Z",
  action: { step: "s", name: "tell", kind: "code", data: {}, why: "policy", ...action } });
function open(action) {
  const { context, $ } = makeWindow();
  const sent = [];
  Object.assign(context, {
    GoWorkerLogic: logic, checksSignal: () => "", reviewerSignal: () => "", rulesSignal: () => "", post: (body) => JSON.parse(body),
    request: (url, body) => body ? (sent.push(body), Promise.resolve({})) : new Promise(() => {}), icon: () => "",
    toolbox: { functions: [{ name: "tell", published: true, inputs: [{ name: "to", type: "string" }, { name: "times", type: "integer", optional: true }], outputs: [] }] }, connections: () => [], connectionActs: () => true,
    activeTab: "", selectedTaskId: "", setFeedback: () => {}, first: approval(action),
  });
  load(context, ...process.argv.slice(2));
  const find = (node, id) => node && (node.id ?? node.attributes?.id) === id ? node : (node?.children ?? []).map((child) => find(child, id)).find(Boolean);
  const dom = (id) => find($("decision-panel"), id) ?? $(id);
  context.document.getElementById = context.$ = dom;
  const byClass = (node, name) => node?.className?.split?.(" ").includes(name) ? node : (node?.children ?? []).map((child) => byClass(child, name)).find(Boolean);
  context.document.querySelector = (selector) => selector.startsWith("#decision-form ") ? byClass(dom("decision-form"), selector.split(".")[1]) : null;
  const run = (code) => vm.runInContext(code, context);
  run("let activeApproval = null, shownApprovalKey = null, currentSnapshot = {tasks: [{id: 't_1'}]}; renderApproval(first)");
  const modes = $("decision-panel").children[0].children[1].children.map(({ dataset }) => dataset.mode);
  return { run, dom, byClass: (name) => byClass($("decision-panel"), name), sent, modes, error: () => dom("decision-error").textContent, decide: (mode) => run("openDecisionMode('" + mode + "'); submitDecision(first)") };
}

(async () => {
  let page = open({ data: { to: "ana" } });
  assert.deepEqual(page.modes, ["approve", "skip", "reject"]);
  await page.decide("approve");
  assert.deepEqual(page.sent, [{ approve: true, hash: "h1", reason: "" }], "what nobody corrected is not sent");

  page = open({ data: { to: "ana" } });
  const to = page.dom("action-to"), times = page.dom("action-times");
  to.value = "eva"; to.oninput();
  times.value = "2"; times.oninput();
  await page.decide("approve");
  assert.deepEqual(page.sent[0].data, { to: "eva", times: 2 });

  page = open({ data: {}, required: ["to"], why: "failed", detail: "to has no value" });
  await page.decide("approve");
  assert.match(page.error(), /action.missing/);
  assert.equal(page.sent.length, 0);

  page = open({ name: "merge", kind: "builtin", data: { into: "main" }, fixed: true, target: { branch: "main", protected: "main" }, why: "protected" });
  await page.decide("approve");
  assert.match(page.error(), /action.protected/);
  page.dom("action-protected").value = "main";
  await page.decide("approve");
  assert.deepEqual(page.sent, [{ approve: true, hash: "h1", reason: "", confirm_protected: "main" }]);

  // The branch in the remote can be corrected, and what the action changes follows it.
  page = open({ name: "open_pull_request", kind: "builtin", data: { title: "A", into: "main", branch: "fix/a", draft: false }, target: { branch: "fix/a", default_branch: "goworker/t_1", after: "ready" } });
  const shown = (node) => [node?.textContent, ...(node?.children ?? []).flatMap((child) => typeof child === "string" ? [child] : shown(child))].filter(Boolean);
  const changes = () => shown(page.byClass("action-target")).join("");
  assert.equal(changes(), "fix/a");
  const branch = page.dom("action-branch");
  branch.value = "fix/b"; branch.oninput();
  assert.equal(changes(), "fix/b");
  branch.value = ""; branch.oninput();
  assert.equal(changes(), "goworker/t_1", "without a name it says the one that the remote gets");
  branch.value = "fix/b"; branch.oninput();
  await page.decide("approve");
  assert.equal(page.sent[0].data.branch, "fix/b");

  page = open({ data: { to: "ana" }, why: "uncertain" });
  assert.deepEqual(page.modes, ["approve", "done", "skip", "reject"]);
  await page.decide("done");
  await page.decide("skip");
  assert.deepEqual(page.sent.map(({ approve, answer }) => [approve, answer]), [[true, "done"], [true, "skip"]]);
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/tool_editor.js", "app/views/tool_step.js", "app/views/action.js", "app/views/approval.js")
}

// On a phone the text of an action takes the whole width and is as tall as what it says, also while a
// person corrects it. On a wider window the box around the field takes no part in the layout.
func TestActionTextOnAPhone(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
Object.assign(context, { actionEdits: {}, toolbox: { functions: [] }, connections: () => [], connectionActs: () => true, icon: () => "" });
const create = context.document.createElement;
context.document.createElement = (tag) => Object.assign(create(tag), { tagName: tag.toUpperCase() });
load(context, ...process.argv.slice(2));
context.action = { name: "tell", kind: "code", why: "policy", data: { body: "Hello\nAna", times: 2 } };
const panel = vm.runInContext("actionPanel(action, () => {})", context);
const [body, times] = panel.children.find(({ className }) => className === "action-data").children.map(({ children }) => children[1]);
assert.equal(body.className, "action-text");
assert.equal(body.dataset.text, "Hello\nAna");
const [field] = body.children;
field.value = "Hello\nAna\nand Eva"; field.oninput();
assert.equal(body.dataset.text, field.value, "the copy follows each correction");
assert.equal(vm.runInContext("actionEdits.body", context), field.value);
assert.equal(times.tagName, "INPUT", "a number has one line and needs no copy");

const css = fs.readFileSync(process.argv[1], "utf8");
assert.match(css, /\n\.action-text \{ display: contents; \}\n@media \(max-width: 520px\) \{\n  \.action-data \.example-field \{ grid-template-columns: minmax\(0, 1fr\); \}\n  \.action-text \{ display: grid;/);
assert.match(css, /\.action-text::after \{ content: attr\(data-text\)[^}]*white-space: pre-wrap/);
`, "style.css", "app/ui.js", "app/views/tool_editor.js", "app/views/tool_step.js", "app/views/action.js")
}

// A step that carries out an action is written as it was read, with when it asks.
func TestActionStep(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const ask_when = { match: "any", rules: [{ field: "write.total", is: "greater_than", value: "100" }, { field: "tell.ok", is: "equals", value: "false" }] };
const start = config([
  { id: "write", type: "agent", profile: "reader", prompt: "Write", output: { fields: [{ name: "total", type: "integer", required: true }] } },
  { id: "pr", type: "action", action: "open_pull_request", with: { branch: { from: "task.id" }, draft: { value: true } } },
  { id: "tell", type: "action", action: "mail", with: { to: { value: "d@e.f" }, subject: { from: "task.id" }, body: { from: "pr.url" } }, approval: "never", on_failure: "continue" },
  { id: "again", type: "action", action: "mail", with: { to: { value: "d@e.f" }, subject: { from: "task.id" }, body: { from: "pr.url" } }, approval: "by_rule", ask_when },
]);
start.tools = [{ name: "mail", kind: "mail", address: "a@b.c", recipients: ["d@e.f"] }];
const { state, context } = flowPage(start, "mail");
const logic = require(process.argv[1]);
const payload = () => context.editorStateToEditPayload(state);
const written = () => logic.applyWorkflowEdit(start, { ...payload(), isNew: false }).workflows.mail;
same(written().steps.slice(1), start.workflows.mail.steps.slice(1));
for (const step of state.steps.slice(1)) assert.equal(context.toolStepProblem(step), "");

// A rule that is not finished says so, and a copy has rules of its own.
state.steps[3].askWhen.rules[0].value = "";
assert.notEqual(context.toolStepProblem(state.steps[3]), "");
const [copy] = context.copySteps([state.steps[3]], new Set(["again"]), new Map());
copy.askWhen.rules.pop();
assert.equal(state.steps[3].askWhen.rules.length, 2);

// The rails have to let the branch of a pull request go out, which a person allows here.
assert.equal(logic.pushAllowed(start, start.workflows.mail.projects, "mail"), false);
state.push = true;
assert.equal(written().rails.git.push, "allow");
assert.equal(logic.pushAllowed(logic.applyWorkflowEdit(start, { ...payload(), isNew: false }), start.workflows.mail.projects, "mail"), true);

// An action that always asks reviews the work that it takes.
const edit = { type: "agent" }, edits = ({ type }) => type === "agent";
for (const [step, gaps] of [[{ type: "action", action: "merge" }, 0], [{ type: "action", action: "merge", approval: "never" }, 1], [{ type: "action", action: "mail" }, 1]]) {
  assert.equal(logic.missingReviews([edit, step], edits).length, gaps, JSON.stringify(step));
}
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/connections.js", "app/views/tools.js", "app/views/tool_editor.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}

// The story of a task goes from the person who approved the action to the action.
func TestStoryOfAnAction(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const workflows = { mail: { steps: [{ id: "write", type: "agent" }, { id: "tell", type: "action", action: "mail" }, { id: "land", type: "action", action: "merge" }] } };
const at = (seq) => new Date(1e12 + seq * 1000).toISOString();
const events = [["member_assigned", 0, { member: "ana" }], ["step_completed", 0, {}], ["awaiting_approval", 1, {}]].map(([kind, step, data], seq) => ({ kind, step, data, seq, at: at(seq) }));
const runs = (status, step) => logic.taskRuns({ task: { workflow: "mail", status, step }, events, workflows, members: [], nowMs: 1e12 + 1e5 }).map(({ who, state }) => [who, state]);
assert.deepEqual(runs("awaiting_approval", 1), [["ana", "done"], ["you", "need"], ["mail", "todo"], ["merge", "todo"]]);
events.push(...[["approval_approved", 1, {}], ["tool_started", 1, {}], ["step_completed", 1, { output: "{}" }], ["awaiting_approval", 2, {}], ["approval_approved", 2, {}], ["step_completed", 2, { output: "{}", skipped: true }]].map(([kind, step, data], i) => ({ kind, step, data, seq: i + 3, at: at(i + 3) })));
assert.deepEqual(runs("succeeded", 3), [["ana", "done"], ["you", "ok"], ["mail", "done"], ["you", "ok"], ["merge", "stopped"]]);
`, "logic.js")
}

// Descriptions and the permission to ask go through the editor and back, and what is off is not written.
func TestWorkflowDescriptionsAndQuestions(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const logic = require(process.argv[1]);
const start = config([{ id: "write", type: "agent", profile: "reader", prompt: "Write", asks: true }]);
start.workflows.mail.description = "Answers a customer.";
start.workflows.mail.inputs = { mail: { type: "string", required: true, max_bytes: 4000, description: "The whole mail." } };
const { state, context } = flowPage(start, "mail");
const written = () => logic.applyWorkflowEdit(start, { ...context.editorStateToEditPayload(state), isNew: false }).workflows.mail;
same(written(), start.workflows.mail);
state.description = " ";
state.inputs[0].description = "";
state.steps[0].asks = false;
const plain = written();
assert.equal("description" in plain, false);
assert.equal("description" in plain.inputs.mail, false);
assert.equal("asks" in plain.steps[0], false);
for (const [path, section, field] of [
  ["workflows.mail.description", "description", undefined],
  ["workflows.mail.inputs.mail.description", "input", "description"],
  ["workflows.mail.steps[0].asks", "step", "asks"],
]) {
  const mapped = logic.workflowFieldForPath(path, "mail");
  assert.equal(mapped.section, section, path);
  assert.equal(mapped.field, field, path);
}
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/connections.js", "app/views/tools.js", "app/views/tool_editor.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}
