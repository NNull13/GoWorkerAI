package main

import "testing"

// usesPage is a team with a workflow that others use in every way that they can.
const usesPage = `
const ends = (id, more) => ({ projects: ["app"], inputs: { task: text(8000, { required: true }) }, steps: [agent("work", "dev"), { id: "ok", type: "approval", of: ["work"] }], ...more });
const send = (id, workflow) => ({ id, type: "workflow", workflow });
const daily = (workflow, more) => ({ source: "schedule", project: "app", cron: "0 9 * * *", timezone: "UTC", target: { workflow, inputs: { task: "Look" } }, ...more });
const team = () => {
  const config = base([send("send", "fix"), { id: "route", type: "decision", paths: [{ name: "a", rules: rules("send.ok", "equals", "true"), steps: [send("again", "fix")] }] }, { id: "both", type: "parallel", branches: [{ name: "x", steps: [send("inside", "fix")] }, { name: "y", steps: [agent("look", "reader")] }] }]);
  config.profiles.boss = { adapter: "fake", access: "read_only", tools: ["task.submit"] };
  config.team = { ann: { profile: "boss", role: "Coordinator", description: "Leads" } };
  config.tools = [{ name: "task.submit", kind: "hub", workflows: ["fix", "other"], projects: ["app", "docs"], max_children: 3 }];
  Object.assign(config.workflows, { fix: ends("fix", { projects: ["app", "docs"] }), other: ends("other") });
  config.triggers = { night: daily("fix"), chain: { source: "workflow", project: "app", after: "fix", target: { workflow: "other", inputs: { task: "Go on" } } }, apart: daily("other") };
  return config;
};
const launchRow = (page) => page.$("workflow-launch-row").hidden ? null : [page.$("workflow-launch-text").textContent, page.$("workflow-launch").checked];
// editing opens the editor as a person does, and keeps what it publishes.
const editing = (config, name, lang) => {
  const page = flowPage(config, name, lang);
  const { context, $ } = page;
  Object.assign(context, { config, name, sent: null, pendingWorkflowAuthority: null, fitGraph() {}, currentSnapshot: { tasks: [] } });
  Object.assign(context, { publishConfig: async (next, options) => { context.sent = next; page.options = options; }, adoptConfig: async () => {}, setWorkflowsFeedback: (text) => { page.said = text; } });
  vm.runInContext("currentConfig = config;", context);
  context.openWorkflowEditor(name || null, name ? null : "rework", null);
  return Object.assign(page, {
    type: (text) => { $("workflow-name").value = text; vm.runInContext('workflowEditorState.name = $("workflow-name").value; syncRename(); syncPublish();', context); },
    tick: (on) => { $("workflow-launch").checked = on; vm.runInContext("syncPublish()", context); },
    publish: async () => { context.sent = null; await vm.runInContext("submitWorkflowDrawer({ preventDefault() {} })", context); return context.sent; },
  });
};
`

