package main

import (
	"testing"
)

// What an agent did stands under the name of its step, and what arrives while the person reads
// above is counted and not scrolled to.
func TestAgentActivity(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.document.getElementById = $;
context.GoWorkerLogic = require(process.argv[1]);
context.timestamp = () => "";
context.formatTime = String;
const list = $("transcript-list");
Object.defineProperty(list, "childElementCount", { get: () => list.children.length });
const audit = $("event-list");
Object.defineProperty(audit, "childElementCount", { get: () => audit.children.length });
Object.assign(list, { scrollHeight: 500, clientHeight: 100, scrollTop: 400 });
load(context, process.argv[2], process.argv[3], process.argv[4]);
const say = (step, text, kind = "agent_message") => ({ kind, at: "2026-01-01T00:00:00Z", data: { step_id: step, text } });
context.first = [say("read", "One"), say("read", "ls", "agent_tool_call"), say("write", "Two")];
const run = (code) => vm.runInContext(code, context);
run("appendEvents(first, true)");
assert.deepEqual(list.children.map((row) => row.className), ["transcript-step", "transcript-entry is-words", "transcript-entry", "transcript-step", "transcript-entry is-words"]);
assert.equal($("transcript-new").hidden, true);
for (const [given, want] of [
  [{command: "go test ./...\nls", description: "Run"}, "go test ./...\nls"],
  [{file_path: "a.go"}, "a.go"],
  [{file_path: "a.go", old: "x\ny", all: true}, "file_path: a.go\nold:\nx\ny\nall: true"],
  [["a"], '["a"]'],
]) assert.equal(context.GoWorkerLogic.toolCallText(JSON.stringify(given)), want);
assert.equal(context.GoWorkerLogic.toolCallText('{"command":"cut'), '{"command":"cut');
context.calls = [say("read", '{"command":"ls -la"}', "agent_tool_call")];
run("appendEvents(calls, true)");
assert.equal(list.children.at(-1).children.at(-1).textContent, "ls -la");
run("appendEvents(first, true)");
list.scrollTop = 100;
context.more = [say("write", "Three"), say("write", "Four")];
run("appendEvents(more)");
assert.equal(list.scrollTop, 100, "the reader stays where they are");
assert.equal(run("unreadEntries"), 2);
assert.equal($("transcript-new").hidden, false);
list.scrollTop = 400;
run("initTranscript()");
list.listeners.scroll();
assert.equal($("transcript-new").hidden, true, "reaching the end clears the count");
run("appendEvents(first, true)");
assert.equal(list.children[0].className, "transcript-step", "another reading starts with its step");
`, "logic.js", "app/state.js", "app/ui.js", "app/views/task.js")
}

// A delivery comes after the end of a task and does not make it longer.
func TestTaskTimeEndsWithTheTask(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.spanText = (ms) => ms / 1000 + "s";
context.cancellableStatuses = new Set(["running"]);
context.waitsToStart = () => false;
context.GoWorkerLogic = { stepPosition: () => ({}), takenPaths: () => ({}), workflowSteps: () => [] };
vm.runInContext('var shownTaskId = "t_1", currentSnapshot = {tasks: [{id: "t_1", status: "succeeded"}]};', context);
const source = fs.readFileSync(process.argv[1], "utf8");
vm.runInContext(source.slice(source.indexOf("function updateSummaryTimes"), source.indexOf("// detailKinds are")), context);
const at = (second) => new Date(second * 1000).toISOString();
const events = [{kind: "queued", at: at(0)}, {kind: "succeeded", at: at(33)}];
for (const later of [[], [{kind: "delivered", at: at(400)}]]) {
  context.updateSummaryTimes([...events, ...later]);
  assert.match($("task-summary-times").textContent, /task.took.*"33s"/);
}
`, "app/views/task.js")
}

