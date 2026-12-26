package main

import "testing"

// What came back from the tasks that a step sent reads in plain words, not as the data of the step.
func TestSentResults(t *testing.T) {
	t.Parallel()
	runNode(t, sentPage+`
const { context, words, requests } = sentPage("en");
context.currentSnapshot.tasks = [{ id: "a", title: "First" }];
const answer = "Done.\n" + "\x60\x60\x60json\n" + JSON.stringify({ ok: true, parts: [{ name: "x", note: "small" }] }) + "\n\x60\x60\x60";
context.output = JSON.stringify({ total: 2, tasks: [
  { id: "a", title: "First", status: "succeeded", branch: "", reason: "", result: answer },
  { id: "gone", title: "Second", status: "failed", branch: "", reason: "sent_task_failed: 1 of 2 tasks failed (z)", result: "" },
] });
const list = vm.runInContext("sentResults(output)", context);
assert.equal(words(list), "succeeded First a Done. Ok yes Parts x small failed Second gone 1 of the 2 tasks that it sent did not end well.");
list.children[0].children[0].children[1].onclick();
assert.deepEqual(requests, ["open a"]);
const shown = (tasks) => {
  context.output = JSON.stringify({ total: tasks.length, tasks });
  return words(vm.runInContext("sentResults(output)", context));
};
assert.equal(shown([{ id: "b", title: "Sent" }]), "Sent b", "nobody waited for it");
assert.equal(shown([{ id: "c", title: "Read", status: "succeeded", result: '{"verdict":"approve","lines":3}' }]), "succeeded Read c Verdict approve Lines 3");
assert.equal(shown([{ id: "d", title: "Cut", status: "succeeded", result: '{"verdict":"app' }]), 'succeeded Cut d {"verdict":"app', "a cut answer stays as it is");
`, "logic.js", "i18n.js", "app/ui.js", "app/views/task.js", "app/views/task_story.js")
}
