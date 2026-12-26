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