// sentPage is a task that waits for the tasks that its workflow sent.
const sentPage = fakeWindow + `
function sentPage(lang) {
  const window = makeWindow();
  const { context, $ } = window;
  context.localStorage = { getItem: () => lang, setItem() {} };
  context.document.addEventListener = () => {};
  context.document.getElementById = $;
  load(context, process.argv[1], process.argv[2], process.argv[3]);
  const requests = [];
  Object.assign(context, {
    currentSnapshot: { workflows: { plan: { steps: [{ id: "send", type: "workflow", workflow: "implement" }] }, implement: { steps: [{ id: "work", type: "agent", role: "Implementer" }] } }, tasks: [] },
    currentMembers: [{ name: "ada", role: "Implementer" }], cancellableStatuses: new Set(["queued", "running", "waiting"]),
    taskTitle: ({ title, id }) => title ?? id, badge: (status, handled, text = status) => context.element("i", "", text), requests,
    patchChildren: (node, rows) => node.replaceChildren(...rows),
  });
  load(context, ...process.argv.slice(4));
  Object.assign(context, { openTask: (id) => requests.push("open " + id), sendAction: async (url) => { requests.push(url); } });
  const task = (id, status, more) => ({ id, title: id + "-work", workflow: "implement", project: "app", status, step: 0, source: "workflow", parent_id: "p", inputs: {}, ...more });
  const plan = task("p", "waiting", { workflow: "plan", source: "operator", parent_id: undefined });
  const show = (children, wait = true) => {
    context.currentSnapshot.tasks = [plan, ...children];
    context.taskEvents.set("p", [{ seq: 1, kind: "tasks_sent", step: 0, at: "2026-12-26T01:00:00Z", data: { step: "send", tasks: children.filter(({ source }) => source === "workflow").map(({ id }) => id), ...(wait && { wait }) } }]);
    context.plan = plan;
    vm.runInContext("renderTaskChildren(plan); renderCancel(plan);", context);
  };
  const words = (node) => [node.textContent, ...node.children.map((child) => typeof child === "string" ? child : words(child))].filter(Boolean).join(" ");
  return Object.assign(window, { task, plan, show, words, requests });
}
`

func TestSentTasksOnTheTask(t *testing.T) {
	t.Parallel()
	runNode(t, sentPage+`
const { context, $, show, task, words, requests, plan } = sentPage("en");
context.taskEvents.set("a", [{ seq: 1, kind: "member_assigned", step: 0, at: "2026-12-26T01:00:00Z", data: { member: "ada" } }]);
const sent = [task("a", "running"), task("b", "succeeded"), task("c", "queued", { project: "docs" })];
show([...sent, task("r", "running", { source: "agent" })]);
const [group] = $("task-sent").children;
assert.equal(words(group), "Sent to Implement Waiting for 2 of 3 tasks running a-work a ada works succeeded b-work b queued c-work c docs");
assert.equal($("task-children-list").children.length, 1, "what it launched otherwise is apart");
group.children[2].children[0].children[1].onclick();
assert.deepEqual(requests, ["open a"]);
show(sent.map((one) => ({ ...one, status: "succeeded" })));
assert.match(words($("task-sent")), /3 of 3 tasks ended well/);
assert.equal($("task-children").hidden, true);
show(sent, false);
assert.match(words($("task-sent")), /3 tasks sent. This one goes on without waiting for them./);
show([]);
assert.match(words($("task-sent")), /The list was empty/);

// To wait for them is no problem, so it does not look like one.
show(sent);
Object.assign(context, { waiting: { ...plan, reason: "waiting for workflow tasks a, b, c" } });
vm.runInContext("renderReason(waiting)", context);
assert.deepEqual([$("task-reason").className, $("task-reason").textContent], ["task-note", "It goes on when the tasks that it sent end."]);

// Tasks that only wait for a busy member say so, by the name of the one or the role of several.
context.currentMembers = [{ name: "ada", role: "Implementer", running: ["a"], queued: ["d"] }];
vm.runInContext("currentMembers = context.currentMembers", Object.assign(context, { context }));
const busy = task("d", "running");
show([busy]);
assert.match(words($("task-sent")), /Waiting for ada d-work d$/);
context.currentMembers.push({ name: "bob", role: "Implementer", queued: ["d"] });
show([busy]);
assert.match(words($("task-sent")), /Waiting for Implementer d-work d$/);
context.currentMembers.length = 1;

const es = sentPage("es");
es.show(sent);
assert.match(es.words(es.$("task-sent")), /Enviado a Implement Espera 2 de 3 tareas/);
`, "logic.js", "i18n.js", "app/ui.js", "app/views/task.js")
}

