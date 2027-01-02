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

// A failed check without a named test shows the first line that says what is wrong, and none when no line does.
func TestCheckErrorLine(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const head = "check_failed: step test failed with exit status 1; see artifacts/t_1/test.log\n";
for (const [output, want] of [
  ["# example.org/greet\n./greet.go:7:6: Bye redeclared in this block\n\t./bye.go:3:6: other declaration of Bye\nFAIL", "./greet.go:7:6: Bye redeclared in this block"],
  ["Lines that report a failure:\ncleanup failed\n…\na.go:1:2: undefined: x\nEnd of the output:\n…b.go:3:4: cut", "a.go:1:2: undefined: x"],
  ["Lines that report a failure:\nFAIL\nEnd of the output:\n…cut\n./greet.go:7:6: Bye redeclared in this block", "./greet.go:7:6: Bye redeclared in this block"],
  ["./greet.go:7:6: Warning redeclared in this block", "./greet.go:7:6: Warning redeclared in this block"],
  ["…eet.go:7:6: cut\nb.go:1:1: whole", "b.go:1:1: whole"],
  ["a.c:1:2: warning: unused\na.c:3:1: error: expected ';'", "a.c:3:1: error: expected ';'"],
  ["src/app.ts(3,1): error TS2304: Cannot find name 'x'.", "src/app.ts(3,1): error TS2304: Cannot find name 'x'."],
  ["\x1b[31merror[E0425]\x1b[0m: cannot find value", "error[E0425]: cannot find value"],
  ["Traceback (most recent call last):\n  File \"a.py\", line 3\nTypeError: no name", "TypeError: no name"],
  ["0 errors\nFAIL\texample.org/greet [build failed]", ""],
  ["", ""],
]) assert.deepEqual(logic.checkFailure(head + output), { key: "cockpit.why.check", line: want }, output);
assert.equal(logic.checkFailure(head + "--- FAIL: TestA (0.01s)\n    a_test.go:5: boom").line, undefined, "the test has a name");
assert.equal(logic.checkFailure("step fix failed with exit status 1\na.go:1:2: x"), null, "not a check");
`, "logic.js")
}
