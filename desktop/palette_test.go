package main

import (
	"testing"
)

// The palette finds by any words, in any order, without accents. What waits for the person comes first.
func TestPaletteFindsAndRuns(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const did = [];
context.GoWorkerLogic = require(process.argv[1]);
context.label = (status) => status;
context.taskTitle = (task) => task.title;
context.openTask = (id) => did.push(id);
context.openWorkflowEditor = (name) => did.push("edit " + name);
context.openNotices = () => did.push("notices");
context.openSettings = () => did.push("settings");
context.setTab = (name) => did.push("tab " + name);
context.document.getElementById = $;
load(context, process.argv[2], process.argv[3]);
const run = (code) => vm.runInContext(code, context);
run('var tabNames = ["cockpit"]; currentConfig = {workflows: {"revisión-legal": {}}}; currentSnapshot = {tasks: [{id: "t_1", title: "Exportar a CSV", status: "running"}, {id: "t_2", title: "Revisión del año", status: "awaiting_approval"}]};');
$("palette-list").querySelectorAll = () => [];
for (const id of Array.from({ length: 12 }, (_, i) => "palette-row-" + i)) $(id).scrollIntoView = () => {};
context.element = (tag, className, text = "") => Object.assign(new context.FakeNode(tag), { className, textContent: text, scrollIntoView() {} });
context.icon = () => new context.FakeNode("svg");
const find = (words) => { $("palette-input").value = words; return run("renderPalette()"); };
assert.equal(find("")[0].name, "Revisión del año", "what waits comes first");
const names = (words) => [...find(words).map(({ name }) => name)];
assert.deepEqual(names("REVISION"), ["Revisión del año", "revisión-legal"]);
assert.deepEqual(names("ano revision"), ["Revisión del año"], "in any order, without accents");
assert.deepEqual(names("csv"), ["Exportar a CSV"]);
assert.deepEqual([names("zzz").length, $("palette-empty").hidden], [0, false]);
run("runPalette(paletteCommands()[0])");
run('runPalette(paletteCommands().find(({ group }) => group === "palette.flows"))');
assert.deepEqual(did, ["t_2", "tab workflows", "edit revisión-legal"]);
`, "logic.js", "app/state.js", "app/palette.js")
}
