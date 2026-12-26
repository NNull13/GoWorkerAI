package main

import "testing"

// The list has the functions and the connections by name, with their state and who uses them.
func TestToolList(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
context.currentConfig = {
  tools: [{ name: "mail", kind: "mail", address: "a@b.c", recipients: ["d@e.f"] }, { name: "hook", kind: "webhook", description: "Tells" }, { name: "tax", kind: "code" }, { name: "linter", kind: "script" }],
  team: { ann: { profile: "ann" }, bob: { profile: "bob" } }, profiles: { ann: { tools: ["tax", "mail"] }, bob: { tools: ["taxes"] } },
};
context.GoWorkerLogic = require(process.argv[1]);
load(context, ...process.argv.slice(2));
const run = (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", context));
vm.runInContext('toolbox.functions = [{ name: "tax", published: true, draft: true, outside: false }, { name: "chat", published: false, draft: true, outside: true, unread: true }]', context);
const items = run("toolItems()");
assert.equal(items.map(({ name }) => name).join(), "chat,hook,mail,tax", "a tool of another kind has no place to edit it here");
assert.deepEqual(items.map(({ on, changed, outside }) => [Boolean(on), Boolean(changed), Boolean(outside)]), [[false, false, true], [true, false, true], [true, false, true], [true, true, false]]);
assert.deepEqual(run('toolUses("tax")'), [["member", "ann"]]);
assert.equal(run('freeToolName("tax")'), "tax_2");
assert.equal(run('freeToolName("linter")'), "linter_2");
assert.equal(run('freeToolName("new")'), "new");
`, "logic.js", "app/ui.js", "app/views/connections.js", "app/views/tools.js")
}
