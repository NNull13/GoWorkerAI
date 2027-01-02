package main

import "testing"

// decidingSteps is a workflow with a decision, in the order of the daemon's step counter:
// classify 0, route 1, draft 2 and its check 3, inner 4, deep 5, answer 6, ok 7.
const decidingSteps = `
const steps = [
  {id: "classify", type: "agent"},
  {id: "route", type: "decision", paths: [{name: "big", label: "Big invoice"}, {name: "zero", finish: true}, {name: "else"}]},
  {id: "draft", type: "agent", check: true, in: [{decision: "route", path: "big"}]},
  {id: "inner", type: "decision", paths: [{name: "a"}, {name: "else"}], in: [{decision: "route", path: "big"}]},
  {id: "deep", type: "agent", in: [{decision: "route", path: "big"}, {decision: "inner", path: "a"}]},
  {id: "answer", type: "agent", in: [{decision: "route", path: "else"}]},
  {id: "ok", type: "approval"},
];
`

// The strip of a task shows the steps that it runs. It folds those of the other paths, and says
// nothing of the ones that a decision still has to choose.
func TestStepsOfATaskWithDecisions(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
`+decidingSteps+`
const strip = (index, status, taken) => logic.stepProgress(steps, index, status, {}, taken).map((step) => step.id + ":" + step.state).join(" ");
for (const [name, index, status, taken, want] of [
  ["before the decision", 0, "running", {}, "classify:current route:pending ok:pending"],
  ["waiting for a person", 1, "paused", {}, "classify:done route:current ok:pending"],
  ["on a path, which names it", 2, "running", {}, "classify:done route:done draft:current inner:pending answer:skipped ok:pending"],
  ["in the check of a path", 3, "failed", {route: "big"}, "classify:done route:done draft:failed inner:pending answer:skipped ok:pending"],
  ["on a path inside another", 5, "running", {}, "classify:done route:done draft:done inner:done deep:current answer:skipped ok:pending"],
  ["below, with every path known", 7, "awaiting_approval", {route: "big", inner: "else"}, "classify:done route:done draft:done inner:done deep:skipped answer:skipped ok:current"],
  ["below, with no path known", 7, "awaiting_approval", {}, "classify:done route:done ok:current"],
  ["ready on another path than the step under the counter", 2, "ready", {route: "else"}, "classify:done route:done draft:skipped inner:skipped deep:skipped answer:current ok:pending"],
  ["ready on a path that finishes the task", 2, "ready", {route: "zero"}, "classify:done route:done draft:skipped inner:skipped deep:skipped answer:skipped ok:skipped"],
  ["finished by a path", 8, "succeeded", {route: "zero"}, "classify:done route:done draft:skipped inner:skipped deep:skipped answer:skipped ok:skipped"],
]) assert.equal(strip(index, status, taken), want, name);
assert.deepEqual(logic.stepProgress(steps, 2, "running")[1].path, {name: "big", label: "Big invoice"});
assert.deepEqual(logic.stepProgress(steps, 7, "running", {}, {route: "gone"})[1].path, {name: "gone"});
assert.deepEqual(logic.stepProgress(steps, 2, "ready", {}, {route: "else"})[1].path, {name: "else"}, "the path taken wins over the counter");
assert.equal(logic.stepProgress(steps, 1, "paused")[1].path, undefined);

for (const [name, index, taken, want] of [
  ["before the decision", 0, {}, {n: 1, total: null, past: false}],
  ["on a path", 2, {}, {n: 3, total: null, past: false}],
  ["on the last path", 6, {}, {n: 3, total: 4, past: false}],
  ["ready on another path than the step under the counter", 2, {route: "else"}, {n: 3, total: 4, past: false}],
  ["ready on a path that finishes the task", 2, {route: "zero"}, {n: null, total: 2, past: true}],
  ["below", 7, {route: "else"}, {n: 4, total: 4, past: false}],
  ["below, with no path known", 7, {}, {n: null, total: null, past: false}],
  ["past the last step", 8, {route: "else"}, {n: null, total: 4, past: true}],
]) assert.deepEqual(logic.stepPosition(steps, index, taken), want, name);
assert.deepEqual(logic.stepPosition(undefined, 3), {n: null, total: 0, past: false});
`, "logic.js")
}

func TestDecisionsOfATask(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
`+decidingSteps+`
const events = [
  {kind: "step_decided", data: {step: "route", path: "big"}},
  {kind: "step_skipped", data: {step: "answer"}},
  {kind: "step_decided", data: {step: "inner", path: "a"}},
];
assert.deepEqual(logic.takenPaths(), {});
assert.deepEqual(logic.takenPaths({events}), {route: "big", inner: "a"});
assert.deepEqual(logic.takenPaths({events, decisions: [{step: "inner", path: "else"}, {step: "last"}]}), {route: "big", inner: "else"});

// A later round repeats the path, and its reason is the one of the first round.
const first = {step: "route", path: "big", by: "rules"};
assert.deepEqual(logic.taskDecisions([first, {step: "route", path: "big", by: "kept", now: "else"}, {step: "inner", path: "a"}]), [
  {decision: first, now: "else"}, {decision: {step: "inner", path: "a"}, now: ""},
]);
assert.deepEqual(logic.taskDecisions([first, {step: "route", by: "kept", now: "else"}, {step: "route", by: "kept"}]), [{decision: first, now: ""}]);
assert.deepEqual(logic.taskDecisions(undefined), []);

assert.deepEqual(logic.ruleField("input.amount"), {step: "", name: "amount"});
assert.deepEqual(logic.ruleField("a.b.kind"), {step: "a.b", name: "kind"});

const waiting = {id: "t_1", workflow: "intake", project: "app", status: "paused", reason: "decision_needed", step: 1};
assert.equal(logic.taskStatus(waiting), "paused_decision_needed");
assert.deepEqual(logic.taskStopBanner(waiting), {kind: "paused_decision_needed", tone: "amber"});
assert.deepEqual(logic.boardColumns([waiting]).needs, [waiting]);
const [alert] = logic.attention({tasks: [waiting], inbox: {items: [{kind: "paused", task_id: "t_1", reason: "decision_needed",
  next_actions: ["goworker choose t_1 big", "goworker choose t_1 zero", "goworker choose t_1 else", "goworker cancel t_1"]}]}}).decisions;
assert.equal(alert.kind, "decision_needed");

const running = {...waiting, status: "running", reason: "", step: 2};
const lanes = (task, taskEvents) => logic.cockpitLanes({tasks: [task], eventsByTask: {t_1: taskEvents}, workflows: {intake: {steps}}, members: [], nowMs: 0})[0];
const summary = ({stepNumber, stepTotal, finishing}) => [stepNumber, stepTotal, finishing];
assert.deepEqual(summary(lanes(running, [])), [3, null, false]);
assert.deepEqual(summary(lanes({...running, step: 7}, events)), [6, 6, false]);
assert.deepEqual(summary(lanes({...running, step: 7}, [])), [null, null, false]);
assert.deepEqual(summary(lanes({...running, step: 8}, events)), [null, 6, true]);
assert.deepEqual(summary(lanes({...running, workflow: "gone"}, events)), [3, null, false]);
const activity = (step, taskEvents) => logic.memberActivity({tasks: [{...running, step}], eventsByTask: {t_1: taskEvents}, workflows: {intake: {steps}},
  members: [{name: "ada", running: ["t_1"]}], nowMs: 0}).get("ada");
assert.deepEqual([activity(7, events).stepNumber, activity(7, events).stepTotal, activity(7, []).stepTotal], [6, 6, null]);
`, "logic.js")
}

