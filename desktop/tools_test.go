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

// A workflow uses a tool in a tool step or in an action step, also inside a path or a branch. The list
// names it, and the tool cannot be renamed, deleted, turned off or removed while it is in use.
func TestToolUsesInWorkflows(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const act = (id, action) => ({ id, type: "action", action });
const decision = (...steps) => ({ id: "route", type: "decision", paths: [{ name: "a", steps }, { name: "b", steps: [] }] });
const parallel = (...steps) => ({ id: "both", type: "parallel", branches: [{ name: "x", steps: [] }, { name: "y", steps }] });
const dialogs = [];
Object.assign(context, {
  currentConfig: {
    tools: [{ name: "tax", kind: "code" }, { name: "mail", kind: "mail" }],
    team: { ann: { profile: "ann" } }, profiles: { ann: { tools: ["tax"] } },
    workflows: {
      tooled: { steps: [{ id: "s", type: "tool", tool: "tax" }] },
      acting: { steps: [act("s", "tax"), act("again", "tax")] },
      deciding: { steps: [decision(act("s", "tax"))] },
      branching: { steps: [parallel(act("s", "tax"))] },
      nested: { steps: [parallel(decision(act("s", "mail")))] },
      landing: { steps: [act("s", "merge")] },
    },
  },
  GoWorkerLogic: require(process.argv[1]), icon: (name) => ({ name }), joinNames: (names) => names.join(", "),
});
load(context, ...process.argv.slice(2));
context.openFlowDialog = (dialog) => dialogs.push(dialog);
const uses = (name) => JSON.parse(vm.runInContext("JSON.stringify(toolUses(" + JSON.stringify(name) + "))", context));
assert.deepEqual(uses("tax"), [["member", "ann"], ["workflow", "tooled"], ["workflow", "acting"], ["workflow", "deciding"], ["workflow", "branching"]]);
assert.deepEqual(uses("mail"), [["workflow", "nested"]]);
assert.deepEqual(uses("merge"), [], "a built-in action is not a tool with its name");
assert.deepEqual(uses("gone"), []);
const words = context.toolRow({ name: "mail", tool: { kind: "mail" }, on: true }).children[0].children[1];
assert.equal(words.children.at(-1).children[0], 'tools.used{"who":"nested"}');

// Only action steps are left. Deleting the tool or turning it off says where it is, and takes nothing out.
delete context.currentConfig.team;
delete context.currentConfig.workflows.tooled;
$("tool-menu").querySelector = () => null;
$("tool-panel").querySelector = () => null;
vm.runInContext('initToolEditor(); toolEditor = { fn: { name: "tax", published: true } }; askDeleteTool();', context);
$("tool-turn-off").listeners.click();
assert.equal(dialogs.length, 2);
for (const { title, text, actions } of dialogs) {
  assert.equal(title, 'tools.in_use.title{"name":"tax"}');
  assert.equal(text, 'tools.in_use.text{"places":"acting (tools.uses.workflow), deciding (tools.uses.workflow), branching (tools.uses.workflow)"}');
  assert.equal(actions.length, 0);
}

// A connection cannot be removed either.
vm.runInContext('connectionForm = { tool: { name: "mail", kind: "mail" } }; removeConnection();', context);
assert.equal(dialogs.length, 2);
assert.equal($("connection-error").textContent, 'tools.in_use.text{"places":"nested"}');

// A tool that nobody uses gets the question.
vm.runInContext('toolEditor.fn.name = "free"; askDeleteTool();', context);
assert.equal(dialogs[2].title, 'tools.delete.title{"name":"free"}');

// A draft with references in the configuration also keeps its name.
context.saveTool = () => assert.fail("renaming a tool in use must never save a new name");
vm.runInContext('toolEditor.fn = { name: "tax", published: false };', context);
$("tool-name").value = "new_tax";
$("tool-name").listeners.change();
vm.runInContext("toolEditor.renaming", context).then((renamed) => {
  assert.equal(renamed, false);
  assert.equal($("tool-name").value, "tax");
  assert.equal(dialogs.length, 4);
  assert.equal(dialogs[3].title, dialogs[0].title);
  assert.equal(dialogs[3].text, dialogs[0].text);
});
`, "logic.js", "app/ui.js", "app/views/connections.js", "app/views/tool_step.js", "app/views/tools.js", "app/views/tool_editor.js")
}