// A cancel that stops more tasks says which ones first. The question stays while the task is drawn again.
func TestCancelStopsTheTasksItWaitsFor(t *testing.T) {
	t.Parallel()
	runNode(t, sentPage+`
const { $, show, task, words, requests } = sentPage("en");
const children = [task("a", "running"), task("b", "succeeded")];
show(children);
$("cancel-task-button").onclick();
assert.deepEqual(requests, []);
assert.equal($("mission-confirm").hidden, false);
assert.match($("mission-confirm-title").textContent, /Cancelling it also stops them/);
assert.equal($("mission-confirm-list").children.length, 1);
assert.match(words($("mission-confirm-list")), /a-work/);
show(children);
assert.equal($("mission-confirm").hidden, false);
$("mission-confirm-no").onclick();
assert.equal($("mission-confirm").hidden, true);
$("cancel-mission-button").onclick();
assert.equal($("mission-confirm-list").children.length, 2);
$("mission-confirm-yes").onclick();
assert.deepEqual(requests.splice(0), ["./tasks/p/cancel?tree=true"]);
$("cancel-task-button").onclick();
$("mission-confirm-yes").onclick();
assert.deepEqual(requests.splice(0), ["./tasks/p/cancel"]);

// A task that waits for nobody stops at once.
$("cancel-task-button").onclick();
show(children, false);
assert.equal($("mission-confirm").hidden, true, "there is nothing left to ask");
$("cancel-task-button").onclick();
assert.deepEqual(requests, ["./tasks/p/cancel"]);
`, "logic.js", "i18n.js", "app/ui.js", "app/views/task.js")
}

