package main

import (
	"testing"
)

func TestTriggerOverview(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
const calls = [];
Object.assign(context, {
  GoWorkerLogic: logic, icon: (name) => new context.FakeNode(name),
  openWorkflowEditor: (workflow, _template, opener) => calls.push([workflow, opener]),
  openDraftTrigger: (draft, opener) => calls.push([draft.id, opener]),
  triggerItems: new Map(), webhookPanels: new Map(),
  setWorkflowsFeedback: (message, tone) => calls.push([message, tone]),
  post: () => ({}), errorText: () => "unavailable",
});
const alpha = { id: "alpha", uid: "draft-1", workflow: "implement", source: "git", last_error: "branch dev does not exist" };
const beta = { id: "beta", uid: "draft-2", workflow: "implement", source: "git", paused: true,
  events: [{kind: "trigger_paused", at: "now", data: {}}] };
context.workflowEditorState = { triggers: [alpha, beta] };
context.currentConfig = { workflows: { implement: { projects: ["shop"] } }, triggers: {
  alpha: { branch: "dev", target: { workflow: "implement" } },
  beta: { branch: "stable", target: { workflow: "implement" } },
}};
const graphCard = $("beta-card");
$("workflow-map").querySelector = (selector) => selector === '[data-trigger="draft-2"]' ? graphCard : null;
load(context, process.argv[2], process.argv[3]);
context.errorText = () => "unavailable";
const run = (code) => vm.runInContext(code, context);
Object.assign(context, { alpha, beta, activeTab: "workflows" });
run("currentTriggers = [beta, alpha]; renderWorkflowTriggers();");
const rows = () => $("triggers-list").children;
const button = (row, key) => rows()[row].children[2].children.find(({textContent}) => textContent === key);
assert.equal($("triggers-section").hidden, false);
assert.equal($("triggers-empty").hidden, true);
assert.match(rows()[0].children[1].textContent, /triggers.error.branch/);
assert.equal(rows()[1].children[1].textContent, "triggers.state.paused");
assert.equal(button(1, "triggers.start_with").disabled, true);
button(1, "triggers.history").onclick();
assert.equal(rows()[1].children[3].className, "trigger-history");
const edit = button(1, "triggers.edit");
edit.onclick();
assert.deepEqual(calls.splice(0), [["implement", edit], ["beta", graphCard]]);
delete context.currentConfig.triggers.beta;
edit.onclick();
assert.deepEqual(calls, [], "a stale row cannot reopen or create a deleted trigger");

let resumeFails = true;
context.request = async (url) => {
  if (url === "./triggers") return [alpha, { ...beta, paused: resumeFails }];
  if (resumeFails) throw new Error("offline");
};
(async () => {
  await button(1, "triggers.resume").onclick();
  assert.deepEqual(calls.pop(), ["unavailable", "red"]);
  resumeFails = false;
  await button(1, "triggers.resume").onclick();
  assert.ok(button(1, "triggers.pause"), "refresh shows the recovered trigger");
  run("currentTriggers = []; renderWorkflowTriggers();");
  assert.equal($("triggers-empty").hidden, false);
  run("currentConfig.workflows = {}; renderWorkflowTriggers();");
  assert.equal($("triggers-section").hidden, false);
})().catch((error) => { console.error(error); process.exit(1); });

const html = fs.readFileSync(process.argv[4], "utf8");
assert.doesNotMatch(html, /id="(?:triggers-add|trigger-workflow|trigger-workflow-field)"/);
assert.match(html, /id="workflow-add-trigger"/);
`, "logic.js", "app/ui.js", "app/views/triggers.js", "index.html")
}
