package main

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFrontendLogicHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	script := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);

// canRequestChanges
assert.equal(logic.canRequestChanges(null), false);
assert.equal(logic.canRequestChanges({ state: "approved", max_revisions: 2, revisions: 0 }), false);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 0, revisions: 0 }), false);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 2, revisions: 2 }), false);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 2, revisions: 1 }), true);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 1 }), true);

// filterTasks + options
const tasks = [
  { id: "t1", project: "beta", status: "queued" },
  { id: "t2", project: "alpha", status: "succeeded" },
  { id: "t3", project: "alpha", status: "queued" },
];
assert.deepEqual(logic.taskFilterOptions(tasks), {
  projects: ["alpha", "beta"],
  statuses: ["queued", "succeeded"],
});
assert.deepEqual(logic.filterTasks(tasks, "", "").map((t) => t.id), ["t1", "t2", "t3"]);
assert.deepEqual(logic.filterTasks(tasks, "alpha", "").map((t) => t.id), ["t2", "t3"]);
assert.deepEqual(logic.filterTasks(tasks, "", "queued").map((t) => t.id), ["t1", "t3"]);
assert.deepEqual(logic.filterTasks(tasks, "alpha", "queued").map((t) => t.id), ["t3"]);
assert.deepEqual(logic.filterTasks(tasks, "beta", "succeeded"), []);

// taskUsageMap + formatters
const usage = logic.taskUsageMap({
  attempts: [
    { task_id: "t1", tokens_in: 100, tokens_out: 40, cost_micro_usd: 2500 },
    { task_id: "t1", tokens_in: 50, tokens_out: 10, cost_micro_usd: null },
    { task_id: "t2", tokens_in: null, tokens_out: null, cost_micro_usd: null },
  ],
});
assert.deepEqual(usage.t1, { tokens_in: 150, tokens_out: 50, cost_micro_usd: 2500 });
assert.deepEqual(usage.t2, { tokens_in: null, tokens_out: null, cost_micro_usd: null });
assert.equal(logic.formatTokenPair(usage.t1), "150 / 50");
assert.equal(logic.formatTokenPair(usage.t2), "—");
assert.equal(logic.formatTokenPair(undefined), "—");
assert.equal(logic.formatCost(null), "—");
assert.equal(logic.formatCost(2500, (n, d) => n.toFixed(d)), "$0.0025");
assert.equal(logic.formatCost(1_250_000, (n, d) => n.toFixed(d)), "$1.25");

// dailyTotals
const totals = logic.dailyTotals([
  { day: "2026-12-19", attempts: 1, unknown_attempts: 1, unknown_cost_attempts: 1, tokens_in: 0, tokens_out: 0, cost_micro_usd: 0 },
  { day: "2026-12-20", attempts: 1, unknown_attempts: 0, unknown_cost_attempts: 0, tokens_in: 100, tokens_out: 50, cost_micro_usd: 1000 },
  { day: "2026-12-20", attempts: 2, unknown_attempts: 1, unknown_cost_attempts: 1, tokens_in: 200, tokens_out: 30, cost_micro_usd: 3000 },
], 7);
assert.equal(totals.length, 2);
assert.deepEqual(totals[0], { day: "2026-12-20", attempts: 3, tokens_in: 300, tokens_out: 80, cost_micro_usd: 4000 });
assert.deepEqual(totals[1], { day: "2026-12-19", attempts: 1, tokens_in: null, tokens_out: null, cost_micro_usd: null });
`
	logicPath, err := filepath.Abs(filepath.Join("frontend", "logic.js"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", script, logicPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("logic.js test failed: %v\n%s", err, out)
	}
}
