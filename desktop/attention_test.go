package main

import "testing"

func TestAttentionStorage(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
let raw = "{";
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), currentSnapshot:{tasks:[]},
  currentInbox:{items:[{kind:"approval",task_id:"a",approval_id:"1",hash:"h"}]},
  localStorage:{getItem:()=>raw, setItem:(_,value)=>{raw=value;}},
  renderCockpit:()=>{}, notifyChoice:{approval:true},
});
$("bell-count").classList = {toggle() {}};
load(context, process.argv[2]);
const run = code => vm.runInContext(code,context);
const row = run("refreshAttention().decisions[0]");
context.row = row;
run('changeAttention([row], "later", 1)');
assert.equal(run("refreshAttention().later.length"),1);
assert.equal($("bell-count").textContent, "1");
assert.equal($("tab-work-count").textContent, "1");
context.localStorage.setItem = () => {throw Error("full");};
run('changeAttention([row], "later", 4)');
assert.equal(run("refreshAttention().later.length"),0);
context.localStorage.getItem = () => {throw Error("blocked");};
assert.equal(run("refreshAttention().decisions.length"),1);
context.currentInbox.items = [];
run("refreshAttention()");
assert.equal($("bell-count").hidden,true);
assert.equal($("tab-work-count").hidden,true);
`, "logic.js", "app/views/attention.js")
}

func TestAttentionRecovery(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context,$} = makeWindow();
const at = new Date(Date.now()-60000).toISOString();
const failure = {kind:"failure", task_id:"f", status:"failed", step:0, reason:"checks failed"};
const ready = ["a","b"].map(task_id=>({kind:"ready",task_id,status:"succeeded",step:1}));
const approval = {kind:"approval",task_id:"d",approval_id:"ap",hash:"hash"};
let raw = "{}", undo, reminders = 0;
class Notification {
  static permission = "granted";
  constructor() { reminders++; }
}
Object.assign(context,{
  GoWorkerLogic:require(process.argv[1]), currentSnapshot:{tasks:[]},
  currentInbox:{items:[failure,approval],ready}, localStorage:{getItem:()=>raw,setItem:(_,value)=>{raw=value;}},
  notifyChoice:{approval:true}, Notification, offerNoticeUndo:rows=>{undo=rows;},
  renderCockpit:()=>{}, element:tag=>new context.FakeNode(tag)
});
for(const item of [failure,...ready])context.taskEvents.set(item.task_id,[{kind:item.status,at}]);
$("bell-count").classList = {toggle(){}};
load(context,process.argv[2]);
const before=context.refreshAttention();
context.changeAttention(before.notices.slice(1),"dismiss");
const after=context.refreshAttention();
assert.deepEqual(after.notices.map(row=>row.taskId),["f"]);
assert.equal(after.dismissed.length,2);
context.changeAttention(undo,"show");
assert.deepEqual(context.refreshAttention().notices.map(row=>row.taskId),["f","a","b"]);
const a=before.decisions[0];
context.changeAttention([a],"dismiss");
assert.equal(context.refreshAttention().decisions.length,1);
context.changeAttention([a],"later",1);
const reload=JSON.parse(raw);
reload[a.key].at=Date.now()-3600000;
reload[a.key].until=Date.now()-1;
raw=JSON.stringify(reload);
assert.equal(context.refreshAttention().later.length,0);
context.refreshAttention();
assert.equal(reminders,1);
context.currentInbox.ready.pop();
context.taskEvents.get("b").push({kind:"delivered",at:new Date().toISOString()});
context.refreshAttention();
assert.equal(JSON.parse(raw)["ready/b"].outcome,"delivered");
const history=JSON.parse(raw);
history["ready/b"].at-=8*86400000;
raw=JSON.stringify(history);
context.refreshAttention();
assert.equal(JSON.parse(raw)["ready/b"],undefined);
`, "logic.js", "app/views/attention.js")
}

