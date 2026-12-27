package main

import "testing"

func TestCockpitFailureWords(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), currentSnapshot: {tasks: []},
  reasonText: (reason) => context.GoWorkerLogic.failureReason(reason)?.params.why || reason,
  joinNames: (names) => names.join(", "),
});
load(context, process.argv[2]);
for (const [reason, expected] of [
  ["step implement: checks failed: --- FAIL: TestWebhook (0.02s)", 'cockpit.why.test{"tests":"TestWebhook"}'],
  ["check_failed: step test failed with exit status 1\nLines that report a failure:\n--- FAIL: TestWebhook (0.02s)\n--- FAIL: TestRetry (0.01s)\nEnd of the output:\n--- FAIL: TestWebhook (0.02s)", 'cockpit.why.tests{"tests":"TestWebhook, TestRetry"}'],
  ["step implement: checks failed: context deadline exceeded", "cockpit.why.check"],
  ["check timed out", "cockpit.why.check"],
  ["step implement failed with exit status 3; see artifacts/t_0001/implement.log\nAPI Error: overloaded", "API Error: overloaded"],
  ["unrecognised output", "cockpit.why.other"],
]) {
  assert.equal(context.failureWords({kind:"failed", item:{reason}}), expected, reason);
}
assert.equal(context.failureWords({kind:"failed", item:{reason:"unrecognised output"}}, "raw"), "raw", "the page of the task shows it");
assert.equal(context.GoWorkerLogic.failureReason("no changes to deliver").code, "nothing_to_deliver");
assert.equal(context.failureWords({kind:"delivery", item:{conflicts:["server/hooks.go"]}}),
  'cockpit.why.conflict{"files":"hooks.go"}');
assert.equal(context.failureWords({kind:"delivery", item:{conflicts:["one/a.js", "two/b.js", "c", "d", "e"]}}),
  'cockpit.why.conflict{"files":"a.js, b.js, crew.more_files"}');
context.joinNames = names => new Intl.ListFormat("es", {type:"conjunction"}).format(names);
assert.equal(context.failureWords({kind:"delivery", item:{conflicts:["src/setup.js", "src/i18n.js"]}}),
  'cockpit.why.conflict{"files":"setup.js e i18n.js"}');
`, "logic.js", "app/views/flight.js")
}