// A new name goes to everything that uses the workflow, and the daemon takes the result.
func TestRenameWorkflow(t *testing.T) {
	t.Parallel()
	runSendPage(t, usesPage+`
(async () => {
  const config = team();
  assert.equal(daemonSays(config), "");
  const page = editing(config, "fix");
  assert.equal(page.$("workflow-drawer-publish").disabled, true);
  same(page.$("workflow-name").value, "fix");
  assert.equal(page.$("workflow-name-note").textContent, "");
  page.type("repair");
  assert.equal(page.$("workflow-drawer-publish").disabled, false, "a name alone is something to publish");
  assert.equal(page.$("workflow-name-note").textContent, "Everything that uses this workflow follows the new name. Its finished tasks keep the old one.");
  const next = await page.publish();
  assert.equal(daemonSays(next), "");
  // The only change is the name, in every place that had it.
  same(next, JSON.parse(JSON.stringify(config).replaceAll('"fix"', '"repair"')));
  same(Object.keys(next.workflows), ["implement", "plan", "repair", "other"]);
  assert.equal(page.options.stopped, "workflows.rename.stops");
  assert.equal(config.workflows.fix !== undefined, true, "what is published does not change by itself");

  // The name goes with other changes: a new input, and the triggers of the editor.
  const both = editing(team(), "fix");
  both.type("repair");
  both.context.workflowEditorState.inputs[0].name = "goal";
  both.context.workflowEditorState.triggers.length = 0;
  const changed = await both.publish();
  assert.equal(daemonSays(changed), "");
  same([Object.keys(changed.triggers), Object.keys(changed.workflows.repair.inputs), changed.workflows.plan.steps[0].with], [["chain", "apart"], ["goal"], { goal: { from: "input.task" } }]);
  both.context.openWorkflowYamlPreview();
  assert.match(both.$("workflow-yaml-code").textContent, /^repair:/);

  // A name that cannot be is refused before anything goes out.
  for (const [name, why] of [["other", "There is already a workflow called “other”."], ["  ", null], ["two words", null]]) {
    const refused = editing(team(), "fix");
    refused.type(name);
    assert.equal(refused.$("workflow-drawer-publish").disabled, false, "the button says why");
    assert.equal(await refused.publish(), null, name);
    assert.equal(refused.$("error-workflow-name").hidden, false);
    if (why) assert.equal(refused.$("error-workflow-name").textContent, why);
  }

  // The tasks that are not finished cannot go on under another name.
  page.context.currentSnapshot.tasks = [{ workflow: "fix", status: "running" }, { workflow: "fix", status: "waiting" }, { workflow: "fix · A", status: "running" }, { workflow: "fix", status: "succeeded" }, { workflow: "other", status: "queued" }];
  page.type("mend");
  assert.match(page.$("workflow-name-note").textContent, / 2 tasks are not finished yet\. They stop at their next step, or when you approve them, and cannot go on\./);
  page.type("fix");
  assert.equal(page.$("workflow-name-note").textContent, "");
})().catch((error) => { console.error(error); process.exit(1); });
`)
}

// Deleting a workflow takes its triggers and the permission to launch it, after a question that lists
// them. While a step sends work to it, it stays.
func TestDeleteWorkflow(t *testing.T) {
	t.Parallel()
	runSendPage(t, usesPage+`
const question = (page) => ({
  title: page.$("flow-dialog-title").textContent,
  text: page.$("flow-dialog-body").children[0].textContent,
  items: page.$("flow-dialog-body").children[1]?.children.map(({ textContent }) => textContent) ?? [],
  buttons: page.$("flow-dialog-actions").children.map(({ textContent }) => textContent),
});
const without = (config, ...names) => { for (const name of names) delete config.workflows[name]; return config; };
(async () => {
  let page = editing(team(), "fix");
  assert.equal(page.$("workflow-delete").hidden, false);
  page.context.askDeleteWorkflow();
  same(question(page), {
    title: "“fix” cannot be deleted yet", items: [], buttons: ["Close"],
    text: "A step of plan sends work to it. Take that step out, or choose another workflow in it, and then delete this one.",
  });
  assert.equal(page.context.sent, null);

  // Nobody sends work to it: everything else goes in one publication.
  page = editing(without(team(), "plan"), "fix");
  page.context.currentSnapshot.tasks = [{ workflow: "fix", status: "awaiting_approval" }];
  page.context.askDeleteWorkflow();
  const { title, text: about, items, buttons } = question(page);
  same([title, buttons], ["Delete “fix”?", ["Delete workflow", "Cancel"]]);
  assert.equal(about, "1 task is not finished yet. It stops at its next step, or when you approve it, and cannot go on. To keep it, finish it first. Its finished tasks stay in Tasks. This goes away with it:");
  assert.equal(items.length, 3);
  assert.match(items[0], /^Trigger: .*9/);
  same(items.slice(1), ["The trigger that starts “other” when this one ends", "The permission of ann to launch it"]);
  assert.equal(page.context.sent, null, "nothing goes out before the answer");
  page.press("Delete workflow", page.$("flow-dialog-actions"));
  const next = page.context.sent;
  assert.equal(daemonSays(next), "");
  const want = without(team(), "plan", "fix");
  want.triggers = { apart: want.triggers.apart };
  Object.assign(want.tools[0], { workflows: ["other"], projects: ["app"] });
  same(next, want);
  await page.options.onPublished({});
  assert.equal(page.said, "Deleted fix.");

  // The last one that someone launches takes the tool with it, and the last workflow can go too.
  page = editing(next, "other");
  page.context.askDeleteWorkflow();
  page.press("Delete workflow", page.$("flow-dialog-actions"));
  const last = page.context.sent;
  assert.equal(daemonSays(last), "");
  same([last.tools, last.profiles.boss.tools, last.triggers ?? "none"], [[], [], "none"]);
  page = editing(last, "implement");
  page.context.askDeleteWorkflow();
  assert.equal(question(page).text, "Nothing else uses it. Its finished tasks stay in Tasks.");
  page.press("Delete workflow", page.$("flow-dialog-actions"));
  assert.equal(daemonSays(page.context.sent), "");
  same(page.context.sent.workflows, {});

  assert.equal(editing(team(), "").$("workflow-delete").hidden, true, "a new one has nothing to delete");
  page = editing(team(), "fix", "es");
  page.context.askDeleteWorkflow();
  assert.equal(question(page).title, "«fix» todavía no se puede borrar");
})().catch((error) => { console.error(error); process.exit(1); });
`)
}