// decisionPage loads the page around a task that takes decisions.
const decisionPage = fakeWindow + `
function decisionPage(lang) {
  const window = makeWindow();
  const { context } = window;
  context.localStorage = { getItem: () => lang, setItem() {} };
  context.document.addEventListener = () => {};
  Object.assign(context, {
    Intl, currentSnapshot: { workflows: { intake: { steps } }, tasks: [] }, currentMembers: [], taskPaths: new Map(), taskSteps: new Map(),
    sendAction: (...args) => { window.calls.push(args); },
    openTask: () => {},
  });
  context.FakeNode.prototype.querySelector = function () { return this.children.flatMap((child) => child.children ?? []).find((node) => node.tag === "button"); };
  load(context, ...process.argv.slice(1));
  context.patchChildren = (node, next) => { node.children = next; };
  return window;
}
const text = (node) => typeof node === "string" ? node : [node.textContent, ...(node.children ?? []).map(text)].join("");
`

func TestReasonOfADecision(t *testing.T) {
	t.Parallel()
	runNode(t, decidingSteps+decisionPage+`
const amount = {path: "big", field: "classify.amount", is: "greater_than", value: "1000", got: "1850.5", met: "yes"};
const kind = {path: "big", field: "classify.kind", is: "equals", value: "invoice", got: "Invoice", met: "yes"};
const rule = (field, is, value) => ({step: "route", path: "big", by: "rules", readings: [{path: "big", field, is, value, got: "x", met: "yes"}]});
for (const [name, decision, en, es] of [
  ["rules", {path: "big", label: "Big invoice", by: "rules", readings: [kind, amount]},
    "Big invoice, because Kind is invoice and Amount 1,850.5 is more than 1,000.", "Big invoice, porque Kind es invoice y Amount 1850,5 es más que 1000."],
  ["only the rules met of its path", {path: "big", by: "rules", readings: [{...kind, path: "zero"}, {...kind, met: "no"}, amount]},
    "Big, because Amount 1,850.5 is more than 1,000.", "Big, porque Amount 1850,5 es más que 1000."],
  ["no other", {path: "else", by: "rules", readings: [{...amount, met: "no"}]}, "Otherwise, because no other path matched.", "En otro caso, porque no se cumplió ningún otro camino."],
  ["missing value", {path: "zero", by: "unknown", missing: ["classify.amount"]},
    "Zero, the one chosen in the workflow for when Amount is missing.", "Zero, el elegido en el workflow para cuando falta Amount."],
  ["a person", {path: "big", by: "person", missing: ["classify.kind", "classify.amount"]},
    "Big, chosen by a person because Kind and Amount were missing.", "Big, elegido por una persona porque faltaban Kind y Amount."],
  ["nothing recorded", {path: "big", by: "rules"}, "Big", "Big"],
  ["yes or no", rule("input.urgent", "equals", "true"), "Big, because urgent is yes.", "Big, porque urgent es sí."],
  ["a file", rule("files", "starts_with", "docs/"), "Big, because a changed file starts with “docs/”.", "Big, porque un archivo cambiado empieza con «docs/»."],
  ["no file", rule("files", "not_ends_with", ".go"), "Big, because no changed file ends with “.go”.", "Big, porque ningún archivo cambiado termina con «.go»."],
]) {
  assert.equal(decisionPage("en").context.decisionReason(decision), en, name);
  assert.equal(decisionPage("es").context.decisionReason(decision), es, name);
}
// Every comparison has its sentence, and a number keeps every digit.
const { context } = decisionPage("en");
for (const is of ["equals", "not_equals", "contains", "not_contains", "starts_with", "not_starts_with", "ends_with", "not_ends_with", "greater_than", "less_than"]) {
  assert.match(context.readingText({field: "classify.kind", is, value: "7", got: "7"}), /^Kind [^{}]*7/, is);
}
assert.match(context.readingText({...amount, got: "12345678901234567890.01"}), /12,345,678,901,234,567,890\.01/);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js")
}

func TestQuestionOfADecision(t *testing.T) {
	t.Parallel()
	runNode(t, decidingSteps+decisionPage+`
const { context, $, calls, focused } = decisionPage("en");
const task = {id: "t_1", workflow: "intake", status: "paused", reason: "decision_needed", step: 1};
const buttons = () => $("path-panel").children.at(-1).children;

// The question arrives with the detail of the task. Until then a person can stop it.
context.renderPathPanel(task);
assert.equal($("path-panel").hidden, false);
assert.match(text($("path-panel")), /waits for you to choose its path/);
assert.deepEqual(buttons().map(text), ["Stop task"]);

context.taskPaths.set("t_1", {question: {step: "route", missing: ["classify.amount"], paths: [{name: "big", label: "Big invoice"}, {name: "zero", finish: true}, {name: "else"}]}});
context.renderPathPanel(task);
assert.match(text($("path-panel")), /Which path should this task follow\?I couldn't decide “Route” because Amount is missing\./);
assert.deepEqual(buttons().map(text), ["Follow Big invoice", "Follow Zero (ends the task)", "Follow the other path", "Stop task"]);
for (const button of buttons()) button.onclick();
assert.deepEqual(calls.map(([url, body]) => [url, body]).map((call) => JSON.stringify(call)), [
  '["./tasks/t_1/path",{"decision":"route","path":"big"}]', '["./tasks/t_1/path",{"decision":"route","path":"zero"}]',
  '["./tasks/t_1/path",{"decision":"route","path":"else"}]', '["./tasks/t_1/cancel",null]',
]);
assert.deepEqual(focused, [], "drawing the question again keeps the focus where it is");
context.currentSnapshot.tasks = [task];
context.openQuestion("t_1");
context.renderPathPanel(task);
assert.deepEqual(focused.map(text), ["Follow Big invoice"]);

// The answer takes the button away with the focus on it.
context.document.activeElement = buttons()[2];
context.renderPathPanel({...task, status: "ready", reason: "path_chosen"});
assert.equal(focused.at(-1), $("task-back"));
context.document.activeElement = $("cancel-task-button");
context.renderPathPanel({...task, status: "running", reason: ""});
assert.equal(focused.length, 2, "a focus outside of the question stays");
assert.equal($("path-panel").hidden, true);
assert.equal($("path-panel").children.length, 0);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js")
}

func TestPathsOfATask(t *testing.T) {
	t.Parallel()
	runNode(t, decidingSteps+decisionPage+`
const { context, $ } = decisionPage("en");
context.sentBatchesOf = () => [];
context.taskStepLabel = (step) => step.id + (step.path ? "=" + context.pathName(step.path) : "");
const task = {id: "t_1", workflow: "intake", status: "awaiting_approval", step: 7};
const strip = () => $("task-steps").children.map((item) => item.textContent);
const reasons = () => [...$("task-decisions").children].map(text);

context.renderTaskPaths(task);
assert.deepEqual(strip(), ["✓ 1. classify", "✓ 2. route", "● 3. ok"]);
assert.equal($("task-decisions").hidden, true);

context.taskPaths.set("t_1", {decisions: [{step: "route", path: "else", by: "rules"}, {step: "route", path: "else", by: "kept", now: "big"}]});
context.renderTaskPaths(task);
assert.deepEqual(strip(), ["✓ 1. classify", "✓ 2. route=Otherwise", "✓ 3. answer", "● 4. ok"]);
assert.equal($("task-decisions").hidden, false);
assert.deepEqual(reasons(), ["Route: Otherwise, because no other path matched.Its rules would now give Big. A task keeps its first path.", "3 steps were not neededdraft · inner · deep"]);

// An approval that the rules gave alone does not say that you reviewed the work.
const approved = (kind) => ({seq: 1, step: 7, kind: "approval_approved", data: {actor: {kind}}});
const approval = () => text($("task-map")).includes("Approvalautomatic");
for (const [events, want] of [[["operator"], false], [["auto"], true], [["auto", "operator"], false]]) {
  context.taskEvents.set("t_1", events.map(approved));
  const progress = context.renderTaskPaths({...task, status: "succeeded", step: 8});
  assert.equal(progress.at(-1).auto, want);
  assert.equal(approval(), want, text($("task-map")));
}
context.taskEvents.clear();

// Without the workflow of the task there is no strip, and the reasons stay.
assert.equal(context.renderTaskPaths({...task, workflow: "gone"}).length, 0);
assert.equal(reasons().length, 1);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js")
}

// The question of an agent shows with the detail of the task, and its answer goes with the number of
// that question. A redraw keeps the form, which is why it is keyed by task and question.
func TestQuestionOfAnAgent(t *testing.T) {
	t.Parallel()
	runNode(t, decidingSteps+decisionPage+`
for (const [lang, title, send] of [["en", "An agent asks you", "Send answer"], ["es", "Un agente te pregunta", "Enviar respuesta"]]) {
  const { context, $, calls, focused } = decisionPage(lang);
  const task = {id: "t_1", workflow: "intake", status: "paused", reason: "answer_needed", step: 0};
  const form = () => $("path-panel").children.find((node) => node.tag === "form");
  const logic = context.GoWorkerLogic;
  assert.equal(logic.taskStatus(task), "paused_answer_needed");
  assert.equal(logic.taskStopBanner(task).tone, "amber");

  // Until the detail arrives a person can only stop the task.
  context.renderPathPanel(task);
  assert.equal($("path-panel").hidden, false);
  assert.equal(form(), undefined);

  context.taskPaths.set("t_1", {asked: {number: 2, step: "classify", text: "Which order?\n812 or 813?"}});
  context.renderPathPanel(task);
  assert.ok(text($("path-panel")).startsWith(title + "Which order?\n812 or 813?"));
  assert.equal(form().dataset.key, "answer-t_1-2");
  const [field, button] = form().children;
  assert.equal(text(button), send);
  const submit = () => form().onsubmit({preventDefault() {}});
  field.value = "  \n";
  submit();
  assert.equal(calls.length, 0, "an empty answer is not sent");
  field.value = " 812 ";
  submit();
  $("path-panel").children.at(-1).children[0].onclick();
  assert.deepEqual(calls.map(([url, body]) => JSON.stringify([url, body])), ['["./tasks/t_1/answer",{"number":2,"answer":"812"}]', '["./tasks/t_1/cancel",null]']);
  assert.equal(focused.length, 0, "drawing it again keeps the focus where it is");

  context.renderPathPanel({...task, status: "ready", reason: "answered"});
  assert.equal($("path-panel").hidden, true);
}
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/decisions.js")
}
