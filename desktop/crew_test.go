package main

import "testing"

func TestCrewFreeCount(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
context.document.addEventListener = () => {};
load(context, process.argv[1]);
const translate = (language) => vm.runInContext("language = " + JSON.stringify(language), context);
load(context, process.argv[2], process.argv[3]);
context.patchChildren = (node, children) => node.replaceChildren(...children);
context.renderCockpitSection = () => false;
for (const [lang, count, want] of [
  ["es", 0, "0"], ["es", 1, "1"], ["es", 5, "5"],
  ["en", 1, "1"], ["en", 5, "5"],
]) {
  translate(lang);
  const members = Array.from({length: count}, (_, i) => ({name: "member-" + i}));
  context.renderFree(members, true);
  assert.equal($("crew-free").hidden, count === 0);
  if (count) assert.equal($("crew-free-count").textContent, want);
}
`, "i18n.js", "app/ui.js", "app/views/crew.js")
}

func TestCrewShowsEachTaskAndKeepsThePendingLink(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
context.document.addEventListener = () => {};
load(context, process.argv[1], process.argv[2], process.argv[3]);
context.patchChildren = (node, children) => node.replaceChildren(...children);
context.fitChips = () => {};
context.renderCockpitSection = () => false;
context.GoWorkerLogic = require(process.argv[4]);
context.icon = (name) => new context.FakeNode(name);
const members = ["a", "b", "c"].map(name => ({name, profile: name, running: []}));
const tasks = Array.from({length: 9}, (_, i) => ({id: "t" + i, workflow: members[i % 3].name, step: 0, status: i === 8 ? "paused" : "running"}));
const workflows = Object.fromEntries(members.map(({name}) => [name, {steps: [{id: "work", profile: name}]}]));
context.renderCrew({members, tasks, workflows, eventsByTask: new Map(), nowMs: 0}, true);
assert.equal($("crew-list").children.length, 6);
assert.equal($("crew-all").hidden, false);
assert.equal($("crew-all").textContent, "See all 9");
const slow = context.crewRow(members[0], {taskId:"slow", title:"Slow", state:"working", elapsedMs:3420000}, {overBudget:true});
assert.match(slow.className, /tone-amber/);
assert.equal(slow.children[2].children[1].textContent, "57 min · longer than usual");
const paused = context.crewRow(members[0], {taskId:"paused", title:"Paused", state:"paused", elapsedMs:3420000}, null);
assert.match(paused.className, /tone-amber/);
context.renderCrew({members, tasks: [], eventsByTask: new Map(), nowMs: 0}, true);
assert.equal($("crew-empty").hidden, false);
context.renderCrew({members, tasks: [{id:"q", status:"queued"}], eventsByTask: new Map(), nowMs: 0}, true);
assert.equal($("crew-pending").textContent, "1 pending");
`, "i18n.js", "app/ui.js", "app/views/crew.js", "logic.js")
}

func TestCrewStateMatchesTasks(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
context.document.addEventListener = () => {};
const member = {name: "ada", profile: "ada", running: ["t"]};
const workflows = {work: {steps: [{id: "work", profile: "ada"}]}};
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), currentSnapshot: {workflows},
  icon: (name) => new context.FakeNode(name), transcriptKinds: new Set(), clockTime: () => "21:47",
});
load(context, ...process.argv.slice(2));
for (const [lang, status, reason, activity, glyph, words, taskWords] of [
  ["en", "running", "", "working", "start", "Working", "ada works"],
  ["es", "running", "", "working", "start", "Trabajando", "ada trabaja"],
  ["en", "paused", "provider_limit", "paused", "pause", "Paused", "Paused: usage limit"],
  ["es", "paused", "provider_limit", "paused", "pause", "En pausa", "En pausa: límite de uso"],
]) {
  vm.runInContext("language = " + JSON.stringify(lang), context);
  const task = {id: "t", workflow: "work", step: 0, status, reason};
  const [lane] = context.GoWorkerLogic.cockpitLanes({tasks: [task], workflows, members: [member], nowMs: Date.now()});
  const crewState = context.crewRow(member, {
    taskId: task.id, title: "Task", state: activity, elapsedMs: 847000,
    resumeAt: activity === "paused" ? "2026-12-26T21:47Z" : undefined,
  }, lane, task).children[2];
  const taskState = context.boardRowState("working", task, undefined, [member]);
  for (const cell of [crewState, taskState]) {
    assert.equal(cell.children[0].children[0].tag, glyph);
    assert.equal(cell.children[0].className, crewState.children[0].className);
  }
  assert.equal(crewState.children[0].children[1].textContent, words);
  assert.equal(taskState.children[0].children[1].textContent, taskWords);
  assert.equal(crewState.children[1].textContent, activity === "working" ? "14 min" : lang === "es" ? "Hasta las 21:47" : "Until 21:47");
  if (activity === "paused") {
    const withoutTime = context.crewRow(member, {taskId: "t", title: "Task", state: activity}, lane, task).children[2];
    assert.equal(withoutTime.children[1].textContent, lang === "es" ? "límite de uso" : "usage limit");
  } else {
    const slow = context.crewRow(member, {taskId: "t", title: "Task", state: activity, elapsedMs: 2100000}, {overBudget: true}, task).children[2];
    assert.equal(slow.children[1].textContent, lang === "es" ? "35 min · más de lo habitual" : "35 min · longer than usual");
  }
}
`, "logic.js", "i18n.js", "app/ui.js", "app/views/crew.js", "app/views/board.js")
}
