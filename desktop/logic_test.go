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

assert.deepEqual(logic.statusSummary({paused: false}), {tone: "green", parts: [{key: "summary.ready"}]});
assert.equal(logic.statusSummary({paused: true}).tone, "amber");
assert.equal(logic.statusSummary({paused: true, interrupted: 1}).tone, "red");
assert.deepEqual(logic.statusSummary({paused: false, needsReview: 2, running: 3, waiting: 4}), {
  tone: "amber", parts: [{key: "summary.ready"}, {key: "summary.needs_review", count: 2},
    {key: "summary.working", count: 3}, {key: "summary.waiting", count: 4}],
});
const statuses = ["awaiting_approval", "queued", "interrupted", "running", "cancelling", "ready", "paused_quota", "succeeded", "failed", "cancelled", "unknown"];
const grouped = logic.groupTasks(statuses.map((status) => ({status})));
assert.deepEqual(grouped.attention.map((task) => task.status), ["awaiting_approval", "interrupted"]);
assert.deepEqual(grouped.active.map((task) => task.status), ["queued", "running", "cancelling", "ready", "paused_quota"]);
assert.deepEqual(grouped.done.map((task) => task.status), ["succeeded", "failed", "cancelled", "unknown"]);
assert.equal(logic.showFilters(3, "", ""), false);
assert.equal(logic.showFilters(4, "", ""), true);
assert.equal(logic.showFilters(1, "project", ""), true);
assert.equal(logic.showFilters(1, "", "running"), true);

const steps = [{id: "a", type: "agent"}, {id: "b", type: "check"}, {id: "c", type: "approval"}];
const states = (index, status) => logic.stepProgress(steps, index, status).map((step) => step.state);
assert.deepEqual(states(0, "running"), ["current", "pending", "pending"]);
assert.deepEqual(states(2, "awaiting_approval"), ["done", "done", "current"]);
assert.deepEqual(states(2, "succeeded"), ["done", "done", "done"]);
assert.deepEqual(states(1, "failed"), ["done", "failed", "pending"]);
assert.deepEqual(logic.stepProgress(null, 0, "running"), []);
assert.deepEqual(logic.stepProgress(steps, 3, "running"), []);
assert.deepEqual(states(3, "succeeded"), ["done", "done", "done"]);
assert.deepEqual(logic.stepProgress(steps, 4, "succeeded"), []);
const patch = ["diff --git a/a b/a", "--- a/a", "+++ b/a", "@@ -1 +1 @@", "-old", "+new", " context", "diff --git a/b b/b", "new file mode 100644", "--- /dev/null", "+++ b/b", "+added"].join("\n");
const parsed = logic.parseDiff(patch);
assert.deepEqual([parsed.files, parsed.added, parsed.removed], [2, 2, 1]);
assert.deepEqual(parsed.lines.map((line) => line.kind), ["file", "file", "file", "hunk", "del", "add", "ctx", "file", "file", "file", "file", "add"]);
assert.deepEqual(logic.parseDiff(""), {lines: [], files: 0, added: 0, removed: 0});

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

// permissionLabelKey & providerLabelKey
assert.equal(logic.permissionLabelKey("", false), "team.permission.read_only");
assert.equal(logic.permissionLabelKey("read_only", false), "team.permission.read_only");
assert.equal(logic.permissionLabelKey("read_only", true), "team.permission.read_only_network");
assert.equal(logic.permissionLabelKey("edit", false), "team.permission.edit");
assert.equal(logic.permissionLabelKey("edit", true), "team.permission.edit_network");
assert.equal(logic.permissionLabelKey("edit_and_run", false), "team.permission.edit_and_run");
assert.equal(logic.permissionLabelKey("edit_and_run", true), "team.permission.edit_and_run_network");
assert.equal(logic.permissionLabelKey("custom", false), "team.permission.unknown");
assert.equal(logic.permissionLabelKey("custom", true), "team.permission.unknown_network");

assert.equal(logic.providerLabelKey("codex"), "team.provider.codex");
assert.equal(logic.providerLabelKey("claude"), "team.provider.claude");
assert.equal(logic.providerLabelKey("antigravity"), "team.provider.antigravity");
assert.equal(logic.providerLabelKey("fake"), "team.provider.fake");
assert.equal(logic.providerLabelKey("other"), "team.provider.unknown");
assert.equal(logic.providerLabelKey(""), "team.provider.unknown");

// splitProfileGrants & memberFieldForPath
const baseConfig = {
  apiVersion: "goworker/v1",
  custom_top: { nested: [1, 2] },
  tools: [
    { name: "task.status", kind: "hub" },
    { name: "docs", kind: "mcp", expose: ["read"] },
  ],
  skills: { review: { description: "Review diffs" } },
  projects: { repo: { root: "/work/repo" } },
  profiles: {
    dev: {
      adapter: "claude",
      model: "sonnet",
      instructions: "Keep diffs small.",
      timeout: "30m0s",
      isolation: "none",
      access: "edit_and_run",
      network: false,
      max_turns: 20,
      max_output_bytes: 4194304,
      tools: ["task.status", "docs.read"],
      skills: ["review"],
      native: { extra_native: "kept" },
      unknown_profile_field: { flag: true },
    },
    ops: {
      adapter: "fake",
      access: "read_only",
    },
  },
  team: {
    ada: {
      profile: "dev",
      role: "Engineer",
      description: "Implements changes.",
      unknown_member_field: "preserved",
    },
  },
  workflows: {
    fix: { projects: ["repo"], steps: [{ id: "run", type: "agent", profile: "dev" }] },
  },
};
const originalSnapshot = JSON.stringify(baseConfig);

