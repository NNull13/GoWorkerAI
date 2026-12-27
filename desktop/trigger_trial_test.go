package main

import (
	"testing"
)

func TestTriggerTrial(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const win = makeWindow();
const {context, $} = win;
const run = (code) => vm.runInContext(code, context);
context.triggerForm = {id: "in"};
context.readTrigger = () => context.definition;
context.definition = {source: "mail"};
context.triggerErrorText = (error) => error.message;
context.post = (body) => JSON.parse(body);
const drawn = [];
load(context, process.argv[1]);
run('renderTriggerTrial = (source, items) => { drawn.push([source, items]); }', context.drawn = drawn);
$("trigger-password").value = "secret";
let answers = [];
const sent = [];
context.request = (path, body) => { sent.push([path, body]); return new Promise((resolve, reject) => answers.push({resolve, reject})); };
(async () => {
  const first = run('tryTrigger()');
  assert.deepEqual(sent, [["./triggers/try", {id: "in", trigger: {source: "mail"}, password: "secret"}]]);
  assert.equal($("trigger-try").disabled, true);
  // The form changed while the first one was on its way.
  run('clearTriggerTrial()');
  assert.equal($("trigger-try").disabled, false);
  answers[0].resolve({items: [{item: "old"}]});
  await first;
  assert.deepEqual(drawn, [], "a late answer is not shown");

  context.definition = {source: "git"};
  const second = run('tryTrigger()');
  assert.equal(sent[1][1].password, undefined, "only a mailbox gets the password");
  answers[1].resolve({items: [{item: "new"}]});
  await second;
  assert.equal(JSON.stringify(drawn), JSON.stringify([["git", [{item: "new"}]]]));
  assert.equal($("trigger-try").disabled, false);

  const third = run('tryTrigger()');
  answers[2].reject(new Error("no branch"));
  await third;
  assert.equal($("trigger-error").textContent, "no branch");
  assert.equal($("trigger-try").disabled, false);

  context.definition = null;
  await run('tryTrigger()');
  assert.equal(sent.length, 3, "a form that lacks something asks nothing");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/trigger_trial.js")
}

// "Run with…" offers each item once, and none that the trigger refuses for its own safety.
func TestRunTriggerWithAnItem(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
const run = (code) => vm.runInContext(code, context);
context.element = (tag, className = "", text = "") => Object.assign(new context.FakeNode(tag), {className, textContent: text});
context.openTriggerHistories = new Set(["in"]);
context.triggerErrorText = (error) => error.message;
context.post = (body) => JSON.parse(body);
let draws = 0;
context.renderWorkflowTriggers = () => { draws++; };
const opened = [];
context.openTask = (id) => opened.push(id);
const items = [
  {item: "a", title: "new", starts: true, inputs: {brief: "x"}}, {item: "b", title: "old", starts: true, inputs: {}, task_id: "t_1"},
  {item: "c", title: "other", starts: false, reason: "conditions"}, {item: "d", by: "eve", starts: false, reason: "sender_not_verified"},
];
context.request = async () => ({items});
const started = [];
context.triggerAction = async (trigger, action, button, body) => { started.push([trigger.id, action, body.item]); return {id: "t_9"}; };
load(context, process.argv[1]);
(async () => {
  context.trigger = {id: "in", source: "mail", paused: false};
  await run("toggleTriggerItems(trigger)");
  assert.equal(draws, 2, "one while it reads and one with the items");
  assert.equal(context.openTriggerHistories.size, 0, "the history gives its place");
  const press = (node) => node.onclick({ currentTarget: node });
  const buttons = () => run("triggerItemsNode(trigger)").children[1].children.map((row) => row.children.filter((node) => node.tag === "button"));
  assert.deepEqual(buttons().map((row) => row.length), [1, 1, 1, 0]);
  buttons()[1][0].onclick();
  assert.deepEqual(opened, ["t_1"]);
  await press(buttons()[2][0]);
  assert.deepEqual(started, [["in", "start", "c"]]);
  buttons()[2][0].onclick();
  assert.deepEqual(opened, ["t_1", "t_9"], "an item that started opens its task");
  context.trigger.paused = true;
  assert.equal(buttons()[0][0].disabled, true);

  await run("toggleTriggerItems(trigger)");
  context.request = async () => { throw new Error("no network"); };
  await run("toggleTriggerItems(trigger)");
  assert.equal(run("triggerItemsNode(trigger)").children[0].textContent, "no network");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/trigger_trial.js")
}
