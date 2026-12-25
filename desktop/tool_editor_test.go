package main

import "testing"

// An example is fine only when it says what must come out and that is what came out.
func TestExampleState(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
load(context, ...process.argv.slice(1));
vm.runInContext('toolEditor = { fn: { inputs: [{ name: "net", type: "decimal" }], outputs: [{ name: "total", type: "decimal" }] } }', context);
const state = (example, result) => { Object.assign(context, { example, result }); return vm.runInContext("exampleState(example, result)", context); };
const full = { input: {}, output: { total: { is: "any" } } };
assert.equal(state(full), "", "it did not run");
assert.equal(state(full, { passed: true }), "ok");
assert.equal(state(full, { passed: false }), "wrong");
assert.equal(state(full, { passed: false, skipped: true }), "ok");
assert.equal(state({ input: {} }, { passed: true }), "ask", "nobody said what must come out");
assert.equal(state({ input: {}, fails: true }, { passed: true }), "ok");
const value = (type, text) => vm.runInContext("valueOf(" + JSON.stringify(type) + "," + JSON.stringify(text) + ")", context);
assert.equal(value("decimal", "1,5"), 1.5);
assert.equal(value("integer", " "), undefined, "an empty number is no value");
assert.equal(value("integer", "x"), "x", "the daemon says what is wrong with it");
assert.equal(value("string", "12"), "12");
assert.equal(value("boolean", "false"), false);
`, "app/ui.js", "app/views/tool_editor.js")
}

// The examples follow the fields of the code, so that changing the code never leaves one
// with a field that nobody can see.
func TestExamplesFollowTheCode(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
load(context, ...process.argv.slice(1));
const fields = (...names) => names.map((name) => ({ name, type: name === "urgent" ? "boolean" : "string" }));
const fit = (example, prior, fn) => {
  const examples = [example];
  Object.assign(context, { examples, prior, fn });
  const changed = vm.runInContext("fitExamples(examples, prior, fn)", context);
  return [changed, JSON.parse(JSON.stringify(examples[0]))];
};
const any = { is: "any" };
assert.deepEqual(fit({ input: { text: "a" }, output: { n: any } }, { inputs: fields("text"), outputs: fields("n") }, { inputs: fields("net"), outputs: fields("n") }),
  [true, { input: { net: "a" }, output: { n: any } }], "a field with a new name keeps its value");
assert.deepEqual(fit({ input: { text: "a", to: "b" }, output: { n: any } }, { inputs: fields("text", "to"), outputs: fields("n") }, { inputs: fields("to"), outputs: [] }),
  [true, { input: { to: "b" }, output: {} }], "a field that is gone takes its value away");
assert.deepEqual(fit({ input: {} }, { inputs: [], outputs: [] }, { inputs: fields("urgent"), outputs: [] }), [true, { input: { urgent: false } }], "the screen shows no");
assert.deepEqual(fit({ input: { text: "a" } }, { inputs: fields("text"), outputs: [] }, { inputs: fields("text"), outputs: fields("n") }), [false, { input: { text: "a" } }]);
`, "app/ui.js", "app/views/tool_editor.js")
}