// A parallel step lists its branches by label, with who works on each, and a branch says what it is part of.
func TestBranchesOnTheTask(t *testing.T) {
	t.Parallel()
	runNode(t, sentPage+`
for (const [lang, waiting, ended, conflict, failed, heading] of [
  ["en", /Waiting for 1 of 3 branches/, /3 of 3 branches ended well/, /^Code and Docs changed the same part of a\.go\. Nothing was lost: .*its own Git branch: goworker\/t1, goworker\/t2\.$/, /^1 of the 3 branches did not end well\. What the others changed stays on their own Git branches\.$/, /^At the same time: Send /],
  ["es", /Espera 1 de 3 ramas/, /3 de 3 ramas termin/, /^Code y Docs cambiaron la misma parte de a\.go\. No se perdió nada: .*su propia rama de Git: goworker\/t1, goworker\/t2\.$/, /^1 de las 3 ramas no termin/, /^Al mismo tiempo: Send /],
]) {
  const { context, $, show, task, words, requests, plan } = sentPage(lang);
  const branch = (name, label) => ({ name, label, steps: [{ id: "do-" + name, type: "agent" }] });
  context.currentSnapshot.workflows.plan.steps = [{ id: "send", type: "parallel", branches: [branch("code", "The code"), branch("docs"), branch("tests")] }];
  context.taskEvents.set("a", [{ seq: 1, kind: "member_assigned", step: 0, at: "2026-12-26T01:00:00Z", data: { member: "ada" } }]);
  context.stepKindLabel = (kind) => context.t("workflows.step.kind." + kind);
  const branches = [task("a", "running", { workflow: "plan · The code" }), task("b", "succeeded", { workflow: "plan · docs" }), task("c", "succeeded", { workflow: "plan · tests" })];
  show(branches);
  const text = words($("task-sent"));
  assert.match(text, waiting);
  assert.match(text, heading);
  assert.match(text, /running The code a .*ada.* succeeded docs b succeeded tests c$/);
  $("task-sent").children[0].children[2].children[0].children[1].onclick();
  assert.deepEqual(requests.splice(0), ["open a"]);
  const says = (reason, of = plan) => { Object.assign(context, { reason, of }); return vm.runInContext("reasonText(reason, of)", context); };
  assert.match(says("branch_conflict: code (goworker/t1) and docs (goworker/t2) changed a.go; branch work: code (goworker/t1), docs (goworker/t2)"), conflict);
  assert.match(says("sent_task_failed: 1 of 3 tasks failed (a)"), failed);
  show(branches.map((one) => ({ ...one, status: "succeeded" })));
  assert.match(words($("task-sent")), ended);

  // To wait for the branches is no problem, and a branch says where its changes are.
  const line = (task, parent) => {
    Object.assign(context, { task, parent });
    vm.runInContext("renderReason(task, parent)", context);
    const { hidden, className, textContent } = $("task-reason");
    return hidden ? null : [className, textContent];
  };
  const part = { ...branches[0], status: "succeeded", reason: "", delivery: { branch: "goworker/a" } };
  const work = (name) => context.t("task.branch.work." + name, { branch: "goworker/a" });
  assert.deepEqual(line({ ...plan, reason: "waiting for workflow tasks a, b, c" }), ["task-note", context.t("failure.reason.send_waiting_branches")]);
  assert.deepEqual(line({ ...plan, status: "running", reason: "odd" }), ["task-reason", context.t("task.reason", { reason: "odd" })]);
  assert.equal(line(plan), null);
  for (const [status, want] of [["waiting", "waiting"], ["awaiting_approval", "joined"], ["succeeded", "deleted"], ["failed", "kept"], ["cancelled", "kept"]]) {
    assert.deepEqual(line(part, { ...plan, status }), ["task-note", work(want)], status);
  }
  assert.match(work("kept"), /goworker\/a\.$/);
  assert.equal(line({ ...part, reason: "no changes to deliver" }, plan), null);
  for (const status of ["waiting", "awaiting_approval", "succeeded", "failed", "cancelled"]) {
    assert.equal(line({ ...part, delivery: null }, { ...plan, status }), null, status);
  }
  assert.equal(line({ ...part, workflow: "implement" }, plan), null);
}
`, "logic.js", "i18n.js", "app/ui.js", "app/views/task.js")
}

func TestResolveDelivery(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, calls} = makeWindow();
Object.assign(context, {
  actionsSending:new Set(), taskIntegration:new Map(), submittedTaskId:null,
  post:body=>({body}), refreshState:()=>calls.push("refresh"),
  request:async (url,opts)=>{calls.push([url,opts?.body]); return opts ? {id:"r",deduplicated:true} : {integration:{into:"main"}};},
  setFeedback:(text,tone)=>calls.push([text,tone]), element:tag=>new context.FakeNode(tag),
  errorText:err=>err.message,
});
load(context,process.argv[1]);
(async()=>{
  await context.resolveDelivery("t");
  assert.equal(context.submittedTaskId, "r");
  assert.deepEqual(calls[1],["./tasks/t/resolve",'{"into":"main"}']);
  assert.equal($("action-feedback").children.length,1);
  context.request = async()=>{throw Error("conflict");};
  await context.resolveDelivery("t","main");
  assert.deepEqual(calls.at(-1),["conflict","red"]);
  assert.equal(context.actionsSending.size,0);
})().catch(err=>{ console.error(err); process.exitCode=1; });
`, "app/views/task.js")
}

func TestResolutionLinks(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context,$} = makeWindow();
Object.assign(context,{
  currentSnapshot:{tasks:[{id:"redo",integration:{state:"delivered"}}]}, taskIntegration:new Map(),
  daemonLive:()=>true, openTask:id=>context.opened=id, element:(tag,cls,text)=>Object.assign(new context.FakeNode(tag),{textContent:text}),
  patchChildren:(node,children)=>node.replaceChildren(...children),
});
load(context,process.argv[1]);
const links=$("resolution-links");
assert.equal(context.renderResolutionLinks({id:"original",integration:{state:"failed"},resolved_by:["redo"]}),"redo");
assert.match(links.children[0].textContent,/resolve.solved/);
links.children[0].onclick();
assert.equal(context.opened,"redo");
context.renderResolutionLinks({id:"redo",status:"cancelled",resolves:"original"});
links.children[0].onclick();
assert.equal(context.opened,"original");
assert.equal(links.children[1].textContent,"resolve.send");
context.renderResolutionLinks({id:"other"});
assert.equal(links.children.length,0);
`, "app/views/task.js")
}

