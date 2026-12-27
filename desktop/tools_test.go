package main

import "testing"

func TestToolRowsGroupIdentityAndState(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, calls } = makeWindow();
Object.assign(context, {
  currentConfig: {}, GoWorkerLogic: require(process.argv[1]),
  icon: (name) => ({ name }), openTool: (name) => calls.push(name),
});
load(context, ...process.argv.slice(2, 5));
const row = (item) => context.toolRow(item).children[0];
for (const [on, changed, labels, icons, classes] of [
  [false, false, ["draft"], ["code"], ["is-draft"]],
  [true, false, ["on"], ["done"], ["is-on"]],
  [true, true, ["on", "changed"], ["done", "alert"], ["is-on", "is-changed"]],
]) {
  const button = row({ name: "tax", fn: {}, on, changed, outside: true, unread: !on, text: "Description", icon: "code" });
  const [kind, words, arrow] = button.children;
  const [identity, ...notes] = words.children;
  const [name, states, outside] = identity.children;
  assert.equal(button.tag, "button");
  assert.equal(button.attributes.type, "button");
  assert.equal(button.attributes.tabindex, undefined);
  assert.equal(button.attributes["data-tool"], "tax");
  assert.equal(kind.attributes["aria-hidden"], "true");
  assert.equal(name.children[0], "tax");
  assert.equal(outside.children[0], "tools.outside");
  assert.deepEqual(Array.from(states.children, (state) => state.textContent), labels.map((label) => "tools.state." + label));
  assert.deepEqual(Array.from(states.children, (state) => state.children[0].name), icons);
  assert.deepEqual(Array.from(states.children, (state) => state.className), classes.map((state) => "tool-state " + state));
  if (on) assert.deepEqual(notes.map((note) => note.children[0]), ["Description", "tools.unused"]);
  else assert.deepEqual(notes[0].children, [{ name: "alert" }, "tools.state.unread"]);
  assert.equal(arrow.name, "chevron");
  button.onclick({ currentTarget: button });
}
assert.deepEqual(calls, ["tax", "tax", "tax"]);
context.connectionIcon = () => ({});
context.openConnection = (tool, opener) => calls.push([tool, opener]);
const tool = { name: "hook" };
const connection = row({ name: tool.name, tool, on: true });
connection.onclick({ currentTarget: connection });
assert.deepEqual(calls.at(-1), [tool, connection]);

const css = fs.readFileSync(process.argv[5], "utf8");
assert.match(css, /\.tool-row {[^}]* min-height: 50px;/);
assert.match(css, /\.tool-identity {[^}]*flex-wrap: wrap;/);
assert.match(css, /\.tool-row:focus-visible { outline-offset: -2px; }/);
assert.match(css, /\.tool-row \.tool-state\.is-draft { color: var\(--blue\);/);
assert.match(css, /\.tool-state\.is-on {[^}]*color: var\(--green\);/);
assert.match(css, /\.tool-state\.is-changed {[^}]*color: var\(--amber\);/);
`, "logic.js", "app/ui.js", "app/views/connections.js", "app/views/tools.js", "style.css")
}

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
