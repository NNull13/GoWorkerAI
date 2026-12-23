package main

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// runNode runs script with node, passing the absolute paths of the frontend files as arguments.
func runNode(t *testing.T, script string, files ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	args := []string{"-e", script}
	for _, file := range files {
		var path string
		path, err = filepath.Abs(filepath.Join("frontend", file))
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, path)
	}
	out, err := exec.CommandContext(t.Context(), node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("frontend script failed: %v\n%s", err, out)
	}
}

// A long first line is cut for a title. The cut never splits a character that takes two
// UTF-16 units, which the window would draw as a broken one.
func TestTaskTitleCutKeepsCharactersWhole(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const lone = /[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/;
const cases = [
  ["short line", "short", "short"],
  ["exactly 80 units", "a".repeat(80), "a".repeat(80)],
  ["long plain line", "a".repeat(100), "a".repeat(79) + "…"],
  ["emoji across the cut", "a".repeat(78) + "😀 tail", "a".repeat(78) + "…"],
  ["emoji before the cut", "a".repeat(77) + "😀 tail", "a".repeat(77) + "😀…"],
  ["right-to-left text", "ש".repeat(100), "ש".repeat(79) + "…"],
  ["markup is kept as text", "<b>" + "a".repeat(100), "<b>" + "a".repeat(76) + "…"],
];
for (const [name, brief, want] of cases) {
  const title = logic.taskTitle({workflow: "w", inputs: {brief}});
  assert.equal(title, want, name);
  assert.ok(!lone.test(title), name + ": no broken character");
}
`, "logic.js")
}

// decisionScript loads the approval view with stubs for the window around it and
// runs each case: it sends a decision, lets the person act, then answers the request.
const decisionScript = `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const logic = require(process.argv[1]);
const source = fs.readFileSync(process.argv[2], "utf8");

function openView() {
  const dom = {"decision-text": {value: ""}, "decision-confirm": {disabled: false}};
  const view = vm.createContext({GoWorkerLogic: logic, t: (key) => key, tn: (key) => key, $: (id) => dom[id], calls: [], selected: [], waiting: []});
  vm.runInContext(` + "`" + `
    let activeApproval = null, activeTab = "work", selectedTaskId = "t_1", taskEvents = new Map();
    const currentSnapshot = {
      tasks: [{id: "t_1"}, {id: "t_2"}, {id: "t_3"}],
      approvals: ["1", "2", "3"].map((n) => ({id: "ap_" + n, task_id: "t_" + n, state: "pending"})),
    };
    const post = (body) => ({method: "POST", body});
    const setFeedback = () => {};
    const errorText = () => "failed";
    const selectTask = (id) => selected.push(id);
    const request = (url) => new Promise((resolve) => { calls.push(url); waiting.push(resolve); });
  ` + "`" + `, view);
  vm.runInContext(source, view);
  vm.runInContext('decisionMode = "approve"', view);
  return view;
}

const approval = {id: "ap_1", task_id: "t_1", hash: "h"};
const cases = [
  ["one send", () => {}, 1, ["t_2"]],
  ["a shortcut pressed twice", (view) => { view.again = view.submitDecision(approval); }, 1, ["t_2"]],
  ["moved to another task", (view) => vm.runInContext('selectedTaskId = "t_3"', view), 1, []],
  ["moved to another tab", (view) => vm.runInContext('activeTab = "cockpit"', view), 1, []],
];
(async () => {
  for (const [name, act, requests, selected] of cases) {
    const view = openView();
    const first = view.submitDecision(approval);
    act(view);
    for (const answer of view.waiting) answer({accepted: true});
    await Promise.all([first, view.again]);
    assert.equal(view.calls.length, requests, name + ": requests");
    assert.deepEqual(view.selected, selected, name + ": task opened after the answer");
    assert.equal(view.$("decision-confirm").disabled, false, name + ": button free again");
  }
})().catch((error) => { console.error(error); process.exit(1); });
`

// A decision is sent once, even when the keyboard shortcut repeats while the button is
// disabled, and its answer moves the person to the next approval only if they are still
// looking at the task that was decided.
func TestDecisionIsSentOnceAndKeepsThePersonWhereTheyAre(t *testing.T) {
	t.Parallel()
	runNode(t, decisionScript, "logic.js", "app/views/approval.js")
}