// When the team launches tasks already, the box says whether it can launch this workflow, and changes it.
func TestLaunchListOfTheTeam(t *testing.T) {
	t.Parallel()
	runSendPage(t, usesPage+`
(async () => {
  const listed = editing(team(), "other");
  same(launchRow(listed), ["Let ann launch this workflow", true]);
  assert.equal(listed.$("workflow-drawer-publish").disabled, true, "nothing changed");
  listed.tick(false);
  assert.equal(listed.$("workflow-drawer-publish").disabled, false);
  assert.equal(vm.runInContext("isWorkflowChanged()", listed.context), true);
  const out = await listed.publish();
  same([out.tools[0].workflows, out.profiles.boss.tools], [["fix"], ["task.submit"]]);
  assert.equal(daemonSays(out), "");

  // One that nobody launches yet starts unticked, since the box widens what someone can do.
  const config = team();
  config.workflows.more = ends("more");
  const apart = editing(config, "more");
  same(launchRow(apart), ["Let ann launch this workflow", false]);
  assert.equal(apart.$("workflow-drawer-publish").disabled, true);
  apart.tick(true);
  apart.type("extra");
  const more = await apart.publish();
  same(more.tools[0].workflows, ["fix", "other", "extra"]);
  assert.equal(daemonSays(more), "");

  const fresh = editing(team(), "");
  same(launchRow(fresh), ["Let ann launch this workflow", false]);
  fresh.type("new-one");
  fresh.tick(true);
  const added = await fresh.publish();
  same(added.tools[0].workflows, ["fix", "other", "new-one"]);
  assert.equal(daemonSays(added), "");

  assert.equal(launchRow(editing(team(), "plan")), null, "one that sends work cannot be launched");
  const own = team();
  own.workflows.goal = ends("goal", { steps: [agent("lead", "boss"), { id: "ok", type: "approval", of: ["lead"] }] });
  assert.equal(launchRow(editing(own, "goal")), null, "nor one where whoever launches does a step");
  const two = team();
  two.team.bob = { profile: "boss", role: "Coordinator", description: "Leads too" };
  same(launchRow(editing(two, "other")), ["Let ann and bob launch this workflow", true]);
  same(launchRow(editing(two, "other", "es")), ["Permitir que ann y bob lancen este workflow", true]);
})().catch((error) => { console.error(error); process.exit(1); });
`)
}

// New task takes its workflows from the state, so publishing from any view reads it again.
func TestPublishRefreshesState(t *testing.T) {
	t.Parallel()
	runSendPage(t, usesPage+`
(async () => {
  const page = flowPage(team(), "fix");
  const { context } = page;
  const read = [];
  Object.assign(context, { next: team(), renderOnboarding() {}, loadWorkflows: async () => { read.push("workflows"); }, refreshState: async () => { read.push("state"); } });
  vm.runInContext("var currentConfigRevision, workflowsConfigLoaded, homeConfigChecked;", context);
  await vm.runInContext('adoptConfig({ revision: "r2" }, next)', context);
  same(read.sort(), ["state", "workflows"]);
  assert.equal(vm.runInContext("currentConfigRevision", context), "r2");
})().catch((error) => { console.error(error); process.exit(1); });
`)
}