// A delivery that conflicts and the task that failed to resolve it are one problem.
func TestFailedResolutionIsOneNotice(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const {attention} = require(process.argv[1]);
const nowMs = Date.parse("2026-12-26T15:30Z"), at = new Date(nowMs - 1000).toISOString();
const delivery = {kind: "delivery", task_id: "t_1", status: "succeeded", step: 3, reason: "conflict", conflicts: ["a.go"]};
const failure = (task_id) => ({kind: "failure", task_id, status: "failed", step: 0, reason: "check_failed"});
const resolves = (of) => [{kind: "queued", at, data: {resolve: {of}}}, {kind: "failed", at}];
const eventsByTask = {t_1: [{kind: "delivery_failed", at}], t_2: resolves("t_1"), t_3: resolves("t_1"), t_4: [{kind: "failed", at}]};
const notices = (items, stored) => attention({inbox: {items}, eventsByTask, stored, nowMs}).notices;
const ids = (items) => notices(items).map(({taskId}) => taskId);
assert.deepEqual(ids([failure("t_2"), failure("t_4"), delivery]), ["t_4", "t_1"]);
assert.deepEqual(ids([failure("t_2")]), ["t_2"], "without the delivery, its own failure shows");
const [first] = notices([delivery]);
const dismissed = {[first.key]: {print: first.print, action: "dismiss", at: nowMs, until: null}};
assert.deepEqual(notices([delivery], dismissed), []);
const [back] = notices([delivery, failure("t_2")], dismissed);
assert.deepEqual([back.taskId, back.changed], ["t_1", true], "a dismissed one comes back when the team could not resolve it");
`, "logic.js")
}

func TestCockpitDecisionQueue(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
load(context, process.argv[1]);
const rows = (keys, item = {}) => Array.from(keys, (key) => ({key, item}));
const held = {key: "held", item: {holds: "shop"}};
const ready = rows("xy").map((row) => ({...row, kind: "ready"}));
const result = context.cockpitDecisions({
  decisions: [...rows("ab"), {...rows("z")[0], until: 10}, held],
  notices: [...rows("cd"), ...ready],
});
assert.equal(result.rows.map(({key}) => key).join(","), "held,a,b,c,d");
assert.equal(result.ready.map(({key}) => key).join(","), "x,y");
assert.equal(result.count, 6, "ready tasks take one row");
assert.equal(context.visibleDecisions(result.rows, result.ready).map(({key}) => key).join(","), "held,a,b,c,ready");
assert.equal(context.visibleDecisions(result.rows, []).length, 5);
`, "app/views/attention.js")
}

func TestCalmOffersNewTask(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
let opened = false;
Object.assign(context, {currentInbox: {items: []}, daemonLive: () => true, patchChildren: () => {}});
$("new-task-button").click = () => { opened = true; };
$("attention").classList = {toggle() {}};
$("attention-list").querySelector = () => null;
load(context, process.argv[1]);
context.renderAttention({decisions: [], notices: []}, {}, true);
assert.equal($("calm-new-task").hidden, false);
$("calm-new-task").onclick();
assert.equal(opened, true);
context.currentInbox = null;
context.renderAttention({decisions: [], notices: []}, {}, true);
assert.equal($("calm-new-task").hidden, true);
`, "app/views/attention.js")
}

func TestCockpitApprovalFacts(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
const approval = {id: "a", hash: "old", step: 1};
const task = {id: "t", workflow: "w"};
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), cockpitTime: () => 5000, ageText: String,
  currentSnapshot: {tasks: [task], approvals: [approval], workflows: {w: {steps: [{id: "review", type: "agent"}, {id: "accept", type: "approval", judge: "review"}]}}},
  tn: (key, value) => key + JSON.stringify(value),
});
context.taskEvents.set("t", [
  {kind: "member_assigned", step: 0, data: {member: "Reviewer"}},
  {kind: "step_completed", step: 0, data: {output: '{"verdict":"approve"}'}},
  {kind: "awaiting_approval", step: 1},
]);
load(context, process.argv[2]);
const row = {taskId: "t", since: 1000, item: {approval_id: "a", hash: "old"}};
const known = 'cockpit.decision.reviewed{"reviewer":"Reviewer"}';
assert.equal(context.approvalFacts(row), known);
context.taskEvents.set("t", [{kind: "member_assigned", step: 0, data: {member: "Reviewer"}}]);
assert.equal(context.approvalFacts(row), "", "an unfinished review is not attributed");
context.taskEvents.get("t").push({kind: "step_completed", step: 0}, {kind: "awaiting_approval", step: 1});
context.rememberApprovalChanges({approval, files: [{patch: "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-old\n+new"}]});
assert.equal(context.approvalFacts(row), known + ' · review.files{"hash":"old","count":1,"added":1,"removed":1}');
approval.hash = row.item.hash = "new";
assert.equal(context.approvalFacts(row), known, "stale changes are not reused");
`, "logic.js", "app/views/attention.js")
}

