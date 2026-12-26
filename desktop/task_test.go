package main

import (
	"testing"
)

// What an agent did stands under the name of its step, and what arrives while the person reads
// above is counted and not scrolled to.
func TestAgentActivity(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.document.getElementById = $;
context.GoWorkerLogic = require(process.argv[1]);
context.timestamp = () => "";
context.formatTime = String;
const list = $("transcript-list");
Object.defineProperty(list, "childElementCount", { get: () => list.children.length });
const audit = $("event-list");
Object.defineProperty(audit, "childElementCount", { get: () => audit.children.length });
Object.assign(list, { scrollHeight: 500, clientHeight: 100, scrollTop: 400 });
load(context, process.argv[2], process.argv[3], process.argv[4]);
const say = (step, text, kind = "agent_message") => ({ kind, at: "2026-01-01T00:00:00Z", data: { step_id: step, text } });
context.first = [say("read", "One"), say("read", "ls", "agent_tool_call"), say("write", "Two")];
const run = (code) => vm.runInContext(code, context);
run("appendEvents(first, true)");
assert.deepEqual(list.children.map((row) => row.className), ["transcript-step", "transcript-entry is-words", "transcript-entry", "transcript-step", "transcript-entry is-words"]);
assert.equal($("transcript-new").hidden, true);
for (const [given, want] of [
  [{command: "go test ./...\nls", description: "Run"}, "go test ./...\nls"],
  [{file_path: "a.go"}, "a.go"],
  [{file_path: "a.go", old: "x\ny", all: true}, "file_path: a.go\nold:\nx\ny\nall: true"],
  [["a"], '["a"]'],
]) assert.equal(context.GoWorkerLogic.toolCallText(JSON.stringify(given)), want);
assert.equal(context.GoWorkerLogic.toolCallText('{"command":"cut'), '{"command":"cut');
context.calls = [say("read", '{"command":"ls -la"}', "agent_tool_call")];
run("appendEvents(calls, true)");
assert.equal(list.children.at(-1).children.at(-1).textContent, "ls -la");
run("appendEvents(first, true)");
list.scrollTop = 100;
context.more = [say("write", "Three"), say("write", "Four")];
run("appendEvents(more)");
assert.equal(list.scrollTop, 100, "the reader stays where they are");
assert.equal(run("unreadEntries"), 2);
assert.equal($("transcript-new").hidden, false);
list.scrollTop = 400;
run("initTranscript()");
list.listeners.scroll();
assert.equal($("transcript-new").hidden, true, "reaching the end clears the count");
run("appendEvents(first, true)");
assert.equal(list.children[0].className, "transcript-step", "another reading starts with its step");
`, "logic.js", "app/state.js", "app/ui.js", "app/views/task.js")
}

// A delivery comes after the end of a task and does not make it longer.
func TestTaskTimeEndsWithTheTask(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.spanText = (ms) => ms / 1000 + "s";
context.cancellableStatuses = new Set(["running"]);
context.waitsToStart = () => false;
context.GoWorkerLogic = { stepPosition: () => ({}), takenPaths: () => ({}) };
vm.runInContext('var shownTaskId = "t_1", currentSnapshot = {tasks: [{id: "t_1", status: "succeeded"}]};', context);
const source = fs.readFileSync(process.argv[1], "utf8");
vm.runInContext(source.slice(source.indexOf("function updateSummaryTimes"), source.indexOf("// detailKinds are")), context);
const at = (second) => new Date(second * 1000).toISOString();
const events = [{kind: "queued", at: at(0)}, {kind: "succeeded", at: at(33)}];
for (const later of [[], [{kind: "delivered", at: at(400)}]]) {
  context.updateSummaryTimes([...events, ...later]);
  assert.match($("task-summary-times").textContent, /task.took.*"33s"/);
}
`, "app/views/task.js")
}
