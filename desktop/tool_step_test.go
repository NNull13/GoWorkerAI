package main

import "testing"

// A step that uses a tool shows what each input receives, and is written as it was read.
func TestToolStep(t *testing.T) {
	t.Parallel()
	runNode(t, flowPage+`
const start = config([
  { id: "write", type: "agent", profile: "reader", prompt: "Write" },
  { id: "tell", type: "tool", tool: "mail", with: { to: { value: "d@e.f" }, subject: { from: "task.id" }, body: { from: "write" } }, on_failure: "continue" },
  { id: "again", type: "tool", tool: "mail", with: { to: { value: "d@e.f" }, subject: { from: "task.project" }, body: { from: "tell.error" } } },
  { id: "route", type: "decision", paths: [{ name: "sent", rules: [{ field: "tell.ok", is: "equals", value: "true" }] }] },
]);
start.tools = [{ name: "mail", kind: "mail", address: "a@b.c", recipients: ["d@e.f"] }];
const { state, context } = flowPage(start, "mail");
const step = (index) => context.editorStateToEditPayload(state).steps[index];
same(step(1), { id: "tell", originalId: "tell", type: "tool", tool: "mail", with: { to: { value: "d@e.f" }, subject: { from: "task.id" }, body: { from: "write" } }, on_failure: "continue" });
assert.equal(step(2).on_failure, "stop");
assert.equal(state.steps[3].paths[0].rules[0].source, state.steps[1].outputFields[0].uid, "a decision reads whether it worked");
assert.equal(context.toolStepProblem(state.steps[1]), "");
same(state.steps[1].outputFields.map(({ name, required }) => [name, required]), [["ok", true], ["error", false]], "there is an error only when it fails");

// An answer with fields can also be read whole, as a manifest may ask.
state.steps[2].with.body = { source: "answer:tell" };
same(step(2).with.body, { from: "tell" });
state.steps[2].with.body = { source: state.steps[1].outputFields[1].uid };

// What a step stops handing over is no longer received.
state.steps[1].goOn = false;
context.syncToolStep(state.steps[1]);
assert.equal(context.toolStepProblem(state.steps[2]), "Say what body receives.");

// A tool that is not there any more says so, and one that nobody chose asks for it.
state.steps[1].tool = "gone";
assert.match(context.toolStepProblem(state.steps[1]), /gone is not on/);
state.steps[1].tool = "";
assert.match(context.toolStepProblem(state.steps[1]), /Choose the tool/);
`, "logic.js", "i18n.js", "app/ui.js", "app/flow_map.js", "app/flow_graph.js", "app/member_picker.js", "app/views/member_role.js", "app/views/connections.js", "app/views/tools.js", "app/views/tool_editor.js", "app/views/decisions.js", "app/views/decision_editor.js", "app/views/triggers.js", "app/views/trigger_drafts.js", "app/views/tool_step.js", "app/views/send_step.js", "app/views/parallel_step.js", "app/views/workflow_uses.js", "app/views/workflows.js")
}