func TestCockpitDecisionStateAndAgeMatchTasks(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
context.document.addEventListener = () => {};
const createElement = context.document.createElement;
context.document.createElement = (tag) => Object.assign(createElement(tag), {classList: {add() {}}});
const now = Date.now();
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), cockpitTime: () => now, transcriptKinds: new Set(),
  currentSnapshot: {tasks: [], approvals: [], workflows: {}},
  icon: (name) => new context.FakeNode(name), matterReason: () => "Reason", failureWords: () => "Failure", failureLine: () => new context.FakeNode("code"), matterMenu: () => null,
});
load(context, ...process.argv.slice(2));
context.noticeAction = () => {
  const button = new context.FakeNode("button");
  button.classList = {add() {}};
  return button;
};
const task = {id: "t", status: "awaiting_approval"};
const since = now - 1860000;
context.taskEvents.set(task.id, [{kind: "awaiting_approval", at: new Date(since).toISOString()}]);
for (const [lang, word, actionWord] of [["en", "Awaiting approval", "Review"], ["es", "Por aprobar", "Revisar"]]) {
  vm.runInContext("language = " + JSON.stringify(lang), context);
  const item = {kind: "approval"};
  const makeDecision = (at) => context.cockpitDecisionRow({kind: "approval", decision: true,
    item, since: at, title: "Title", key: "t", print: "1", taskId: task.id}, true, []);
  const [state, copy, actions] = makeDecision(since).children;
  const fromTasks = context.boardRowState("needs", task, item, []);
  for (const cell of [state, fromTasks]) {
    assert.equal(cell.children[0].children[0].tag, "approval");
    assert.equal(cell.children[0].className, state.children[0].className);
    assert.equal(cell.children[1].textContent, "31 min");
  }
  assert.equal(state.children[0].children[1].textContent, word);
  assert.equal(fromTasks.children[0].children[1].textContent, actionWord);
  assert.equal(copy.children[0].textContent, "Title");
  assert.equal(actions.children[0].dataset.focus, "t/1/action");
  assert.equal(makeDecision(undefined).children[0].children.length, 1);
  context.noticeButton = context.noticeAction;
  for (const [kind, decision, expected, glyph] of [
    ["failure", false, lang === "es" ? "Falló" : "Failed", "failed"],
    ["delivery", false, lang === "es" ? "Falló la entrega" : "Delivery failed", "failed"],
    ["ready", false, lang === "es" ? "Entrega" : "Delivery", "ship"],
  ]) {
    const row = {kind, decision, item: {kind}, since, title: "Title", key: "t", print: "1", taskId: task.id};
    const cell = context.cockpitDecisionRow(row, false, [row]).children[0];
    const taskCell = context.boardRowState("needs", task, {kind}, []);
    assert.equal(cell.children[0].children[0].tag, glyph);
    assert.equal(cell.children[0].className, taskCell.children[0].className);
    assert.equal(cell.children[0].children[1].textContent, expected);
    assert.equal(cell.children[1].textContent, "31 min");
    const copyCells = context.cockpitDecisionRow(row, false, [row]).children[1].children;
    assert.equal(copyCells.some(({tag}) => tag === "code"), kind !== "ready", kind + ": the line of the error");
  }
}
const opened = [];
Object.assign(context, {
  openTask: (id) => opened.push(id), openBoardGroup: (group, ids) => opened.push([group, ...ids]),
  noticeButton: (_key, act) => Object.assign(context.noticeAction(), {act}),
});
for (const ids of [["a"], ["a", "b"]]) {
  const ready = ids.map((taskId) => ({kind: "ready", item: {kind: "ready"}, title: "Title", key: taskId, print: "1", taskId}));
  context.cockpitDecisionRow(ready[0], false, ready).children[2].children[0].act();
}
assert.deepEqual(opened, ["a", ["needs", "a", "b"]]);
`, "logic.js", "i18n.js", "app/ui.js", "app/views/attention.js", "app/views/board.js", "app/views/cockpit.js")
}