assert.deepEqual(logic.splitProfileGrants(baseConfig, ["task.status", "docs.read"]), {
  tools: ["task.status"],
  mcp: ["docs.read"],
});
assert.equal(logic.memberFieldForPath("team.ada.role", "ada", "dev", 1), "role");
assert.equal(logic.memberFieldForPath("team.ada.description", "ada", "dev", 1), "description");
assert.equal(logic.memberFieldForPath("team.ada", "ada", "dev", 1), "name");
assert.equal(logic.memberFieldForPath("profiles.dev.max_turns", "ada", "dev", 1), "max_turns");
assert.equal(logic.memberFieldForPath("profiles.dev.tools[0]", "ada", "dev", 1), "tools");
assert.equal(logic.memberFieldForPath("profiles.dev.tools[1]", "ada", "dev", 1), "mcp");
assert.equal(logic.memberFieldForPath("profiles.dev.skills[0]", "ada", "dev", 1), "skills");
assert.equal(logic.memberFieldForPath("workflows.fix.steps[0]", "ada", "dev", 1), null);

// applyMemberEdit: edit existing member, preserve unknown fields, do not mutate input
const inputTools = ["task.status"];
const inputMcp = ["docs.*"];
const inputSkills = ["review"];
const updated = logic.applyMemberEdit(baseConfig, {
  originalName: "ada",
  name: "ada",
  role: "Staff Engineer",
  description: "Designs and implements backend features.",
  adapter: "codex",
  access: "edit_and_run",
  network: true,
  instructions: "",
  model: "",
  timeout: "45m",
  isolation: "none",
  tools: inputTools,
  mcp: inputMcp,
  skills: inputSkills,
  max_turns: "",
});
inputTools.push("mutated");
assert.equal(JSON.stringify(baseConfig), originalSnapshot, "input config must not be mutated");
assert.notEqual(updated, baseConfig);
assert.deepEqual(updated.custom_top, { nested: [1, 2] });
assert.equal(updated.team.ada.profile, "dev");
assert.equal(updated.team.ada.role, "Staff Engineer");
assert.equal(updated.team.ada.description, "Designs and implements backend features.");
assert.equal(updated.team.ada.unknown_member_field, "preserved");
assert.equal(updated.profiles.dev.adapter, "codex");
assert.equal(updated.profiles.dev.access, "edit_and_run");
assert.equal(updated.profiles.dev.network, true);
assert.equal("instructions" in updated.profiles.dev, false);
assert.equal("model" in updated.profiles.dev, false);
assert.equal("max_turns" in updated.profiles.dev, false);
assert.equal(updated.profiles.dev.timeout, "45m");
assert.equal(updated.profiles.dev.max_output_bytes, 4194304);
assert.deepEqual(updated.profiles.dev.native, { extra_native: "kept" });
assert.deepEqual(updated.profiles.dev.unknown_profile_field, { flag: true });
assert.deepEqual(updated.profiles.dev.tools, ["task.status", "docs.*"]);
assert.deepEqual(updated.profiles.dev.skills, ["review"]);
assert.deepEqual(updated.profiles.ops, { adapter: "fake", access: "read_only" });

// applyMemberEdit: add new member (including when team section was absent)
const withoutTeam = {
  apiVersion: "goworker/v1",
  projects: { repo: { root: "/work/repo" } },
  workflows: { fix: { projects: ["repo"], steps: [] } },
};
const withoutTeamSnap = JSON.stringify(withoutTeam);
const withNew = logic.applyMemberEdit(withoutTeam, {
  isNew: true,
  name: "grace",
  role: "Reviewer",
  description: "Reviews diffs and checks.",
  adapter: "claude",
  access: "read_only",
  network: false,
  instructions: "Check edge cases.",
  model: "opus",
  timeout: "20m",
  isolation: "none",
  tools: [],
  mcp: [],
  skills: [],
  max_turns: "15",
});
assert.equal(JSON.stringify(withoutTeam), withoutTeamSnap);
assert.deepEqual(withNew.team.grace, {
  profile: "grace",
  role: "Reviewer",
  description: "Reviews diffs and checks.",
});
assert.deepEqual(withNew.profiles.grace, {
  adapter: "claude",
  access: "read_only",
  network: false,
  instructions: "Check edge cases.",
  model: "opus",
  timeout: "20m",
  isolation: "none",
  max_turns: 15,
});

// applyMemberEdit: duplicate add rejected, rename not allowed
assert.throws(() => logic.applyMemberEdit(baseConfig, {
  isNew: true,
  name: "ada",
  role: "Duplicate",
  adapter: "fake",
}), /already exists/);
assert.throws(() => logic.applyMemberEdit(baseConfig, {
  originalName: "ada",
  name: "grace",
  role: "Engineer",
}), /renaming a team member is not allowed/);
assert.throws(() => logic.applyMemberEdit(baseConfig, {
  isNew: false,
  name: "grace",
  role: "Engineer",
}), /renaming a team member is not allowed/);
assert.throws(() => logic.applyMemberEdit(baseConfig, {
  mode: "edit",
  name: "grace",
  role: "Engineer",
}), /renaming a team member is not allowed/);
assert.throws(() => logic.applyMemberEdit(baseConfig, {
  isNew: true,
  name: "   ",
  role: "Engineer",
}), /name is required/);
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
