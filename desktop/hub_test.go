package main

import (
	"testing"
)

// Without the daemon the window says whether what it shows is old, and how to start it.
func TestNoticeWithoutConnection(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const classes = { toggle: () => {} };
for (const id of ["load-notice"]) $(id).classList = classes;
vm.runInContext("let connectionError = null, currentSnapshot = null, offlineSince = 0; function clockTime() { return 0; }", context);
load(context, process.argv[1]);
const show = (code) => { vm.runInContext(code + "; renderConnection();", context); return [$("load-notice").hidden, $("load-note").textContent, $("load-command").textContent, $("new-task-button").disabled]; };
assert.deepEqual(show(""), [false, "", "", true], "connecting");
assert.deepEqual(show("connectionError = { payload: { command: 'goworker serve' } }"), [false, "load.retrying", "goworker serve", true], "nothing read yet");
assert.deepEqual(show("currentSnapshot = {}"), [false, 'cabin.offline{"time":0}', "goworker serve", true], "the last state stays on the page");
assert.deepEqual(show("connectionError = null"), [true, "", "", false], "back again");
`, "app/views/hub.js")
}
