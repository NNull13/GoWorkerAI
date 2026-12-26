package main

import "testing"

func TestCrewFreeCount(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
context.document.addEventListener = () => {};
load(context, process.argv[1]);
const translate = (language) => vm.runInContext("language = " + JSON.stringify(language), context);
load(context, process.argv[2], process.argv[3], process.argv[4]);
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
  if (lang === "es") {
    assert.equal(context.crewAge(900000), "15 min");
    assert.equal(context.ageText(3120000), "52 min");
  }
}
`, "i18n.js", "app/ui.js", "app/views/crew.js", "app/views/cockpit.js")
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
const members = ["a", "b", "c"].map(name => ({name, profile: name, running: []}));
const tasks = Array.from({length: 9}, (_, i) => ({id: "t" + i, workflow: members[i % 3].name, step: 0, status: i === 8 ? "paused" : "running"}));
const workflows = Object.fromEntries(members.map(({name}) => [name, {steps: [{id: "work", profile: name}]}]));
context.renderCrew({members, tasks, workflows, eventsByTask: new Map(), nowMs: 0}, true);
assert.equal($("crew-list").children.length, 6);
assert.equal($("crew-all").hidden, false);
assert.equal($("crew-all").textContent, "See all 9");
const slow = context.crewRow(members[0], {taskId:"slow", title:"Slow", state:"working", elapsedMs:3420000}, {overBudget:true});
assert.match(slow.className, /tone-amber/);
assert.equal(slow.children[2].textContent, "Taking longer than usual");
const paused = context.crewRow(members[0], {taskId:"paused", title:"Paused", state:"paused", elapsedMs:3420000}, null);
assert.match(paused.className, /tone-amber/);
context.renderCrew({members, tasks: [], eventsByTask: new Map(), nowMs: 0}, true);
assert.equal($("crew-empty").hidden, false);
context.renderCrew({members, tasks: [{id:"q", status:"queued"}], eventsByTask: new Map(), nowMs: 0}, true);
assert.equal($("crew-pending").textContent, "1 pending");
`, "i18n.js", "app/ui.js", "app/views/crew.js", "logic.js")
}