// The page of a task is the last place to say why it stopped, so it has nothing to point to.
func TestBannerSaysWhyTheTaskEnded(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const logic = require(process.argv[1]);
const catalog = new Set(["task.reason_code.cancel_requested", "failure.reason.changed_after_review"]);
for (const [status, reason, want, line] of [
  ["failed", "workspace changed after the last reviewed step; submit a new run", 'failure.reason.changed_after_review{"step":"","why":""}'],
  ["failed", "claude: unexpected end of the answer\nmore", "claude: unexpected end of the answer"],
  ["failed", "check_failed: step test failed with exit status 1; see x\n./greet.go:7:6: Bye redeclared in this block", "cockpit.why.check", "./greet.go:7:6: Bye redeclared in this block"],
  ["failed", "check_failed: step test failed with exit status 1; see x\nFAIL", "cockpit.why.check"],
  ["failed", "", "task.banner.no_reason.failed"],
  ["cancelled", "cancel_requested", "task.reason_code.cancel_requested"],
]) {
  const { context, $ } = makeWindow();
  Object.assign(context, { GoWorkerLogic: logic, icon: () => context.element("span"), has: (key) => catalog.has(key), sentBatchesOf: () => [] });
  load(context, process.argv[2], process.argv[3], process.argv[4]);
  context.task = { id: "t_1", status, reason };
  vm.runInContext("var quotaCountdownTimer = null, currentSnapshot = {tasks: [task]}; renderStopBanner(task)", context);
  assert.equal($("task-stop-banner").children[0].children[0].children[1].textContent, want, reason);
  assert.equal($("task-stop-banner").children[0].children[1]?.textContent, line, reason);
}
`, "logic.js", "app/ui.js", "app/views/flight.js", "app/views/task.js")
}

func TestOutOfScopeBannerUsesRecordedCheckOutput(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
(async () => {
  const { context, $ } = makeWindow();
  const log = "artifacts/t_1/test.log";
  const line = "./greet.go:7:6: Bye redeclared in this block";
  const task = { id: "t_1", status: "failed", reason: "check_failed_out_of_scope: step test; see " + log };
  Object.assign(context, {
    GoWorkerLogic: require(process.argv[1]), quotaCountdownTimer: null, currentSnapshot: { tasks: [task] }, task,
    shownTaskId: task.id, icon: (name) => new context.FakeNode(name),
  });
  load(context, ...process.argv.slice(2));
  Object.assign(context, { appendEvents() {}, updateSummaryTimes() {} });
  context.request = async () => [
    { seq: 1, kind: "check_failed", data: { log, output: "Lines that report a failure:\nFAIL\nEnd of the output:\n" + line } },
    { seq: 2, kind: "check_failed", data: { log: "artifacts/t_1/other.log", output: "other.go:1:1: unrelated" } },
  ];
  const banner = () => $("task-stop-banner").children[0].children;
  vm.runInContext("renderStopBanner(task)", context);
  assert.equal(banner()[0].children[1].textContent, "cockpit.why.check");
  assert.equal(banner()[1], undefined, "only the log path is known");
  await vm.runInContext("loadTaskHistory(task.id)", context);
  assert.equal(banner()[1]?.textContent, line, "the matching check event supplies the diagnostic");
})().catch((error) => { console.error(error); process.exitCode = 1; });
`, "logic.js", "app/ui.js", "app/views/flight.js", "app/views/task.js", "app/api.js")
}
