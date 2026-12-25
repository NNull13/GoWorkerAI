package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode"
)

func TestFrontendLogicHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	scriptBody := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);

const allOn = {approval: true, failure: true, pause: true, mission: true};
for (const [name, stored, expected] of [
  ["nothing stored", null, allOn],
  ["damaged", "{", allOn],
  ["one off", '{"pause":false}', {...allOn, pause: false}],
  ["all off", '{"approval":false,"failure":false,"pause":false,"mission":false}', {approval: false, failure: false, pause: false, mission: false}],
  ["not a boolean", '{"approval":0}', allOn],
]) assert.deepEqual(logic.notifyPrefs(stored), expected, name);

const titleCases = [
  ["no inputs", {workflow: "fix"}, "fix"],
  ["summary only", {workflow: "fix", inputs: {summary: "  Repair  "}}, "  Repair  "],
  ["board ID only", {workflow: "fix", inputs: {board_id: "TD-004"}}, "TD-004 · fix"],
  ["both", {workflow: "fix", inputs: {board_id: "TD-004", summary: "Repair"}}, "TD-004 · Repair"],
  ["already prefixed", {workflow: "fix", inputs: {board_id: "TD-004", summary: "TD-004 · Repair"}}, "TD-004 · Repair"],
  ["blank strings", {workflow: "fix", inputs: {board_id: "  ", summary: " \t"}}, "fix"],
  ["blank summary", {workflow: "fix", inputs: {board_id: "TD-004", summary: " "}}, "TD-004 · fix"],
  ["blank board ID", {workflow: "fix", inputs: {board_id: " ", summary: "Repair"}}, "Repair"],
  ["non-string values", {workflow: "fix", inputs: {board_id: 42, summary: {}}}, "fix"],
  ["non-string board ID", {workflow: "fix", inputs: {board_id: 42, summary: "Repair"}}, "Repair"],
  ["non-string summary", {workflow: "fix", inputs: {board_id: "TD-004", summary: 42}}, "TD-004 · fix"],
];
for (const [name, task, expected] of titleCases) assert.equal(logic.taskTitle(task), expected, name);

assert.deepEqual(logic.statusSummary(), {tone: "green", parts: [{key: "summary.ready"}]});
assert.deepEqual(logic.statusSummary({paused: false}), {tone: "green", parts: [{key: "summary.ready"}]});
assert.deepEqual(logic.statusSummary({paused: false, running: 1, waiting: 2}), {
  tone: "green", parts: [{key: "summary.ready"}, {key: "summary.working", count: 1}, {key: "summary.waiting", count: 2}],
});
assert.deepEqual(logic.statusSummary({paused: true}), {tone: "amber", parts: [{key: "summary.paused"}]});
assert.deepEqual(logic.statusSummary({paused: true, interrupted: 1}), {
  tone: "red", parts: [{key: "summary.paused"}, {key: "summary.interrupted", count: 1}],
});
assert.deepEqual(logic.statusSummary({paused: true, failed: 2}), {
  tone: "red", parts: [{key: "summary.paused"}, {key: "summary.failed", count: 2}],
});
assert.deepEqual(logic.statusSummary({paused: false, failed: 1}), {
  tone: "red", parts: [{key: "summary.failed", count: 1}],
});
assert.deepEqual(logic.statusSummary({paused: false, interrupted: 2}), {
  tone: "red", parts: [{key: "summary.interrupted", count: 2}],
});
assert.deepEqual(logic.statusSummary({paused: false, failed: 2, interrupted: 1, needsReview: 1, running: 3, waiting: 4}), {
  tone: "red", parts: [
    {key: "summary.failed", count: 2},
    {key: "summary.interrupted", count: 1},
    {key: "summary.needs_review", count: 1},
    {key: "summary.working", count: 3},
    {key: "summary.waiting", count: 4},
  ],
});
assert.deepEqual(logic.statusSummary({paused: false, needsReview: 2, running: 3, waiting: 4}), {
  tone: "amber", parts: [{key: "summary.ready"}, {key: "summary.needs_review", count: 2},
    {key: "summary.working", count: 3}, {key: "summary.waiting", count: 4}],
});
// A queue that stands still because of the approvals says so, unless something else explains it.
const queuedTask = {project: "app", status: "queued"}, decision = {project: "app", status: "awaiting_approval"};
assert.deepEqual(logic.stuckQueue({hub: {}, tasks: [queuedTask, queuedTask, decision]}), {project: "app", queued: 2});
for (const [name, snapshot] of Object.entries({
  nothing: undefined,
  "no approval": {hub: {}, tasks: [queuedTask]},
  "another project": {hub: {}, tasks: [queuedTask, {...decision, project: "web"}]},
  "work in progress": {hub: {}, tasks: [queuedTask, decision, {project: "web", status: "running"}]},
  paused: {hub: {paused: true}, tasks: [queuedTask, decision]},
  held: {hub: {held: [{project: "app"}]}, tasks: [queuedTask, decision]},
})) assert.equal(logic.stuckQueue(snapshot), null, name);
assert.deepEqual(logic.taskProjects([{project: "web"}, {project: "app"}, {project: "web"}, {}]), ["app", "web"]);
assert.deepEqual(logic.taskProjects(undefined), []);
assert.deepEqual(logic.filterTasks([{id: "a", project: "app"}, {id: "b", project: "web"}], "web").map((task) => task.id), ["b"]);
assert.equal(logic.filterTasks([{project: "app"}], "").length, 1);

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
assert.deepEqual(logic.stepProgress([
  {id: "implement", type: "agent", check: true},
  {id: "review", type: "approval"},
], 2, "awaiting_approval", {implement: "implementer-claude"}), [
  {id: "implement", type: "agent", check: true, index: 0, state: "done", member: "implementer-claude"},
  {id: "review", type: "approval", check: false, index: 2, state: "current"},
]);
const checked = [{id: "implement", type: "agent", check: true}, {id: "review", type: "agent"}, {id: "approve", type: "approval"}];
assert.deepEqual(logic.stepProgress(checked, 1, "running").map((step) => [step.id, step.state]), [["implement", "current"], ["review", "pending"], ["approve", "pending"]]);
assert.deepEqual(logic.stepProgress(checked, 1, "failed").map((step) => step.state), ["failed", "pending", "pending"]);
assert.deepEqual([0, 1, 2, 3, 4].map((index) => logic.stepPosition(checked, index).n), [1, 1, 2, 3, null]);
assert.equal(logic.stepPosition(checked, 0).total, 3);
assert.deepEqual(logic.stepOwners({
  task: {id: "t_1", step: 2, status: "running", steps: [{step_id: "implement", member: "implementer-claude"}]},
  members: [{name: "reviewer-codex", running: ["t_1"]}], steps: checked,
}), {implement: "implementer-claude", review: "reviewer-codex"});
assert.equal(logic.isClosed({handled: true}), true);
assert.equal(logic.isClosed({superseded: true}), true);
assert.equal(logic.isClosed({status: "failed"}), false);
const olderCases = [
  ["keeps loaded finished tasks the newest page moved past",
    {tasks: [{id: "t_3", seq: 3, status: "succeeded"}, {id: "t_4", seq: 4, status: "running"}]},
    {tasks: [{id: "t_1", seq: 1, status: "failed"}, {id: "t_2", seq: 2, status: "succeeded"}, {id: "t_3", seq: 3, status: "succeeded"}], next: "t_1"},
    ["t_1", "t_2", "t_3", "t_4"], "t_1"],
  ["the new snapshot wins for a task in both",
    {tasks: [{id: "t_2", seq: 2, status: "succeeded", handled: true}]},
    {tasks: [{id: "t_2", seq: 2, status: "succeeded"}], next: "t_2"},
    ["t_2"], "t_2"],
  ["drops an earlier task that was not finished",
    {tasks: [{id: "t_3", seq: 3, status: "succeeded"}]},
    {tasks: [{id: "t_1", seq: 1, status: "running"}], next: "t_1"},
    ["t_3"], "t_1"],
  ["no older tasks left",
    {tasks: [{id: "t_2", seq: 2, status: "succeeded"}], next: "t_2"},
    {tasks: [{id: "t_1", seq: 1, status: "succeeded"}]},
    ["t_1", "t_2"], undefined],
];
for (const [name, snapshot, earlier, ids, next] of olderCases) {
  const merged = logic.withOlderTasks(snapshot, earlier);
  assert.deepEqual(merged.tasks.map((task) => task.id), ids, name);
  assert.equal(merged.next, next, name);
}

const reloadCases = [
  ["reads older pages until the loaded count is back, with fresh marks",
    {tasks: [{id: "t_4", seq: 4, status: "succeeded"}], next: "t_4"},
    {tasks: [{id: "t_2", seq: 2, status: "failed"}, {id: "t_3", seq: 3, status: "succeeded"}, {id: "t_4", seq: 4, status: "succeeded"}], next: "t_2"},
    {t_4: {tasks: [{id: "t_3", seq: 3, status: "succeeded"}, {id: "t_2", seq: 2, status: "failed", handled: true}], next: "t_2"}},
    ["t_2", "t_3", "t_4"], ["t_4"], "t_2"],
  ["reads nothing when nothing was loaded",
    {tasks: [{id: "t_4", seq: 4, status: "succeeded"}], next: "t_4"},
    {tasks: [{id: "t_4", seq: 4, status: "succeeded"}], next: "t_4"},
    {}, ["t_4"], [], "t_4"],
  ["stops when no older tasks remain",
    {tasks: [{id: "t_4", seq: 4, status: "succeeded"}]},
    {tasks: [{id: "t_1", seq: 1, status: "succeeded"}, {id: "t_4", seq: 4, status: "succeeded"}]},
    {}, ["t_4"], [], undefined],
];
(async () => {
  for (const [name, snapshot, earlier, pages, ids, fetched, next] of reloadCases) {
    const asked = [];
    const merged = await logic.reloadOlderTasks(snapshot, earlier, async (before) => { asked.push(before); return pages[before]; });
    assert.deepEqual(merged.tasks.map((task) => task.id), ids, name);
    assert.deepEqual(asked, fetched, name);
    assert.equal(merged.next, next, name);
    assert.equal(merged.tasks.some((task) => task.handled), name.includes("fresh marks"), name);
  }
})();

assert.deepEqual(logic.mergeEvents([{seq: 3}, {seq: 4}], [{seq: 1}, {seq: 3}, {seq: 2}]).map((event) => event.seq), [1, 2, 3, 4]);
const pruned = logic.pruneEvents([{seq: 1, kind: "agent_message"}, {seq: 2, kind: "running"}, {seq: 3, kind: "agent_message"}, {seq: 4, kind: "agent_message"}], 3, new Set(["agent_message"]));
assert.deepEqual(pruned.map((event) => event.seq), [2, 3, 4]);
assert.equal(logic.pruneEvents([{seq: 1, kind: "running"}], 3, new Set(["agent_message"])).length, 1);
const patch = ["diff --git a/a b/a", "index 1..2 100644", "--- a/a", "+++ b/a", "@@ -1,2 +1 @@", "--- a removed comment", "-old", "+new", " context",
  "diff --git a/b b/b", "new file mode 100644", "--- /dev/null", "+++ b/b", "@@ -0,0 +1 @@", "+added",
  "diff --git a/img.png b/img.png", "deleted file mode 100644", "GIT binary patch", "literal 3", "KcmZ", "",
  "diff --git a/old name b/dir/new name", "similarity index 100%", "rename from old name", "rename to dir/new name"].join("\n");
const parsed = logic.parseDiff(patch);
assert.deepEqual([parsed.files, parsed.added, parsed.removed], [4, 2, 2]);
assert.deepEqual(parsed.lines, [
  {kind: "file", text: "a", change: ""}, {kind: "hunk", text: "@@ -1,2 +1 @@"}, {kind: "del", text: "--- a removed comment"},
  {kind: "del", text: "-old"}, {kind: "add", text: "+new"}, {kind: "ctx", text: " context"},
  {kind: "file", text: "b", change: "added"}, {kind: "hunk", text: "@@ -0,0 +1 @@"}, {kind: "add", text: "+added"},
  {kind: "file", text: "img.png", change: "deleted"}, {kind: "binary", text: ""},
  {kind: "file", text: "dir/new name", change: "renamed", from: "old name"},
]);
assert.deepEqual(logic.parseDiff(""), {lines: [], files: 0, added: 0, removed: 0});

// canRequestChanges
assert.equal(logic.canRequestChanges(null), false);
assert.equal(logic.canRequestChanges({ state: "approved", max_revisions: 2, revisions: 0 }), false);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 0, revisions: 0 }), false);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 2, revisions: 2 }), false);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 2, revisions: 1 }), true);
assert.equal(logic.canRequestChanges({ state: "pending", max_revisions: 1 }), true);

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
assert.equal(logic.taskStopBanner({ status: "running" }), null);
assert.equal(logic.taskStopBanner({ status: "failed", reason: "boom" }).reason, "boom");
assert.equal(logic.taskStopBanner({ status: "awaiting_approval" }).kind, "awaiting_approval");
assert.equal(logic.taskStopBanner({ status: "paused", resume_at: "2030-01-01T00:00:00Z" }).kind, "paused");
assert.equal(logic.taskStopBanner({ status: "paused", reason: "config_changed" }).kind, "paused_config_changed");
assert.equal(logic.taskStopBanner({ status: "paused", reason: "login_required" }).kind, "paused_login_required");
assert.equal(logic.taskStatus({ status: "paused", reason: "config_changed" }), "paused_config_changed");
assert.equal(logic.taskStatus({ status: "paused", reason: "login_required" }), "paused_login_required");
assert.equal(logic.taskStatus({ status: "paused", reason: "provider_limit" }), "paused");
assert.equal(logic.quotaCountdown("2030-01-01T01:30:00Z", Date.parse("2030-01-01T00:00:00Z")).key, "task.countdown.hm");
assert.equal(logic.stepCostTable([]), null);
const table = logic.stepCostTable([{ step: 0, step_id: "a", tokens_in: 10, tokens_out: null, duration_ms: 0 }, { step: 1, step_id: "b", tokens_in: 5 }]);
assert.equal(table.total.tokens_in, 15);
assert.equal(table.columns.tokensOut, false);
assert.equal(logic.formatInputPreview("x".repeat(300), 200).full.length, 300);
assert.equal(logic.formatInputPreview("short", 200).full, null);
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

const multiModelConfig = JSON.parse(JSON.stringify(baseConfig));
delete multiModelConfig.profiles.dev.model;
multiModelConfig.profiles.dev.models = ["sonnet", "opus"];
multiModelConfig.profiles.dev.model_strategy = "rotate";
const editedMultiModel = logic.applyMemberEdit(multiModelConfig, {
  originalName: "ada", name: "ada", role: "Lead Engineer", model: "sonnet",
});
assert.deepEqual(editedMultiModel.profiles.dev.models, ["sonnet", "opus"]);
assert.equal(editedMultiModel.profiles.dev.model_strategy, "rotate");
assert.equal("model" in editedMultiModel.profiles.dev, false);

// Several providers: in turns they work at the same time, so there is room for each one.
const share = (config, adapters, strategy) => {
  const [adapter, ...alternates] = adapters;
  return logic.applyMemberEdit(config, { originalName: "ada", name: "ada", ...adapter, alternates, adapter_strategy: strategy });
};
const [codex, claude] = [{ adapter: "codex", model: "" }, { adapter: "claude", model: "sonnet" }];
const inTurns = share(multiModelConfig, [codex, claude], "rotate");
assert.deepEqual(logic.memberProviders(inTurns.profiles.dev), [codex, claude]);
assert.equal(inTurns.profiles.dev.adapter_strategy, "rotate");
assert.equal("models" in inTurns.profiles.dev || "model_strategy" in inTurns.profiles.dev, false);
assert.equal(inTurns.team.ada.max_parallel, 2);
assert.ok(inTurns.max_slots >= 2 && Object.values(inTurns.projects ?? {}).every((project) => project.max_parallel >= 2));
const byPriority = share(inTurns, [claude, codex], "fallback");
assert.deepEqual(byPriority.profiles.dev.alternates, [{ adapter: "codex" }]);
assert.equal(byPriority.profiles.dev.model, "sonnet");
assert.equal("adapter_strategy" in byPriority.profiles.dev, false);
assert.equal(byPriority.team.ada.max_parallel, 1);
const onlyOne = share(inTurns, [claude], "rotate");
assert.equal("alternates" in onlyOne.profiles.dev || "adapter_strategy" in onlyOne.profiles.dev, false);
const manual = JSON.parse(JSON.stringify(multiModelConfig));
manual.team.ada.max_parallel = 5;
assert.equal(share(manual, [codex, claude], "rotate").team.ada.max_parallel, 5, "a number that the person chose stays");
assert.equal(logic.memberFieldForPath("profiles.dev.alternates[0].model", "ada", "dev"), "adapter");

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

// toYAML: deterministic key order, maps, arrays, quoting rules, primitives
const yamlDoc = logic.toYAML({
  z_first: "plain-text",
  a_second: 42,
  flag_on: true,
  flag_off: false,
  nothing: null,
  omitted: undefined,
  empty_list: [],
  empty_map: {},
  needs_quotes: ["", "true", "NULL", "42", "-3.5", "2026-12-20", "10:30", "note: value", "item #1", "-dash", " padded ", "line1\nline2"],
  steps: [
    { id: "implement", type: "agent", profile: "dev", prompt: "Fix the bug." },
    { id: "review", type: "approval", of: ["implement"] },
  ],
  "key:with:colon": "ok",
});
assert.equal(yamlDoc, [
  'z_first: plain-text',
  'a_second: 42',
  'flag_on: true',
  'flag_off: false',
  'nothing: null',
  'empty_list: []',
  'empty_map: {}',
  'needs_quotes:',
  '  - ""',
  '  - "true"',
  '  - "NULL"',
  '  - "42"',
  '  - "-3.5"',
  '  - "2026-12-20"',
  '  - "10:30"',
  '  - "note: value"',
  '  - "item #1"',
  '  - "-dash"',
  '  - " padded "',
  '  - "line1\\nline2"',
  'steps:',
  '  - id: implement',
  '    type: agent',
  '    profile: dev',
  '    prompt: Fix the bug.',
  '  - id: review',
  '    type: approval',
  '    of:',
  '      - implement',
  '"key:with:colon": ok',
  '',
].join("\n"));

// nextStepId
assert.equal(logic.nextStepId("agent", []), "agent");
assert.equal(logic.nextStepId("agent", [{ id: "agent" }]), "agent-2");
assert.equal(logic.nextStepId("check", [{ id: "check" }, { id: "check-2" }]), "check-3");
assert.equal(logic.nextStepId("approval", [{ id: "review" }]), "review-2");
assert.equal(logic.nextStepId("decision", ["agent"]), "decision");

// workflowTemplate
const tplFix = logic.workflowTemplate("fix-issue", baseConfig);
assert.equal(tplFix.name, "fix-issue");
assert.deepEqual(tplFix.projects, ["repo"]);
assert.deepEqual(tplFix.inputs, { issue: { type: "string", required: true, max_bytes: 8000 } });
assert.deepEqual(tplFix.steps.map((s) => [s.id, s.type, s.profile || ""]), [
  ["implement", "agent", "dev"],
  ["test", "check", ""],
  ["review", "approval", ""],
]);
assert.deepEqual(tplFix.steps[2].of, ["implement", "test"]);

const tplTests = logic.workflowTemplate("write-tests", baseConfig);
assert.equal(tplTests.name, "write-tests");
assert.equal(tplTests.steps[0].profile, "dev");
assert.ok(tplTests.inputs.target);

// A template that changes files does not propose a member that can only read, even first in the team.
for (const [access, want] of [[["read_only", "edit"], "b"], [["edit", "edit_and_run"], "b"], [["read_only", "read_only"], "a"]]) {
  const team = { projects: {repo: {}}, team: { a: {}, b: {} }, profiles: { a: { access: access[0] }, b: { access: access[1] } } };
  assert.equal(logic.workflowTemplate("fix-issue", team).steps[0].profile, want, String(access));
  assert.equal(logic.workflowTemplate("write-tests", team).steps[0].profile, want, String(access));
}

// review-only prefers a read-only member/profile ("ops" has access: read_only, "dev" has edit_and_run)
const tplReview = logic.workflowTemplate("review-only", baseConfig);
assert.equal(tplReview.name, "review-only");
assert.equal(tplReview.steps[0].profile, "ops");
assert.deepEqual(tplReview.steps.map((s) => s.type), ["agent", "approval"]);
assert.deepEqual(tplReview.steps[1].of, ["review-code"]);

// Between two members that only read, it is the one without tools and not a coordinator.
const readers = { projects: {repo: {}}, profiles: { boss: { access: "read_only", tools: ["task.submit"] }, reader: { access: "read_only" } } };
assert.equal(logic.workflowTemplate("review-only", readers).steps[0].profile, "reader");
delete readers.profiles.reader;
assert.equal(logic.workflowTemplate("invoice", readers).steps[0].profile, "boss");

const tplPull = logic.workflowTemplate("review-pr", baseConfig);
assert.equal(tplPull.steps[0].profile, "ops");
assert.ok(tplPull.inputs[tplPull.starts_from].required);
const renamedPull = logic.applyWorkflowEdit({...baseConfig, workflows: {"review-pr": tplPull}},
  {originalName: "review-pr", name: "review-pr", projects: ["repo"], starts_from: "change", inputs: [{originalName: "pull_request", name: "change", kind: "text", required: true, max_bytes: "300"}]});
assert.equal(renamedPull.workflows["review-pr"].starts_from, "change");

const tplBlank = logic.workflowTemplate("blank", baseConfig);
assert.deepEqual(tplBlank, { name: "", projects: ["repo"], inputs: {}, steps: [] });

const collidingCatalog = { ...baseConfig, workflows: { "fix-issue": { projects: ["repo"], steps: [] } } };
assert.equal(logic.workflowTemplate("fix-issue", collidingCatalog).name, "fix-issue-2");
assert.deepEqual(logic.workflowTemplate("fix", null).projects, []);
assert.throws(() => logic.workflowTemplate("unknown-kind", baseConfig), /unknown workflow template/);

// applyWorkflowEdit: preserve unknown fields, no mutation, all input & step types
const wfBase = {
  apiVersion: "goworker/v1",
  extra_root: "kept",
  projects: { repo: { root: "/work/repo" }, web: { root: "/work/web" } },
  profiles: { dev: { adapter: "codex", access: "edit_and_run" } },
  team: { ada: { profile: "dev", role: "Engineer", description: "Builds." } },
  workflows: {
    fix: {
      fresh_session: true,
      unknown_wf_field: { tag: 7 },
      projects: ["repo"],
      inputs: {
        issue: { type: "string", required: true, max_bytes: 8000, unknown_in_field: "kept-in" },
      },
      steps: [
        {
          id: "run",
          type: "agent",
          profile: "dev",
          prompt: "Old prompt",
          unknown_step_field: "kept-step",
          output: {
            max_bytes: 4096,
            extra_out: "kept-out",
            fields: [{ name: "summary", type: "string", required: true, max_bytes: 1000, extra_f: 1 }],
          },
        },
      ],
    },
    untouched: { projects: ["web"], steps: [{ id: "chk", type: "check" }] },
  },
};
const wfBaseSnap = JSON.stringify(wfBase);
const editProjects = ["repo", "web"];
const editedWfConfig = logic.applyWorkflowEdit(wfBase, {
  originalName: "fix",
  name: "fix",
  projects: editProjects,
  inputs: [
    { name: "issue", kind: "text", required: true, max_bytes: "" },
    { name: "severity", kind: "choice", required: true, choices: "low, high" },
    { name: "dry_run", kind: "yes-no", required: false, max_bytes: "999" },
    { name: "retries", kind: "number", required: true },
    { name: "budget", kind: "decimal", required: false, max_bytes: "999", choices: "" },
  ],
  steps: [
    {
      id: "run",
      type: "agent",
      member: "ada",
      prompt: "Fix carefully.",
      max_fix_attempts: "2",
      fresh_session: true,
      output: {
        fields: [
          { name: "summary", kind: "text", required: true, max_bytes: "1500" },
          { name: "ok", kind: "yes-no", required: true },
        ],
      },
    },
    { id: "test", type: "check", prompt: "ignored-on-check" },
    { id: "approve", type: "approval", of: ["run", "test"], max_revisions: "3" },
  ],
});
editProjects.push("mutated");
assert.equal(JSON.stringify(wfBase), wfBaseSnap, "applyWorkflowEdit must not mutate input config");
assert.equal(editedWfConfig.extra_root, "kept");
assert.deepEqual(editedWfConfig.workflows.untouched, { projects: ["web"], steps: [{ id: "chk", type: "check" }] });

const editedFix = editedWfConfig.workflows.fix;
assert.equal(editedFix.fresh_session, true);
assert.deepEqual(editedFix.unknown_wf_field, { tag: 7 });
assert.deepEqual(editedFix.projects, ["repo", "web"]);
assert.deepEqual(editedFix.inputs.issue, {
  type: "string",
  required: true,
  max_bytes: 8000,
  unknown_in_field: "kept-in",
});
assert.deepEqual(editedFix.inputs.severity, {
  type: "string",
  required: true,
  max_bytes: 4000,
  enum: ["low", "high"],
});
assert.deepEqual(editedFix.inputs.dry_run, { type: "boolean" });
assert.deepEqual(editedFix.inputs.retries, { type: "integer", required: true });
assert.deepEqual(editedFix.inputs.budget, { type: "decimal" });

assert.equal(editedFix.steps.length, 3);
assert.equal(editedFix.steps[0].profile, "dev");
assert.equal(editedFix.steps[0].prompt, "Fix carefully.");
assert.equal(editedFix.steps[0].max_fix_attempts, 2);
assert.equal(editedFix.steps[0].fresh_session, true);
assert.equal(editedFix.steps[0].unknown_step_field, "kept-step");
assert.equal(editedFix.steps[0].output.max_bytes, 4096);
assert.equal(editedFix.steps[0].output.extra_out, "kept-out");
assert.deepEqual(editedFix.steps[0].output.fields[0], {
  name: "summary",
  type: "string",
  required: true,
  max_bytes: 1500,
  extra_f: 1,
});
assert.deepEqual(editedFix.steps[0].output.fields[1], {
  name: "ok",
  type: "boolean",
  required: true,
});
assert.deepEqual(editedFix.steps[1], { id: "test", type: "check" });
assert.deepEqual(editedFix.steps[2], {
  id: "approve",
  type: "approval",
  of: ["run", "test"],
  max_revisions: 3,
});

// applyWorkflowEdit: step fields the editor does not model round-trip unchanged
const gatedBase = {
  workflows: {
    gated: {
      projects: ["repo"],
      steps: [
        { id: "implement", type: "agent", role: "Engineer", check: true, context: { touches: ["internal/"] } },
        { id: "review", type: "agent", profile: "dev", output: { fields: [{ name: "verdict", type: "string", max_bytes: 10 }] },
          rework: { step: "implement", when: { field: "verdict", equals: "changes" }, max_rounds: 2 } },
        { id: "coordinate", type: "agent", profile: "dev", wake: { on: ["child_finished"], batch: "2m" } },
        { id: "gate", type: "approval", of: ["implement", "review"], revise: "implement", policy: "by_risk", judge: "review" },
      ],
    },
  },
};
const gatedEdited = logic.applyWorkflowEdit(gatedBase, {
  originalName: "gated", name: "gated", projects: ["repo"],
  steps: [
    { id: "implement", type: "agent", profile: "", prompt: "", from: [], output: null, max_fix_attempts: "", fresh_session: false },
    { id: "review", type: "agent", profile: "dev", prompt: "Review.", from: [], output: null, max_fix_attempts: "", fresh_session: false },
    { id: "coordinate", type: "agent", profile: "dev", prompt: "", from: [], output: null, max_fix_attempts: "", fresh_session: false },
    { id: "gate", type: "approval", of: ["implement", "review"], max_revisions: "" },
  ],
}).workflows.gated.steps;
assert.deepEqual(gatedEdited[0], { id: "implement", type: "agent", role: "Engineer", check: true, context: { touches: ["internal/"] } });
assert.deepEqual(gatedEdited[1].rework, gatedBase.workflows.gated.steps[1].rework);
assert.equal(gatedEdited[1].prompt, "Review.");
assert.deepEqual(gatedEdited[2].wake, { on: ["child_finished"], batch: "2m" });
assert.deepEqual(gatedEdited[3], { id: "gate", type: "approval", of: ["implement", "review"], revise: "implement", policy: "by_risk", judge: "review" });

// applyWorkflowEdit: add new workflow & error paths
const addedWf = logic.applyWorkflowEdit(wfBase, {
  isNew: true,
  name: "triage",
  projects: ["repo"],
  inputs: [],
  steps: [{ type: "agent", profile: "dev" }],
});
assert.equal("inputs" in addedWf.workflows.triage, false);
assert.equal(addedWf.workflows.triage.steps[0].id, "agent");

assert.throws(() => logic.applyWorkflowEdit(wfBase, { isNew: true, name: "fix", projects: ["repo"], steps: [] }), /already exists/);
assert.throws(() => logic.applyWorkflowEdit(wfBase, { originalName: "fix", name: "other" }), /renaming a workflow is not allowed/);
assert.throws(() => logic.applyWorkflowEdit(wfBase, { isNew: false, name: "missing" }), /renaming a workflow is not allowed/);
assert.throws(() => logic.applyWorkflowEdit(wfBase, { isNew: true, name: "  " }), /workflow name is required/);
assert.throws(() => logic.applyWorkflowEdit(wfBase, {
  isNew: true,
  name: "dup-in",
  projects: ["repo"],
  inputs: [{ name: "x", kind: "text" }, { name: "x", kind: "number" }],
  steps: [],
}), /duplicate input/);

// workflowFieldForPath
assert.deepEqual(logic.workflowFieldForPath("workflows.fix", "fix"), { section: "name" });
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.projects[0]", "fix"), { section: "projects" });
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.inputs.issue.max_bytes", "fix"), {
  section: "input", inputName: "issue", field: "max_bytes", advanced: true,
});
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.inputs.severity.enum[1]", "fix"), {
  section: "input", inputName: "severity", field: "enum",
});
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.steps[0].profile", "fix"), {
  section: "step", stepIndex: 0, field: "profile", advanced: false,
});
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.steps[0].from[0]", "fix"), {
  section: "step", stepIndex: 0, field: "from", advanced: true,
});
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.steps[0].output.fields[0].name", "fix"), {
  section: "step", stepIndex: 0, field: "output", advanced: true,
});
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.steps[0].max_fix_attempts", "fix"), {
  section: "step", stepIndex: 0, field: "max_fix_attempts", advanced: true,
});
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.steps[2].of", "fix"), {
  section: "step", stepIndex: 2, field: "of", advanced: false,
});
assert.deepEqual(logic.workflowFieldForPath("workflows.fix.steps[2].max_revisions", "fix"), {
  section: "step", stepIndex: 2, field: "max_revisions", advanced: true,
});
assert.equal(logic.workflowFieldForPath("profiles.dev.adapter", "fix"), null);
for (const [path, want] of [
  ["steps[1].paths[0].rules[2].value", { stepIndex: 1, field: "path", pathIndex: 0, advanced: false }],
  ["steps[1].else.label", { stepIndex: 1, field: "path", pathIndex: "else", advanced: false }],
  ["steps[1].unknown", { stepIndex: 1, field: "card", advanced: false }],
  ["steps[1].paths[2].steps[0].prompt", { stepIndex: 1, field: "prompt", advanced: false, inside: [[2, 0]] }],
  ["steps[1].else.steps[3]", { stepIndex: 1, field: "card", advanced: false, inside: [["else", 3]] }],
  ["steps[1].else.steps[3].paths[1].steps[4].from[0]", { stepIndex: 1, field: "from", advanced: true, inside: [["else", 3], [1, 4]] }],
  ["steps[1].paths[0].steps[2].paths[1].name", { stepIndex: 1, field: "path", pathIndex: 1, advanced: false, inside: [[0, 2]] }],
]) assert.deepEqual(logic.workflowFieldForPath("workflows.fix." + path, "fix"), { section: "step", ...want }, path);

// First run: providers, proposed team, check command and starter manifest.
const report = (rows) => ({providers: Object.entries(rows).map(([id, auth]) => ({id, installed: auth !== null, auth: auth ?? "unknown", login_command: id + " login"}))});
for (const [name, rows, states, team] of [
  ["none", {codex: null, claude: null, antigravity: null}, ["missing", "missing", "missing"], ["fake", "fake", "fake"]],
  ["one ready", {codex: null, claude: "signed_in", antigravity: null}, ["missing", "ready", "missing"], ["claude", "claude", "claude"]],
  ["two ready", {codex: "signed_in", claude: "signed_in", antigravity: null}, ["ready", "ready", "missing"], ["codex", "claude", "claude"]],
  ["signed out is not proposed", {codex: "signed_out", claude: "signed_in", antigravity: null}, ["signed_out", "ready", "missing"], ["claude", "claude", "claude"]],
  ["all signed out", {codex: "signed_out", claude: "signed_out", antigravity: null}, ["signed_out", "signed_out", "missing"], ["fake", "fake", "fake"]],
  ["checked sign-in goes first", {codex: "unknown", claude: "signed_in", antigravity: null}, ["unchecked", "ready", "missing"], ["claude", "codex", "codex"]],
  ["antigravity reviews, another coordinates", {codex: null, claude: "signed_in", antigravity: "signed_in"}, ["missing", "ready", "ready"], ["claude", "antigravity", "claude"]],
  ["antigravity alone cannot coordinate", {codex: null, claude: null, antigravity: "signed_in"}, ["missing", "missing", "ready"], ["antigravity", "antigravity", "fake"]],
]) {
  const choices = logic.providerChoices(report(rows));
  assert.deepEqual(choices.map((choice) => choice.state), states, name);
  const proposed = Object.fromEntries(logic.proposeTeam(choices).map(({role, provider}) => [role, provider]));
  assert.deepEqual([proposed.implementer, proposed.reviewer, proposed.coordinator], team, name);
  assert.equal(proposed.designer, proposed.implementer, name);
}
assert.deepEqual(logic.providerChoices(null).map((choice) => choice.state), ["missing", "missing", "missing"]);
assert.equal(logic.providerChoices(report({codex: "signed_out"}))[0].loginCommand, "codex login");
const two = logic.providerChoices(report({codex: "signed_in", claude: "signed_in"}));
const chosen = (...members) => logic.proposeTeam(two, members.map(([role, provider]) => ({role, provider}))).map(({provider}) => provider);
assert.deepEqual(chosen(["implementer", "claude"], ["reviewer"], ["coordinator"]), ["claude", "codex", "codex"]);
assert.deepEqual(chosen(["implementer"], ["reviewer", "fake"], ["coordinator"]), ["codex", "fake", "fake"], "a simulated reviewer makes it a trial");
assert.deepEqual(chosen(["implementer", "antigravity"], ["coordinator", "codex"]), ["codex", "codex"], "a tool that is gone is proposed again");
assert.deepEqual(chosen(["implementer"], ["implementer"], ["implementer"]), ["codex", "claude", "codex"], "implementers spread over the tools");
const recommended = logic.recommendedTeam();
assert.deepEqual(logic.addableRoles(recommended), ["implementer", "reviewer"]);
assert.deepEqual(logic.addableRoles([{role: "coordinator"}, {role: "implementer"}, {role: "implementer"}, {role: "implementer"}]), ["designer", "reviewer"]);
assert.deepEqual(recommended.map((_, index) => logic.canRemoveMember(recommended, index)), [false, false, true, true], "a coordinator and an implementer stay");

const goTest = ["go", "test", "./..."];
for (const [text, detected, want] of [
  ["", goTest, null],
  ["  ", null, null],
  ["go test ./...", goTest, goTest],
  ["npm  run test:unit", null, ["npm", "run", "test:unit"]],
  ["make lint && make test", null, ["sh", "-c", "make lint && make test"]],
  ["CI=1 make test", null, ["sh", "-c", "CI=1 make test"]],
  ["pytest -k 'a b'", null, ["sh", "-c", "pytest -k 'a b'"]],
]) assert.deepEqual(logic.checkArgv(text, detected), want, text);

const team = (implementer, reviewer, coordinator) => [["coordinator", coordinator], ["implementer", implementer], ["reviewer", reviewer]]
  .filter(([, provider]) => provider).map(([role, provider]) => ({role, provider}));
const starter = logic.starterManifest({root: "/work/repo", name: "repo", check: goTest, members: team("codex", "antigravity", "claude")});
assert.deepEqual(starter.projects.repo, {root: "/work/repo", max_parallel: 3, check: {argv: goTest, timeout: "10m"}});
assert.deepEqual([starter.profiles.implementer.access, starter.profiles.implementer.network], ["edit_and_run", false]);
assert.deepEqual([starter.profiles.reviewer.access, starter.profiles.reviewer.network], ["read_only", true]);
assert.equal(starter.profiles.implementer.model, undefined);
assert.deepEqual(starter.workflows.implement.steps.map((step) => step.id), ["implement", "review", "approval"]);
assert.equal(starter.workflows.implement.steps[0].check, true);
assert.equal(starter.workflows.implement.steps[0].allow_empty, undefined);
assert.deepEqual(starter.tools, [{name: "task.submit", kind: "hub", workflows: ["implement"], max_children: 3}]);
assert.equal(starter.workflows["review-pr"].starts_from, "pull_request");
assert.deepEqual([starter.profiles.coordinator.access, starter.profiles.coordinator.tools], ["read_only", ["task.submit"]]);
assert.deepEqual(Object.keys(starter.team), ["coordinator", "implementer", "reviewer"]);
assert.deepEqual(starter.workflows["big-goal"].steps.map((step) => [step.role, step.wake.max_wakes]), [["Coordinator", 12]]);
assert.equal(logic.isBigGoalWorkflow("big-goal", starter.workflows["big-goal"]), true);
assert.equal(logic.isBigGoalWorkflow("big-goal", {steps: [{role: "Engineer"}]}), false);
for (const [schema, long] of [[{}, true], [{max_bytes: 8000}, true], [{max_bytes: 256}, false]]) {
  assert.equal(logic.isLongInput(schema), long, JSON.stringify(schema));
}
for (const [value, max, room] of [["", 200, null], ["a".repeat(179), 200, null], ["a".repeat(180), 200, 20], ["ñ".repeat(100), 200, 0], ["a".repeat(205), 200, -5]]) {
  assert.equal(logic.inputRoom(value, max), room, value.length + " of " + max);
}
const unchecked = logic.starterManifest({root: "/work/repo", name: "repo", check: null, members: team("fake", "fake", "fake")});
assert.deepEqual(unchecked.projects.repo, {root: "/work/repo", max_parallel: 3});
assert.equal(unchecked.workflows.implement.steps[0].check, undefined);
assert.equal(unchecked.workflows.implement.steps[0].allow_empty, true);
assert.deepEqual(Object.keys(unchecked.workflows), ["implement", "review-pr"]);
assert.throws(() => logic.starterManifest({root: "/work/repo", name: "bad name!", members: team("fake", "fake", "fake")}), /invalid project name/);
assert.throws(() => logic.starterManifest({root: "/work/repo", name: "repo", members: team("unknown", "fake", "fake")}), /unsupported adapter/);
assert.throws(() => logic.starterManifest({root: "/work/repo", name: "repo", members: team("fake", "fake", "antigravity")}), /cannot coordinate/);
assert.throws(() => logic.starterManifest({root: "/work/repo", name: "repo", members: team("", "claude", "claude")}), /no implementer/);
const full = logic.starterManifest({root: "/work/repo", name: "repo", check: goTest, members: [...team("codex", "claude", "claude"), {role: "implementer", provider: "claude"}, {role: "designer", provider: "claude"}]});
assert.deepEqual(Object.keys(full.team), ["coordinator", "implementer", "reviewer", "implementer-2", "designer"]);
assert.deepEqual([full.team["implementer-2"].role, full.profiles["implementer-2"].adapter, full.max_slots], ["Implementer", "claude", 5]);
assert.deepEqual([Object.keys(full.workflows), full.tools[0].workflows], [["implement", "design", "review-pr", "big-goal"], ["implement", "design"]]);
assert.deepEqual(full.workflows.design.steps.map(({id, role}) => [id, role]), [["design", "Designer"], ["review", "Reviewer"], ["approval", undefined]]);
const alone = logic.starterManifest({root: "/work/repo", name: "repo", members: team("claude", "", "claude")});
assert.deepEqual(alone.workflows.implement.steps.slice(1), [{id: "approval", type: "approval", of: ["implement"], revise: "implement"}], "without a reviewer a person decides");

// authorityChangeItems
assert.deepEqual(logic.authorityChangeItems(["project/repo", "profile/fake", "workflow/fix-issue/repo", "dispatch/max_slots", "dispatch/project/repo", "weird/thing"]), [
  { key: "authority.change.project", params: { id: "repo" } },
  { key: "authority.change.profile", params: { id: "fake" } },
  { key: "authority.change.workflow", params: { workflow: "fix-issue", project: "repo" } },
  { key: "authority.change.max_slots", params: {} },
  { key: "authority.change.max_parallel", params: { id: "repo" } },
  { key: "authority.change.other", params: { value: "weird/thing" } },
]);
assert.deepEqual(logic.authorityChangeItems(["project/"]), [{ key: "authority.change.other", params: { value: "project/" } }]);
assert.deepEqual(logic.authorityChangeItems(["workflow/only-one"]), [{ key: "authority.change.other", params: { value: "workflow/only-one" } }]);
assert.deepEqual(logic.authorityChangeItems([1, null, {}, "", "project/a"]), [{ key: "authority.change.project", params: { id: "a" } }]);
assert.deepEqual(logic.authorityChangeItems(undefined), []);
assert.deepEqual(logic.authorityChangeItems(null), []);
assert.deepEqual(logic.authorityChangeItems("project/repo"), []);
assert.deepEqual(logic.authorityChangeItems({}), []);
assert.deepEqual(logic.authorityChangeItems([]), []);

const slotTasks = [
  {id: "t_1", status: "running"}, {id: "t_2", status: "awaiting_approval"},
  {id: "t_3", status: "cancelling"}, {id: "t_4", status: "running"}, {id: "t_5", status: "queued"},
];
let slots = logic.activeSlots({active_tasks: ["t_4", "t_1"], max_slots: 3}, slotTasks);
assert.deepEqual(slots.tasks.map((task) => task.id), ["t_4", "t_1"]);
assert.deepEqual([slots.used, slots.max], [2, 3]);
slots = logic.activeSlots({active_tasks: [], max_slots: 2}, slotTasks);
assert.deepEqual([slots.tasks.length, slots.used, slots.max], [0, 0, 2]);
// A holder missing from the task list still counts as used and capacity never drops below it.
slots = logic.activeSlots({active_tasks: ["t_1", "t_9"], max_slots: 1}, slotTasks);
assert.deepEqual([slots.tasks.length, slots.used, slots.max], [1, 2, 2]);
// Older daemon: derive from the task list with capacity 1.
for (const hub of [{}, {active_tasks: null, max_slots: 5}]) {
  slots = logic.activeSlots(hub, slotTasks);
  assert.deepEqual(slots.tasks.map((task) => task.id), ["t_1", "t_3", "t_4"]);
  assert.deepEqual([slots.used, slots.max], [3, 1]);
}
assert.deepEqual(logic.activeSlots(undefined, undefined), {tasks: [], used: 0, max: 1});
slots = logic.activeSlots({active_tasks: ["t_4"], max_slots: 2}, slotTasks);
assert.equal(logic.newestTask([{id: "t_2", seq: 2}, {id: "t_9", seq: 9}]).id, "t_9");
const referenced = [
  {seq: 1, workflow: "fix", inputs: {board_id: "A-1", summary: "First"}},
  {seq: 3, workflow: "fix", inputs: {board_id: " A-1 ", summary: "Again"}},
  {seq: 2, workflow: "fix", inputs: {board_id: "B-2"}},
  {seq: 4, workflow: "fix", inputs: {brief: "none"}},
  {seq: 5, workflow: "fix", inputs: {board_id: 7}},
];
assert.deepEqual(logic.usedReferences(referenced).map(({code}) => code), ["A-1", "B-2"]);
assert.match(logic.usedReferences(referenced)[0].title, /Again/);
assert.equal(logic.usedReferences(referenced, 1).length, 1);
assert.deepEqual(logic.usedReferences(undefined), []);
`
	logicPath, err := filepath.Abs(filepath.Join("frontend", "logic.js"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", scriptBody, logicPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("logic.js test failed: %v\n%s", err, out)
	}
}

func TestCockpitLogicHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	scriptBody := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const base = Date.parse("2026-12-21T12:00:00Z");
const at = (minutes) => new Date(base + minutes * 60000).toISOString();
const now = base + 60 * 60000;

assert.equal(logic.parseDurationMs("45s"), 45000);
assert.equal(logic.parseDurationMs("1h30m"), 5400000);
assert.equal(logic.parseDurationMs("500ms"), 500);
assert.equal(logic.parseDurationMs("soon"), null);
assert.equal(logic.parseDurationMs(""), null);

const workflows = {fix: {steps: [
  {id: "implement", type: "agent", check: true, profile: "dev", timeout: "20m"},
  {id: "gate", type: "approval"},
  {id: "review", type: "agent", profile: "reviewer"},
]}};
// A check:true step expands into a check step of the same profile.
assert.deepEqual(logic.expandSteps(workflows.fix.steps).map((s) => [s.id, s.profile]),
  [["implement", "dev"], ["implement.check", "dev"], ["gate", undefined], ["review", "reviewer"]]);
const t1 = {id: "t_1", workflow: "fix", project: "repo", status: "running", step: 3, inputs: {summary: "Fix it"}, steps: [{step: 0, profile: "dev"}]};
assert.equal(logic.profileAt(t1, 0, workflows), "dev");
assert.equal(logic.profileAt({...t1, steps: [{step: 0, profile: "recorded"}]}, 0, workflows), "recorded"); // the recorded step wins
assert.equal(logic.profileAt(t1, 2, workflows), "dev"); // approval inherits the previous agent
assert.equal(logic.profileAt(t1, 3, workflows), "reviewer");
assert.equal(logic.profileAt({workflow: "gone", step: 0}, 0, workflows), null);
assert.equal(logic.stepBudgetMs(t1, 0, workflows), 20 * 60000);
assert.equal(logic.stepBudgetMs(t1, 1, workflows), 10 * 60000);
assert.equal(logic.stepBudgetMs(t1, 2, workflows), null);
assert.equal(logic.stepBudgetMs(t1, 3, workflows), 30 * 60000);

// Timeline: run, step done, check, approval wait, approval, review still running.
const ev = (seq, minutes, kind, step) => ({seq, at: at(minutes), kind, step});
const events = [
  ev(1, 0, "running", 0), ev(2, 10, "step_completed", 0), ev(3, 12, "step_completed", 1),
  ev(4, 12, "awaiting_approval", 2), ev(5, 20, "approval_approved", 2), ev(6, 20, "running", 3),
];
const seg = logic.timelineSegments(t1, events, workflows, now);
assert.deepEqual(seg.bars.map((b) => [b.step, b.outcome, (b.end - b.start) / 60000, b.ongoing]), [
  [0, "done", 10, false], [1, "done", 2, false], [2, "waiting", 8, false], [3, "running", 40, true],
]);
assert.deepEqual(seg.marks.map((m) => [m.kind, m.step]), [["approval", 2], ["handoff", 3]]);

// A quota pause splits the interrupted work into a running bar and a paused bar; a failed check then a repair shows both.
const t2 = {id: "t_2", workflow: "fix", status: "paused", step: 0, inputs: {}};
const paused = logic.timelineSegments(t2, [ev(1, 0, "running", 0), ev(2, 5, "paused", 0)], workflows, now);
assert.deepEqual(paused.bars.map((b) => [b.outcome, (b.end - b.start) / 60000, b.ongoing]), [["running", 5, false], ["paused", 55, true]]);
assert.deepEqual(paused.marks.map((m) => m.kind), ["quota"]);
// A pause in the middle of a step paints running, paused, running, then done; the wait between ready and running is not painted.
const tp = {id: "t_p", workflow: "fix", status: "succeeded", step: 4, inputs: {}};
const pausedFlow = logic.timelineSegments(tp, [
  ev(1, -300, "running", 0), ev(2, -290, "paused", 0), ev(3, -10, "ready", 0), ev(4, -9, "running", 0), ev(5, -5, "step_completed", 0),
  ev(6, -5, "running", 1), ev(7, -4, "waiting", 1), ev(8, -3, "ready", 1), ev(9, -3, "running", 1), ev(10, -1, "step_completed", 1),
], workflows, now);
assert.deepEqual(pausedFlow.bars.map((b) => [b.step, b.outcome, (b.end - b.start) / 60000]), [
  [0, "running", 10], [0, "paused", 280], [0, "done", 4], [1, "running", 1], [1, "done", 2],
]);
// A repeated pause keeps its start; a pause during an approval wait keeps the waiting bar; a pause with no known start paints nothing.
const rep = logic.timelineSegments(tp, [ev(1, -300, "paused", 0), {...ev(2, -200, "paused", 0), data: {reason: "login_required"}}, ev(3, -10, "ready", 0)], workflows, now);
assert.deepEqual(rep.bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["paused", 290]]);
const waitPause = logic.timelineSegments(tp, [ev(1, -60, "awaiting_approval", 2), ev(2, -30, "paused", 2), ev(3, -10, "ready", 2)], workflows, now);
assert.deepEqual(waitPause.bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["waiting", 30], ["paused", 20]]);
assert.deepEqual(logic.timelineSegments(tp, [{seq: 1, at: "0001-01-01T00:00:00Z", kind: "paused", step: 0}, ev(2, -10, "ready", 0)], workflows, now).bars, []);
// A pause during a repair keeps the repair bar, and the work resumed after it is kept too.
const repairPause = logic.timelineSegments(tp, [ev(1, -60, "fix_attempt_started", 0), ev(2, -50, "paused", 0), ev(3, -20, "ready", 0), ev(4, -19, "running", 0), ev(5, -10, "fix_attempt_completed", 0)], workflows, now);
assert.deepEqual(repairPause.bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["repair", 10], ["paused", 30], ["running", 9]]);
// A quota pause reported after an operator pause already open still gets its marker.
const lateQuota = logic.timelineSegments(tp, [{...ev(1, -300, "paused", 0), data: {reason: "login_required"}}, {...ev(2, -200, "paused", 0), data: {reason: "provider_limit"}}], workflows, now);
assert.deepEqual(lateQuota.marks.map((m) => [m.kind, m.time]), [["quota", Date.parse(at(-200))]]);
// A pause that is still open after a running segment ends at now, ongoing.
const stillPaused = logic.timelineSegments({...tp, status: "paused"}, [ev(1, -20, "running", 0), ev(2, -10, "paused", 0)], workflows, now);
assert.deepEqual(stillPaused.bars.map((b) => [b.outcome, (b.end - b.start) / 60000, b.ongoing]), [["running", 10, false], ["paused", 70, true]]);
// A ready gap with no running event is not painted into the done bar.
assert.deepEqual(logic.timelineSegments(tp, [ev(1, -10, "ready", 0), ev(2, -5, "step_completed", 0)], workflows, now).bars, []);
// After running then paused then ready, a step_completed with no running event paints no done bar over the gap.
const gap = [ev(1, -300, "running", 0), ev(2, -290, "paused", 0), ev(3, -10, "ready", 0), ev(4, -5, "step_completed", 0)];
assert.deepEqual(logic.timelineSegments(tp, gap, workflows, now).bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["running", 10], ["paused", 280]]);
// With a recorded duration the fallback start is clamped to the end of the last bar, so bars never overlap.
const gapLong = {...tp, steps: [{step: 0, duration_ms: 600 * 60000}]};
assert.deepEqual(logic.timelineSegments(gapLong, gap, workflows, now).bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["running", 10], ["paused", 280], ["done", 5]]);
const gapShort = {...tp, steps: [{step: 0, duration_ms: 3 * 60000}]};
assert.deepEqual(logic.timelineSegments(gapShort, gap, workflows, now).bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["running", 10], ["paused", 280], ["done", 3]]);
// A repeated quota pause keeps one marker.
assert.deepEqual(logic.timelineSegments(tp, [ev(1, -300, "paused", 0), ev(2, -200, "paused", 0), ev(3, -10, "ready", 0)], workflows, now).marks.map((m) => m.kind), ["quota"]);
// A task that fails or is cancelled while paused keeps the pause painted as paused.
for (const kind of ["failed", "cancelled", "interrupted"]) {
  assert.deepEqual(logic.timelineSegments(tp, [ev(1, -30, "running", 0), ev(2, -20, "paused", 0), ev(3, -5, kind, 0)], workflows, now).bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["running", 10], ["paused", 15]]);
}
// A pause that crosses the window edge is split and clipped on its own bar only.
const edge = logic.buildTimeline({tasks: [tp], workflows, nowMs: now, windowMs: 3600000, eventsByTask: new Map([["t_p", [ev(1, -300, "running", 0), ev(2, -290, "paused", 0), ev(3, 30, "ready", 0), ev(4, 31, "running", 0), ev(5, 55, "step_completed", 0)]]])});
assert.deepEqual(edge.lanes.flatMap((l) => l.bars).map((b) => [b.outcome, (b.end - b.start) / 60000, Boolean(b.clipped)]), [["paused", 30, true], ["done", 24, false]]);
const t3 = {id: "t_3", workflow: "fix", status: "succeeded", step: 4, inputs: {}};
const repaired = logic.timelineSegments(t3, [
  ev(1, 0, "running", 0), ev(2, 5, "check_failed", 1), ev(3, 5, "fix_attempt_started", 0), ev(4, 9, "fix_attempt_completed", 0), ev(5, 10, "succeeded", 4),
], workflows, now);
assert.deepEqual(repaired.bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["failed", 5], ["repair", 4]]);
// Events that never arrived (older than the feed) produce nothing; failed tasks end red.
assert.deepEqual(logic.timelineSegments(t3, [], workflows, now), {bars: [], marks: []});
const dead = logic.timelineSegments({id: "t_4", workflow: "fix", status: "failed", step: 0, inputs: {}}, [ev(1, 0, "running", 0), ev(2, 3, "failed", 0)], workflows, now);
assert.deepEqual(dead.bars.map((b) => [b.outcome, b.ongoing]), [["failed", false]]);

// buildTimeline: lanes per profile, coordinator order, clipped to the window.
const map = new Map([["t_1", events], ["t_2", [ev(1, -300, "running", 0), ev(2, -290, "step_completed", 0)]]]);
const tl = logic.buildTimeline({tasks: [t1, {...t2, status: "succeeded"}], eventsByTask: map, workflows, nowMs: now, windowMs: 2 * 3600000, order: ["reviewer"]});
assert.deepEqual(tl.lanes.map((l) => l.profile), ["reviewer", "dev"]);
assert.equal(tl.lanes[1].bars.length, 3); // the old t_2 bar fell outside the 2 h window
assert.ok(tl.lanes[0].bars[0].start >= tl.start);
assert.equal(logic.timelineTicks(0, 100, 4).length, 5);
assert.deepEqual(logic.timelineTicks(5, 5), []);

// Lanes are members: the usage row, then the member_assigned event, then the running member; an approval step inherits.
const roster = [{name: "dev-a", profile: "dev", running: []}, {name: "dev-b", profile: "dev", running: []}, {name: "rev", profile: "reviewer", running: []}];
const t9 = {id: "t_9", workflow: "fix", status: "succeeded", step: 4, inputs: {}, steps: [{step: 0, member: "dev-a", profile: "dev", duration_ms: 600000}]};
const t10 = {id: "t_10", workflow: "fix", status: "succeeded", step: 4, inputs: {}};
const assigned = (seq, step, member) => ({seq, at: at(-50), kind: "member_assigned", step, data: {member}});
const flow = (id, from) => [ev(1, from, "running", 0), ev(2, from + 5, "step_completed", 0), ev(3, from + 6, "step_completed", 1), ev(4, from + 6, "awaiting_approval", 2), ev(5, from + 8, "approval_approved", 2), ev(6, from + 8, "running", 3), ev(7, from + 12, "step_completed", 3), ev(8, from + 12, "succeeded", 4)];
const memberLanes = logic.buildTimeline({
  tasks: [t9, t10], workflows, members: roster, nowMs: now, windowMs: 3 * 3600000,
  eventsByTask: new Map([["t_9", flow("t_9", -60)], ["t_10", [assigned(0, 0, "dev-b"), ...flow("t_10", -40)]]]),
});
assert.deepEqual(memberLanes.lanes.map((l) => [l.member, l.profile]), [["dev-a", "dev"], ["dev-b", "dev"], ["rev", "reviewer"]]);
assert.deepEqual(memberLanes.lanes.map((l) => l.bars.map((b) => [b.taskId, b.step])), [[["t_9", 0], ["t_9", 1], ["t_9", 2]], [["t_10", 0], ["t_10", 1], ["t_10", 2]], [["t_9", 3], ["t_10", 3]]]);
assert.equal(logic.memberAt(t9, 2, [], workflows, roster), "dev-a"); // the approval step inherits the agent step's member
assert.equal(logic.memberAt(t10, 3, [], workflows, roster), "rev"); // the only member on the profile
assert.equal(logic.memberAt(t10, 0, [], workflows, roster), null); // two members share dev: nothing names one
assert.equal(logic.memberAt({...t10, status: "running", step: 0}, 0, [], workflows, [{...roster[1], running: ["t_10"]}]), "dev-b");
// With no member to name, the lane keeps the profile; with neither it is unassigned.
const byProfile = logic.buildTimeline({tasks: [t10], workflows, members: [], nowMs: now, windowMs: 3 * 3600000, eventsByTask: new Map([["t_10", flow("t_10", -40)]])});
assert.deepEqual(byProfile.lanes.map((l) => [l.member, l.profile]), [[null, "dev"], [null, "reviewer"]]);
assert.deepEqual(logic.buildTimeline({tasks: [t10], workflows: {}, members: [], nowMs: now, windowMs: 3600000, eventsByTask: new Map([["t_10", [ev(1, 50, "running", 0), ev(2, 59, "step_completed", 0)]]])}).lanes.map((l) => [l.member, l.profile]), [[null, null]]);

// A bar starts at its real start. An event with no real time (the daemon's zero time) is ignored, a step whose
// start was never seen takes it from its recorded duration, and with neither it draws no bar.
const zero = {seq: 1, at: "0001-01-01T00:00:00Z", kind: "running", step: 0};
const unknownStart = [zero, ev(2, -5, "step_completed", 0), ev(3, -2, "step_completed", 1), ev(4, -2, "succeeded", 4)];
assert.deepEqual(logic.timelineSegments(t10, unknownStart, workflows, now).bars.map((b) => [b.step, (b.end - b.start) / 60000]), [[1, 3]]);
assert.deepEqual(logic.timelineSegments(t9, unknownStart, workflows, now).bars.map((b) => [b.step, (b.end - b.start) / 60000]), [[0, 10], [1, 3]]);
assert.equal(logic.timelineSegments(t10, [ev(1, -5, "step_completed", 0)], workflows, now).bars.length, 0);
assert.deepEqual(logic.timelineSegments(t9, [ev(1, -5, "step_completed", 0)], workflows, now).bars.map((b) => [b.outcome, (b.end - b.start) / 60000]), [["done", 10]]);
// A bar that began before the window is cut at its left edge and says so.
const wide = logic.buildTimeline({tasks: [t10], workflows, members: [], nowMs: now, windowMs: 3600000, eventsByTask: new Map([["t_10", [ev(1, -30, "running", 0), ev(2, 30, "step_completed", 0)]]])});
assert.deepEqual(wide.lanes[0].bars.map((b) => [b.start === wide.start, b.clipped, (b.end - b.start) / 60000]), [[true, true, 30]]);

// Usage windows: today is the UTC day, fresh excludes cached, unknown cost stays unknown.
const report = {totals: [
  {day: "2026-12-21", attempts: 2, unknown_cost_attempts: 0, tokens_in: 1000, tokens_cached: 400, tokens_out: 100, cost_micro_usd: 2500000},
  {day: "2026-12-20", attempts: 1, unknown_cost_attempts: 1, tokens_in: 500, tokens_cached: 0, tokens_out: 50, cost_micro_usd: 0},
]};
const usage = logic.usageWindows(report, now);
assert.deepEqual([usage.today.fresh, usage.today.cached, usage.today.out, usage.today.cost, usage.today.costKnown], [600, 400, 100, 2500000, true]);
assert.deepEqual([usage.week.fresh, usage.week.out, usage.week.attempts], [1100, 150, 3]);
assert.equal(logic.usageWindows({totals: [{day: "2026-12-21", attempts: 1, unknown_cost_attempts: 1, tokens_in: 5, tokens_out: 1}]}, now).today.costKnown, false);
assert.equal(logic.usageWindows(null, now).available, false);

// Lanes and KPIs.
const eventsByTask = new Map([["t_1", events], ["t_5", [ev(1, 40, "awaiting_approval", 2)]]]);
const t5 = {id: "t_5", workflow: "fix", status: "awaiting_approval", step: 2, inputs: {}};
const t6 = {id: "t_6", workflow: "fix", status: "failed", step: 0, inputs: {}};
const t7 = {id: "t_7", workflow: "fix", status: "queued", step: 0, inputs: {}};
const tasks = [{...t1, step: 0}, t5, t6, t7];
const lanes = logic.cockpitLanes({tasks, eventsByTask, workflows, nowMs: now});
assert.equal(lanes.length, 1);
assert.deepEqual([lanes[0].taskId, lanes[0].profile, lanes[0].stepId, lanes[0].stepNumber, lanes[0].stepTotal], ["t_1", "dev", "implement", 1, 3]); // the check counts inside its agent step
assert.equal(lanes[0].elapsedMs, 40 * 60000);
assert.equal(lanes[0].overBudget, true); // 40 min against a 20 min budget
const members = [{name: "dev-a", profile: "dev", adapter: "codex", role: "implementer"}, {name: "rev", profile: "reviewer", adapter: "claude", role: "reviewer"}, {name: "idle", profile: "other", adapter: "codex"}];
const approvals = [{id: "a1", task_id: "t_5", state: "pending"}, {id: "a0", task_id: "t_9", state: "approved"}];
const kpis = logic.cockpitKpis({tasks, approvals, members, workflows, usage: report, eventsByTask, nowMs: now});
assert.deepEqual(kpis.tasks, {running: 1, queued: 1, awaiting: 1, paused: 0, failures: 1});
// Both t_1 and t_5 belong to the dev profile; working outranks waiting.
assert.deepEqual(kpis.agents.counts, {working: 1, idle: 2, waiting: 0, paused: 0});
assert.deepEqual(logic.memberStates({members, tasks: [t5, {...t7, status: "paused", step: 3}], workflows}).counts, {working: 0, idle: 1, waiting: 1, paused: 1});
assert.equal(kpis.approvals.waiting, 1);
assert.equal(kpis.approvals.oldestMs, 20 * 60000);
const noRoster = logic.cockpitKpis({tasks, approvals, members: null, workflows, usage: null, eventsByTask, nowMs: now});
assert.equal(noRoster.agents.rosterKnown, false);
assert.equal(noRoster.tokens.available, false);
assert.equal(logic.cockpitKpis({tasks: [], approvals: [], members, workflows, eventsByTask, nowMs: now}).approvals.oldestMs, null);

// Attribution from the team's running and queued lists (a real daemon payload).
const teamPayload = {members: [
  {name: "frontend", role: "implementer", profile: "claude-dev", adapter: "claude", running: [], queued: []},
  {name: "implementer-claude", role: "implementer", profile: "claude-dev", adapter: "claude", max_parallel: 3, running: ["t_0003", "t_0004", "t_0005"], queued: ["t_0006", "t_0007"]},
  {name: "reviewer-codex", role: "reviewer", profile: "codex-review", adapter: "codex", running: [], queued: []},
]};
const live = ["t_0003", "t_0004", "t_0005"].map((id, i) => ({id, seq: i + 1, workflow: "unknown", status: "running", step: 0, inputs: {}}));
const attributed = logic.cockpitLanes({tasks: live, eventsByTask: new Map(), workflows: {}, members: teamPayload.members, nowMs: now});
assert.deepEqual(attributed.map((lane) => [lane.taskId, lane.member, lane.profile]), live.map((task) => [task.id, "implementer-claude", "claude-dev"]));
const unattributed = logic.cockpitLanes({tasks: live, eventsByTask: new Map(), workflows: {}, members: [], nowMs: now});
assert.deepEqual(unattributed.map((lane) => [lane.member, lane.profile]), [[null, null], [null, null], [null, null]]);
// Only implementer-claude works; frontend shares its profile but is free.
assert.deepEqual(logic.cockpitKpis({tasks: live, approvals: [], members: teamPayload.members, workflows: {}, usage: null, eventsByTask: new Map(), nowMs: now}).agents.counts, {working: 1, idle: 2, waiting: 0, paused: 0});
assert.deepEqual(logic.memberStates({members: teamPayload.members, tasks: [], workflows: {}}).counts, {working: 1, idle: 2, waiting: 0, paused: 0});
const lanesTimeline = logic.buildTimeline({tasks: live, eventsByTask: new Map(live.map((task) => [task.id, [ev(1, 5, "running", 0)]])), workflows: {}, members: teamPayload.members, nowMs: now, windowMs: 3600000});
assert.deepEqual(lanesTimeline.lanes.map((lane) => [lane.member, lane.profile]), [["implementer-claude", "claude-dev"]]);

// Providers and alerts.
const gaugeReport = {providers: [
  {id: "codex", installed: true, auth: "signed_in", quota: {state: "available"}},
  {id: "claude", installed: true, auth: "signed_in", quota: {state: "exhausted", renews_at: new Date(now + 125 * 60000).toISOString()}},
  {id: "agy", installed: false, auth: "", quota: {state: "available"}},
  {id: "gem", installed: true, auth: "signed_out", quota: {state: "available"}},
  {id: "odd", installed: true, auth: "unknown", quota: {state: "available"}},
  {id: "fake", installed: true, auth: "signed_in", quota: {state: "available"}},
]};
// The fake test adapter and any provider no member and no profile uses stay out; a profile alone counts.
const gauges = logic.providerGauges({members, profiles: {a: {adapter: "agy"}, b: {adapter: "gem"}, c: {adapter: "odd"}}, nowMs: now, report: gaugeReport});
assert.deepEqual(logic.providerGauges({members, nowMs: now, report: gaugeReport}).map((g) => g.id), ["codex", "claude"]);
assert.deepEqual(logic.providerGauges({members: null, nowMs: now, report: gaugeReport}).map((g) => g.id), ["codex", "claude", "agy", "gem", "odd", "fake"]);
assert.deepEqual(logic.providerGauges({members: [], profiles: {a: {adapter: "fake"}}, nowMs: now, report: gaugeReport}).map((g) => g.id), ["fake"]);
// A provider with no recorded quota pause is signed in, never "available".
assert.deepEqual(gauges.map((g) => [g.id, g.state]), [["codex", "signed_in"], ["claude", "exhausted"], ["agy", "missing"], ["gem", "signed_out"], ["odd", "unknown"]]);
// Green works, amber needs a sign-in, red cannot work now. Trouble with a provider that nobody uses has no colour.
const everyone = gaugeReport.providers.map((provider) => ({name: "m-" + provider.id, adapter: provider.id}));
assert.deepEqual(logic.providerGauges({members: everyone, nowMs: now, report: gaugeReport}).map((g) => [g.id, g.tone]),
  [["codex", "green"], ["claude", "red"], ["agy", "red"], ["gem", "amber"], ["odd", "neutral"], ["fake", "green"]]);
assert.deepEqual(gauges.map((g) => [g.id, g.tone]), [["codex", "green"], ["claude", "red"], ["agy", "neutral"], ["gem", "neutral"], ["odd", "neutral"]]);
assert.deepEqual(gauges[0].members, ["dev-a", "idle"]);
assert.deepEqual(gauges[1].countdown, {key: "task.countdown.hm", params: {hours: 2, minutes: 5}});
assert.equal(gauges[0].countdown, null);
const inbox = {items: [
  {kind: "approval", task_id: "t_5", status: "awaiting_approval", next_actions: ["goworker approve t_5", "goworker request-changes t_5 --feedback -", "goworker reject t_5 --reason \"...\""]},
  {kind: "failure", task_id: "t_6", status: "failed", reason: "check failed\nsecond line", next_actions: ["goworker handle t_6 --note \"...\"", "goworker resubmit t_6"]},
  {kind: "failure", task_id: "t_8", status: "interrupted", summary: "Gone task", next_actions: []},
  {kind: "paused", task_id: "t_7", status: "paused", reason: "provider_limit", next_actions: ["goworker resubmit t_7 --cancel"]},
  {kind: "paused", task_id: "t_11", status: "paused", reason: "config_changed", next_actions: ["goworker repin t_11", "goworker cancel t_11"]},
  {kind: "coordinator", task_id: "t_9", status: "waiting", summary: "Plan", next_actions: []},
]};
const alerts = logic.cockpitAlerts({inbox, tasks, gauges, lanes});
assert.deepEqual(alerts.map((a) => a.kind), ["approval", "failed", "interrupted", "quota", "config_changed", "coordinator", "provider", "stuck"]);
assert.equal(alerts[4].reason, "");
assert.deepEqual(alerts[4].actions.map((a) => [a.kind, a.labelKey]), [["repin", "task.repin"], ["cancel", "task.cancel"]]);
assert.deepEqual(alerts[3].actions.map((a) => [a.kind, a.verb]), [["copy", "resubmit"]]); // it cancels first
assert.equal(alerts[0].taskId, "t_5");
assert.deepEqual(alerts[0].actions.map((a) => [a.kind, a.mode, a.labelKey]), [
  ["decide", "approve", "approvals.approve"], ["decide", "changes", "approvals.request_changes"], ["decide", "reject", "approvals.reject"],
]);
assert.deepEqual(alerts[1].actions.map((a) => [a.kind, a.verb, a.labelKey]), [["handle", "handle", "task.handle"], ["retry", "resubmit", "task.retry"]]);
// Only a task that ended without success, or whose delivery failed, and that nobody handled can be marked handled.
for (const [task, want] of [
  [{status: "failed"}, true], [{status: "interrupted"}, true], [{status: "cancelled"}, true],
  [{status: "failed", handled: true}, false], [{status: "failed", superseded: true}, false],
  [{status: "succeeded"}, false], [{status: "running"}, false], [{status: "rejected"}, false],
  [{status: "succeeded", integration: {state: "failed"}}, true], [{status: "succeeded", integration: {state: "delivered"}}, false],
  [undefined, false],
]) assert.equal(logic.canHandle(task), want, JSON.stringify(task));
for (const [task, want] of [
  [{status: "failed"}, true], [{status: "rejected"}, true], [{status: "cancelled", handled: true}, true],
  [{status: "failed", superseded: true}, false], [{status: "interrupted"}, false], [{status: "succeeded"}, false], [undefined, false],
]) assert.equal(logic.canRetry(task), want, JSON.stringify(task));
const providerList = {providers: [{id: "claude", login_command: "claude auth login"}, {id: "fake", login_command: null}]};
assert.equal(logic.loginCommand([{provider: "fake"}, {provider: "claude"}], providerList), "claude auth login");
for (const [steps, report] of [[undefined, providerList], [[], providerList], [[{provider: "fake"}], providerList], [[{provider: "claude"}], null]]) {
  assert.equal(logic.loginCommand(steps, report), "");
}
const quotaPause = {kind: "paused", task_id: "t_1", reason: "provider_limit", next_actions: ["goworker resubmit t_1 --cancel"]};
assert.deepEqual(logic.cockpitAlerts({inbox: {items: [quotaPause, {...quotaPause, resume_at: "2026-12-23T06:00:00Z"}]}}).map((a) => a.actions.length), [1, 0]);
// The limits count bytes of the trimmed text, so accents and emoji weigh more than one.
assert.deepEqual(logic.boundedText("  hola  ", 10), {value: "hola", bytes: 4, max: 10, over: false});
assert.deepEqual(logic.boundedText("ñ".repeat(3), 5), {value: "ñññ", bytes: 6, max: 5, over: true});
assert.equal(logic.boundedText("x".repeat(500), 500).over, false);
assert.equal(logic.boundedText("x".repeat(501), 500).over, true);
assert.deepEqual(logic.boundedText(undefined, 5), {value: "", bytes: 0, max: 5, over: false});
// What the desktop cannot do stays a command to copy; status is the Open button; a login pause resumes the hub.
const actionKinds = (item) => logic.alertActions(item).map((a) => [a.kind, a.verb]);
assert.deepEqual(actionKinds({kind: "paused", task_id: "t_1", next_actions: ["goworker resume"]}), [["resume", "resume"]]);
assert.deepEqual(actionKinds({kind: "coordinator", task_id: "t_1", next_actions: ["goworker status t_1", "goworker cancel t_1 --tree"]}), [["copy", "cancel"]]);
assert.deepEqual(actionKinds({kind: "failure", task_id: "t_1", next_actions: ["goworker recover show t_1"]}), []); // the banner recovers it
assert.deepEqual(actionKinds({kind: "failure", task_id: "t_1", next_actions: ["goworker approve t_1"]}), [["copy", "approve"]]);
assert.equal(alerts[1].reason, "check failed\nsecond line");
assert.equal(alerts[2].params.title, "Gone task");
assert.deepEqual(logic.cockpitAlerts({inbox: {items: []}, tasks: [], gauges: [], lanes: []}), []);
assert.deepEqual(logic.cockpitAlerts({tasks: [], gauges: [], lanes: []}), []);
// A handled or resubmitted failure is not an open failure.
const handledTasks = [{...t7, status: "failed", handled: true}, {...t7, id: "t_10", status: "failed", superseded: true}];
assert.equal(logic.cockpitKpis({tasks: handledTasks, approvals: [], members, workflows, eventsByTask, nowMs: now}).tasks.failures, 0);
assert.equal(logic.cockpitKpis({tasks: [{...t7, status: "failed", handled: false}], approvals: [], members, workflows, eventsByTask, nowMs: now}).tasks.failures, 1);
`
	logicPath, err := filepath.Abs(filepath.Join("frontend", "logic.js"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", scriptBody, logicPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cockpit logic test failed: %v\n%s", err, out)
	}
}

func TestLoadOlderButtonIsWiredAndBilingual(t *testing.T) {
	app := readFrontendApp(t)
	for _, want := range []string{"void loadOlderTasks()", "./tasks?before=", "withOlderTasks"} {
		if !strings.Contains(app, want) {
			t.Errorf("the frontend does not wire %q", want)
		}
	}
	for lang, c := range catalogs(t) {
		if c["group.load_older"] == "" {
			t.Errorf("%s has no group.load_older", lang)
		}
	}
}

func TestCockpitIsWiredAndBilingual(t *testing.T) {
	html := readFrontend(t, "index.html")
	for _, id := range []string{"cockpit", "cockpit-alert-list", "cockpit-kpis", "cockpit-providers", "cockpit-lanes", "cockpit-window", "cockpit-timeline", "cockpit-legend"} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("index.html has no #%s", id)
		}
	}
	if !strings.Contains(html, "app/views/cockpit.js") {
		t.Error("index.html does not load the cockpit view")
	}
	c := catalogs(t)
	// Every cockpit string the view builds from a variable key must exist in both languages.
	for _, key := range []string{
		"cockpit.alert.approval", "cockpit.alert.failed", "cockpit.alert.interrupted", "cockpit.alert.provider", "cockpit.alert.stuck",
		"cockpit.kpi.agents_working", "cockpit.kpi.tasks_running", "cockpit.kpi.tokens_label",
		"cockpit.providers.signed_in", "cockpit.providers.signed_out", "cockpit.providers.unknown", "cockpit.providers.exhausted", "cockpit.providers.missing",
		"cockpit.alert.quota", "cockpit.alert.coordinator", "cockpit.alert.copy_title", "cockpit.alert.copied", "team.card.tokens_value",
		"cockpit.outcome.running", "cockpit.outcome.done", "cockpit.outcome.repair", "cockpit.outcome.paused",
		"cockpit.outcome.waiting", "cockpit.outcome.failed", "cockpit.outcome.cancelled",
		"cockpit.mark.handoff", "cockpit.mark.approval", "cockpit.mark.quota",
		"cockpit.alert.review", "cockpit.kpi.tokens_open",
	} {
		for _, lang := range []string{"en", "es"} {
			if c[lang][key] == "" {
				t.Errorf("%s catalog lacks %q", lang, key)
			}
		}
	}
	view := readFrontend(t, "app/views/cockpit.js")
	for _, key := range regexp.MustCompile(`"(cockpit\.[a-z_.]+)"`).FindAllStringSubmatch(view, -1) {
		for _, lang := range []string{"en", "es"} {
			// A plural key is stored as .one and .other.
			if c[lang][key[1]] == "" && c[lang][key[1]+".one"] == "" {
				t.Errorf("cockpit.js names %q, which is missing from the %s catalog", key[1], lang)
			}
		}
	}
}

func TestHomeFailureCopyAndCatalogUsage(t *testing.T) {
	c := catalogs(t)
	wantCopy := map[string][2]string{
		"summary.failed.one":        {"{count} failed", "{count} fallida"},
		"summary.failed.other":      {"{count} failed", "{count} fallidas"},
		"summary.interrupted.one":   {"{count} interrupted", "{count} interrumpida"},
		"summary.interrupted.other": {"{count} interrupted", "{count} interrumpidas"},
	}
	for key, pair := range wantCopy {
		if got := c["en"][key]; got != pair[0] {
			t.Errorf("en %s = %q, want %q", key, got, pair[0])
		}
		if got := c["es"][key]; got != pair[1] {
			t.Errorf("es %s = %q, want %q", key, got, pair[1])
		}
	}

	appJS := readFrontendApp(t)
	sources := readFrontend(t, "index.html") + "\n" + readFrontend(t, "logic.js") + "\n" + appJS
	dyn := regexp.MustCompile("\\b(?:t|has|say)\\(\\s*`([^`$]+)\\$\\{")
	var prefixes []string
	for _, m := range dyn.FindAllStringSubmatch(sources, -1) {
		prefixes = append(prefixes, m[1])
	}
	for _, key := range keys(c["en"]) {
		if strings.Contains(sources, `"`+key+`"`) {
			continue
		}
		base := strings.TrimSuffix(strings.TrimSuffix(key, ".one"), ".other")
		if base != key && strings.Contains(sources, `"`+base+`"`) {
			continue
		}
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(key, p) }) {
			continue
		}
		t.Errorf("unused catalog key %q", key)
	}
}

var (
	catalogEntry  = regexp.MustCompile(`^\s+"([A-Za-z0-9_.]+)":\s+"((?:[^"\\]|\\.)*)",?\s*$`)
	placeholder   = regexp.MustCompile(`\{(\w+)\}`)
	literalCall   = regexp.MustCompile("\\bt\\(\\s*[\"`]([^\"`$]+)[\"`]")
	pluralCall    = regexp.MustCompile(`\btn\(\s*"([^"]+)"`)
	dynamicCall   = regexp.MustCompile("\\bt\\(\\s*`([^`$]*)\\$\\{")
	htmlKeyAttr   = regexp.MustCompile(`data-i18n(?:-[a-z-]+)?="([^"]+)"`)
	staticAttr    = regexp.MustCompile(`\s(?:aria-label|placeholder|title|alt)="`)
	bareLocaleUse = regexp.MustCompile(`toLocale\w*String\(\s*\)`)
)

func readFrontend(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("frontend/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// catalogs returns language -> key -> text parsed from the one-entry-per-line catalog.
func catalogs(t *testing.T) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	current := ""
	for _, line := range strings.Split(readFrontend(t, "i18n.js"), "\n") {
		switch strings.TrimRight(line, " ") {
		case "  en: {":
			current = "en"
		case "  es: {":
			current = "es"
		case "  },", "  }":
			current = ""
		}
		if current == "" {
			continue
		}
		if out[current] == nil {
			out[current] = map[string]string{}
		}
		if m := catalogEntry.FindStringSubmatch(line); m != nil {
			if _, dup := out[current][m[1]]; dup {
				t.Errorf("%s: duplicate key %q", current, m[1])
			}
			out[current][m[1]] = m[2]
		}
	}
	return out
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestWaitingCoordinatorIsCancellableAndExplained(t *testing.T) {
	state := readFrontend(t, "app/state.js")
	cancellable := regexp.MustCompile(`const cancellableStatuses = new Set\(\[([^\]]*)\]\)`).FindStringSubmatch(state)
	if len(cancellable) < 2 || !strings.Contains(cancellable[1], `"waiting"`) {
		t.Fatalf("waiting is not cancellable: %v", cancellable)
	}
	if !strings.Contains(state, `  waiting: "blue",`) {
		t.Error("waiting has no status tone")
	}
	c := catalogs(t)
	for _, key := range []string{"status.waiting", "team.activity.coordinating", "task.reason_code.coordinator_budget_spent", "task.reason_code.coordinator_wake_due"} {
		if c["en"][key] == "" || c["es"][key] == "" || c["en"][key] == c["es"][key] {
			t.Errorf("%s: en %q, es %q", key, c["en"][key], c["es"][key])
		}
	}
}

// A status whose event does not reload the snapshot leaves the old status on screen.
func TestEveryStatusChangeReloadsTheSnapshot(t *testing.T) {
	kinds := regexp.MustCompile(`const stateKinds = new Set\(\[([^\]]*)\]\)`).FindStringSubmatch(readFrontend(t, "app/state.js"))
	if len(kinds) < 2 {
		t.Fatal("stateKinds not found")
	}
	for _, kind := range []string{
		"queued", "running", "cancelling", "awaiting_approval", "ready", "paused", "waiting",
		"succeeded", "failed", "cancelled", "interrupted", "approval_rejected",
	} {
		if !strings.Contains(kinds[1], `"`+kind+`"`) {
			t.Errorf("%s does not reload the snapshot", kind)
		}
	}
}

func TestCatalogsDefineSameKeys(t *testing.T) {
	c := catalogs(t)
	if len(c["en"]) < 100 || len(c["es"]) < 100 {
		t.Fatalf("catalog parse found en=%d es=%d keys", len(c["en"]), len(c["es"]))
	}
	for key, text := range c["en"] {
		other, ok := c["es"][key]
		if !ok {
			t.Errorf("key %q is missing in es", key)
			continue
		}
		if text == "" || other == "" {
			t.Errorf("key %q has an empty text", key)
		}
		if got, want := placeholders(other), placeholders(text); !slices.Equal(got, want) {
			t.Errorf("key %q placeholders: es %v, en %v", key, got, want)
		}
	}
	for key := range c["es"] {
		if _, ok := c["en"][key]; !ok {
			t.Errorf("key %q is missing in en", key)
		}
	}
}

func placeholders(text string) []string {
	var names []string
	for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
		names = append(names, m[1])
	}
	sort.Strings(names)
	return names
}

func readFrontendApp(t *testing.T) string {
	t.Helper()
	var buf strings.Builder
	err := filepath.WalkDir("frontend/app", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".js" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		buf.Write(data)
		buf.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// Replacing the rows of a live list takes the keyboard focus from them and can
// swallow a click, so the views that redraw on every event patch them.
func TestLiveViewsKeepTheirElements(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"app/views/cockpit.js", "app/views/board.js"} {
		view := readFrontend(t, name)
		if !strings.Contains(view, "patchChildren(") {
			t.Errorf("%s does not patch its lists", name)
		}
		for _, call := range regexp.MustCompile(`replaceChildren\([^)]+\)`).FindAllString(view, -1) {
			t.Errorf("%s redraws with %s; use patchChildren", name, call)
		}
	}
	// The content security policy blocks a style attribute set by script.
	if !strings.Contains(readFrontend(t, "app/ui.js"), "old.style.cssText = value") {
		t.Error("patchNode does not copy the style through its properties")
	}
}

func TestFrontendUsesOnlyCatalogKeys(t *testing.T) {
	en := catalogs(t)["en"]
	appJS := readFrontendApp(t)
	html := readFrontend(t, "index.html")

	for _, m := range literalCall.FindAllStringSubmatch(appJS, -1) {
		if _, ok := en[m[1]]; !ok {
			t.Errorf("app.js uses t(%q), which is not in the catalog", m[1])
		}
	}
	for _, m := range pluralCall.FindAllStringSubmatch(appJS, -1) {
		for _, form := range []string{".one", ".other"} {
			if _, ok := en[m[1]+form]; !ok {
				t.Errorf("app.js uses tn(%q), but %q is not in the catalog", m[1], m[1]+form)
			}
		}
	}
	for _, m := range dynamicCall.FindAllStringSubmatch(appJS, -1) {
		if !slices.ContainsFunc(keys(en), func(k string) bool { return strings.HasPrefix(k, m[1]) }) {
			t.Errorf("app.js builds keys with prefix %q, which no catalog key has", m[1])
		}
	}
	for _, m := range htmlKeyAttr.FindAllStringSubmatch(html, -1) {
		if _, ok := en[m[1]]; !ok {
			t.Errorf("index.html uses key %q, which is not in the catalog", m[1])
		}
	}
	if bareLocaleUse.MatchString(appJS) {
		t.Error("app.js formats with the system locale; use formatNumber or formatDate")
	}
}

// TestIndexTextIsTranslated fails when index.html shows text that i18n.js does not fill.
func TestIndexTextIsTranslated(t *testing.T) {
	html := readFrontend(t, "index.html")
	if staticAttr.MatchString(html) {
		t.Error("index.html has a static aria-label, placeholder, or title; use a data-i18n-* attribute")
	}
	voids := map[string]bool{"meta": true, "link": true, "input": true, "br": true, "img": true}
	type open struct {
		name         string
		exempt, skip bool
	}
	var stack []open
	for rest := html; rest != ""; {
		lt := strings.IndexByte(rest, '<')
		if lt < 0 {
			break
		}
		if text := rest[:lt]; hasLetter(text) {
			if len(stack) == 0 || !stack[len(stack)-1].exempt {
				t.Errorf("index.html text %q is not driven by data-i18n", strings.TrimSpace(text))
			}
		}
		rest = rest[lt:]
		gt := strings.IndexByte(rest, '>')
		if gt < 0 {
			break
		}
		tag := rest[1:gt]
		rest = rest[gt+1:]
		switch {
		case strings.HasPrefix(tag, "!") || strings.HasPrefix(tag, "?"):
		case strings.HasPrefix(tag, "/"):
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			name := strings.ToLower(strings.Fields(tag)[0])
			if voids[name] || strings.HasSuffix(tag, "/") {
				continue
			}
			// translate="no" covers a whole subtree; data-i18n covers its own text.
			skip := strings.Contains(tag, `translate="no"`) || len(stack) > 0 && stack[len(stack)-1].skip
			exempt := skip || strings.Contains(tag, "data-i18n=")
			stack = append(stack, open{name: name, exempt: exempt, skip: skip})
			if name == "script" || name == "style" {
				end := strings.Index(rest, "</"+name+">")
				if end >= 0 {
					rest = rest[end:]
				}
			}
		}
	}
}

func hasLetter(text string) bool {
	return strings.IndexFunc(text, unicode.IsLetter) >= 0
}

func TestIndexTranslatedElementsAreLeaves(t *testing.T) {
	// i18n.js replaces textContent, so a data-i18n element must not hold child elements.
	html := readFrontend(t, "index.html")
	nested := regexp.MustCompile(`(?s)<(\w+)[^>]*\sdata-i18n="[^"]+"[^>]*>[^<]*<[a-z]`)
	for _, m := range nested.FindAllString(html, -1) {
		t.Errorf("data-i18n element holds a child element: %.80s", m)
	}
}

func TestWorkbenchLogicHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	scriptBody := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const base = Date.parse("2026-12-21T12:00:00Z");
const at = (minutes) => new Date(base + minutes * 60000).toISOString();

// More than three alerts of one kind fold into one line; smaller groups stay as they are.
const failed = (n) => ({kind: "failed", tone: "red", taskId: "t_" + n});
const mixed = [{kind: "approval", tone: "amber", taskId: "a"}, ...[1, 2, 3, 4, 5, 6, 7].map(failed), {kind: "provider", tone: "amber"}];
assert.deepEqual(logic.groupAlerts(mixed, 3), [
  {kind: "approval", tone: "amber", taskId: "a"}, {kind: "failed", tone: "red", grouped: true, count: 7}, {kind: "provider", tone: "amber"},
]);
assert.equal(logic.groupAlerts([1, 2, 3].map(failed), 3).length, 3);
assert.deepEqual(logic.groupAlerts([], 3), []);

// Approvals wait oldest first; one whose wait the feed has not shown goes last.
const tasks = [{id: "t_1"}, {id: "t_2"}, {id: "t_3"}, {id: "t_4"}];
const approvals = [
  {id: "ap_1", task_id: "t_1", state: "pending"}, {id: "ap_2", task_id: "t_2", state: "pending"},
  {id: "ap_3", task_id: "t_3", state: "pending"}, {id: "ap_4", task_id: "t_4", state: "approved"},
];
const events = new Map([
  ["t_2", [{seq: 1, kind: "awaiting_approval", at: at(-30)}]],
  ["t_3", [{seq: 2, kind: "awaiting_approval", at: at(-5)}]],
]);
const rows = logic.pendingApprovals({tasks, approvals, eventsByTask: events, nowMs: base});
assert.deepEqual(rows.map((row) => row.approval.id), ["ap_2", "ap_3", "ap_1"]);
assert.deepEqual(rows.map((row) => row.ageMs), [30 * 60000, 5 * 60000, null]);

// A failure shows one line and the last 20 lines of its log.
const log = Array.from({length: 45}, (_, i) => "line " + (i + 1)).join("\n") + "\n";
const tail = logic.tailLines(log, 20);
assert.deepEqual([tail.total, tail.cut, tail.text.split("\n")[0], tail.text.split("\n").at(-1)], [45, true, "line 26", "line 45"]);
assert.deepEqual(logic.tailLines("one\ntwo", 20), {text: "one\ntwo", total: 2, cut: false});
assert.deepEqual(logic.tailLines("", 20), {text: "", total: 0, cut: false});
assert.equal(logic.firstLine("\n  boom: it broke \nargv: [...]"), "boom: it broke");
assert.equal(logic.firstLine("x".repeat(300), 10), "xxxxxxxxx…");

// The window words the reasons it knows and leaves the others as they came.
for (const [reason, code, params] of [
  ["no_changes: nothing is left without what the rails block; step fix; see artifacts/t_1/fix.2.log\n- block paths.deny", "rails_left_nothing", {step: "fix", why: ""}],
  ["no_changes: the agent made no changes; step fix; see artifacts/t_1/fix.log", "no_changes", {step: "fix", why: ""}],
  ["incomplete: step fix is still incomplete after 2 continuations; see artifacts/t_1/fix.log", "incomplete", {step: "fix", why: ""}],
  ["check_failed: step test.2 failed with exit status 1; see artifacts/t_1/test.2.log\nFAIL", "check_failed", {step: "test.2", why: ""}],
  ["check_failed_out_of_scope: step test; see artifacts/t_1/test.log", "check_out_of_scope", {step: "test", why: ""}],
  ["setup_failed: npm failed with exit status 1; see artifacts/t_1/.setup.log\nnpm error", "setup", {step: "", why: ""}],
  ["the project folder is not there: /work/app", "project_missing", {step: "", why: ""}],
  ["the daemon is not allowed to read the project folder: /work/app", "project_not_allowed", {step: "", why: ""}],
  ["the project folder is not a Git repository: /work/app", "project_no_repository", {step: "", why: ""}],
  ["the project has no commit yet; make the first one", "project_empty", {step: "", why: ""}],
  ["the project has no branch main", "project_no_branch", {step: "", why: ""}],
  ["the workspace of the task is gone, and with it", "workspace_gone", {step: "", why: ""}],
  ["the daemon was killed 4 times during this step", "killed", {step: "", why: ""}],
  ["handoff exceeds 512 bytes", "report", {step: "", why: ""}],
  ["the merge into develop has conflicts", "delivery_conflict", {step: "", why: ""}],
  ["go failed on the merged work with exit status 1; see artifacts/t_1/deliver.log", "delivery_check", {step: "", why: ""}],
  ["branch develop moved 3 times during the delivery; deliver again", "delivery_moved", {step: "", why: ""}],
  ["branch develop is checked out in /work/app with uncommitted changes (a.go); commit or undo them first", "delivery_uncommitted", {step: "", why: ""}],
  ["the daemon stopped before the delivery finished", "delivery_stopped", {step: "", why: ""}],
  ["the daemon stopped 3 times during this delivery", "delivery_stopped", {step: "", why: ""}],
  ["step fix failed with exit status 1; see artifacts/t_1/fix.log", "step", {step: "fix", why: ""}],
  ["step fix failed with exit status -1; see artifacts/t_1/fix.log\nAPI Error: overloaded", "step_because", {step: "fix", why: "API Error: overloaded"}],
]) assert.deepEqual(logic.failureReason(reason), {code, params}, reason);
for (const reason of ["boom", "", undefined, "the step fix failed with exit status 1"]) assert.equal(logic.failureReason(reason), null);

// A failed check shows the lines that report the failure, and only when the daemon sent them.
const head = "check_failed: step test failed with exit status 1; see artifacts/t_1/test.log";
for (const [reason, want] of [
  [head + "\nLines that report a failure:\n--- FAIL: TestA\n  a_test.go:5: boom\nEnd of the output:\nok\nFAIL", "--- FAIL: TestA\n  a_test.go:5: boom"],
  [head + "\nLines that report a failure:\nFAIL one", "FAIL one"],
  [head + "\nFAIL\nLines that report a failure:\nFAIL one\nEnd of the output:\nx", ""],
  [head + "\nEnd of the output:\nFAIL", ""],
  [head, ""],
  ["step fix failed with exit status 1; see x\nLines that report a failure:\nFAIL\nEnd of the output:\nx", ""],
  [undefined, ""],
]) assert.equal(logic.failedLines(reason), want, String(reason));

// Inputs read as labels, brief first.
assert.equal(logic.inputLabel("board_id"), "Board id");
assert.deepEqual(logic.sortInputs([["zeta", 1], ["summary", 2], ["issue", 3]]).map(([key]) => key), ["issue", "summary", "zeta"]);

// "Ask the team" needs a coordinator flow with one text input to fill.
const members = [{name: "lead", profile: "coord-claude", role: "Coordinator"}, {name: "dev", profile: "dev-codex", role: "Engineer"}];
const str = (required) => ({type: "string", required, max_bytes: 4000});
const flows = {
  "team-implement": {inputs: {issue: str(true)}, steps: [{id: "implement", type: "agent", role: "engineer"}]},
  "ask-lead": {inputs: {request: str(true), notes: str(false)}, steps: [{id: "plan", type: "check"}, {id: "triage", type: "agent", profile: "coord-claude"}]},
};
assert.deepEqual(logic.coordinatorFlow(flows, members), {workflow: "ask-lead", input: "request"});
// A coordinator role step counts too, and so does a workflow named after the coordinator.
assert.deepEqual(logic.coordinatorFlow({a: {inputs: {issue: str(true)}, steps: [{id: "s", type: "agent", role: "Coordinator"}]}}, members), {workflow: "a", input: "issue"});
assert.deepEqual(logic.coordinatorFlow({"lead-flow": {inputs: {summary: str(true)}, steps: []}}, members), {workflow: "lead-flow", input: "summary"});
assert.equal(logic.coordinatorFlow(flows, [members[1]]), null);
assert.equal(logic.coordinatorFlow(flows, undefined), null);
// Another required input leaves nothing to put one brief in.
assert.equal(logic.coordinatorFlow({"ask-lead": {inputs: {request: str(true), repo: str(true)}, steps: [{id: "t", type: "agent", profile: "coord-claude"}]}}, members), null);
assert.equal(logic.briefInput({count: {type: "integer", required: true}}), null);

// A number with decimals is read as written, and never guessed.
for (const [text, want] of [
  ["1000,50", "1000.50"], ["1000.50", "1000.50"], [" -3 ", "-3"], ["007,5", "7.5"], ["00", "0"], ["0,125", "0.125"], ["1234.125", "1234.125"],
  ["1.000", null], ["1,000", null], ["-250.000", null], ["1.000,50", null], ["1e3", null], ["", null], [undefined, null], ["9".repeat(33), null],
]) assert.equal(logic.decimalText(text), want, String(text));
assert.equal(logic.inputKindFromSchema({type: "decimal"}), "decimal");

// Usage panel rows per day, member and workflow.
const report = {
  totals: [
    {day: "2026-12-21", profile: "dev-codex", provider: "codex", attempts: 2, unknown_attempts: 0, unknown_cost_attempts: 2, tokens_in: 100, tokens_out: 50},
    {day: "2026-12-20", profile: "coord-claude", provider: "claude", attempts: 1, unknown_attempts: 0, unknown_cost_attempts: 1, tokens_in: 30, tokens_out: 10},
  ],
  attempts: [{task_id: "t_1", tokens_in: 70, tokens_out: 20}, {task_id: "t_1", tokens_in: 30, tokens_out: 30}, {task_id: "gone", tokens_in: 5, tokens_out: 5}],
};
const usage = logic.usageBreakdown(report, [{id: "t_1", workflow: "flow"}], members);
assert.deepEqual(usage.days.map((row) => row.day), ["2026-12-21", "2026-12-20"]);
assert.deepEqual(usage.members.map((row) => [row.key, row.tokens_in, row.tokens_out, row.attempts]), [["dev", 100, 50, 2], ["lead", 30, 10, 1]]);
assert.deepEqual(usage.workflows.map((row) => [row.key, row.tokens_in + row.tokens_out, row.attempts]), [["flow", 150, 2], ["—", 10, 1]]);
`
	logicPath, err := filepath.Abs(filepath.Join("frontend", "logic.js"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", scriptBody, logicPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("workbench logic test failed: %v\n%s", err, out)
	}
}

// TestNavigationAndDrawers pins the information architecture: four tabs, no usage tab, settings behind the gear.
func TestNavigationAndDrawers(t *testing.T) {
	html := readFrontend(t, "index.html")
	for _, id := range []string{
		"tab-cockpit", "tab-work", "tab-team", "tab-workflows", "panel-cockpit", "panel-work", "panel-team", "panel-workflows",
		"settings-button", "settings-drawer", "settings-revision", "settings-copy-revision", "resume-button", "usage-dialog", "usage-body",
		"decision-panel", "ask-form", "submit-form", "submit-modes", "work-board", "task-page", "task-back",
	} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("index.html has no #%s", id)
		}
	}
	for _, gone := range []string{"tab-settings", "tab-home", "panel-settings", "panel-home", "status-bar", "active-strip", "usage-strip", "cockpit-placeholder"} {
		if strings.Contains(html, gone) {
			t.Errorf("index.html still has %q", gone)
		}
	}
	if n := strings.Count(html, `data-lang="en"`); n != 1 {
		t.Errorf("the language switch appears %d times, want once (settings drawer)", n)
	}
	if strings.Index(html, `id="decision-panel"`) > strings.Index(html, `id="task-title"`) {
		t.Error("the decision panel must come before the task body")
	}
	main := readFrontend(t, "app/main.js")
	if !strings.Contains(main, `["cockpit", "work", "team", "workflows"]`) {
		t.Error("main.js does not define the four tabs")
	}
	c := catalogs(t)
	for _, key := range []string{"tabs.cockpit", "tabs.work", "tabs.team", "tabs.workflows"} {
		if c["en"][key] == "" || c["es"][key] == "" {
			t.Errorf("catalog lacks %q", key)
		}
	}
	if c["en"]["cockpit.kpi.cost_unknown"] != "" {
		t.Error("the cockpit must not show a \"cost unknown\" line")
	}
}

func TestStyleHonorsReducedMotion(t *testing.T) {
	css := readFrontend(t, "style.css")
	start := strings.Index(css, "@media (prefers-reduced-motion: reduce)")
	if start < 0 {
		t.Fatal("style.css has no prefers-reduced-motion: reduce block")
	}
	block := css[start:]
	for _, rule := range []string{"transition-duration: 0.01ms !important", "animation-duration: 0.01ms !important"} {
		if !strings.Contains(block, rule) {
			t.Errorf("reduced-motion block lacks %q", rule)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(css), "}") || strings.LastIndex(css, "@media (prefers-reduced-motion: reduce)") != start {
		t.Error("keep a single reduced-motion block")
	}
}

func TestSubtaskHierarchyHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	scriptBody := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const tasks = [
  {id: "t_1", seq: 1, status: "running"},
  {id: "t_3", seq: 3, status: "queued", parent_id: "t_1"},
  {id: "t_2", seq: 2, status: "succeeded", parent_id: "t_1"},
  {id: "t_4", seq: 4, status: "queued", parent_id: "t_3"},
  {id: "t_5", seq: 5, status: "failed", parent_id: "t_9"},
];

const family = logic.taskFamily(tasks, "t_1");
assert.equal(family.parent, null);
assert.deepEqual(family.children.map((task) => task.id), ["t_2", "t_3"], "children oldest first");
assert.equal(logic.taskFamily(tasks, "t_4").parent.id, "t_3");
assert.equal(logic.taskFamily(tasks, "t_5").parent, null, "missing parent");
assert.deepEqual(logic.taskFamily(tasks, "gone"), {parent: null, children: [], retry: null});
const retried = [{id: "a", status: "interrupted"}, {id: "b", parent_id: "a", source: "recovery"}];
assert.deepEqual(logic.taskFamily(retried, "a"), {parent: null, children: [], retry: retried[1]});
assert.equal(logic.taskFamily(retried, "b").parent.id, "a");

// A mission is the task and its descendants that can still be cancelled, parents first.
const cancellable = new Set(["queued", "running", "awaiting_approval", "ready", "paused"]);
assert.deepEqual(logic.missionTasks(tasks, "t_1", cancellable).map((task) => task.id), ["t_1", "t_3", "t_4"]);
assert.deepEqual(logic.missionTasks(tasks, "t_3", cancellable).map((task) => task.id), ["t_3", "t_4"]);
assert.deepEqual(logic.missionTasks(tasks, "t_2", cancellable), [], "a finished task with no live children");
assert.deepEqual(logic.missionTasks([{id: "a", status: "running", parent_id: "b"}, {id: "b", status: "running", parent_id: "a"}], "a", cancellable).map((task) => task.id), ["a", "b"], "cycles end");
assert.deepEqual(logic.missionTasks(undefined, "x", cancellable), []);

assert.deepEqual(logic.childProgress(family.children), {done: 1, total: 2});
assert.deepEqual(logic.childProgress([]), {done: 0, total: 0});
assert.deepEqual(logic.childProgress(undefined), {done: 0, total: 0});
`
	logicPath, err := filepath.Abs(filepath.Join("frontend", "logic.js"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", scriptBody, logicPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("logic.js test failed: %v\n%s", err, out)
	}
}

func TestSubtaskHierarchyIsWired(t *testing.T) {
	board := readFrontend(t, "app/views/board.js")
	task := readFrontend(t, "app/views/task.js")
	index := readFrontend(t, "index.html")
	for _, want := range []string{"GoWorkerLogic.taskFamilies(", "GoWorkerLogic.childProgress(", `"queue.subtasks_done"`, `"queue.launched_by"`} {
		if !strings.Contains(board, want) {
			t.Errorf("board.js lacks %s", want)
		}
	}
	for _, want := range []string{"GoWorkerLogic.taskFamily(", `"task.launched_by"`, `t("task.starts_from")`, "renderTaskChildren("} {
		if !strings.Contains(task, want) {
			t.Errorf("task.js lacks %s", want)
		}
	}
	for _, id := range []string{`id="task-children"`, `id="task-children-list"`, `id="task-children-progress"`} {
		if !strings.Contains(index, id) {
			t.Errorf("index.html lacks %s", id)
		}
	}
}

func TestHeldProjectIsShownAndBilingual(t *testing.T) {
	html := readFrontend(t, "index.html")
	for _, id := range []string{"recovery-title", "recovery-subtitle", "recovery-list", "recovery-hub-actions"} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("index.html has no #%s", id)
		}
	}
	recovery := readFrontend(t, "app/views/recovery.js")
	for _, want := range []string{"hub.held", `"recovery.held_title"`, `"recovery.held_subtitle"`, `"recovery.holds"`} {
		if !strings.Contains(recovery, want) {
			t.Errorf("recovery.js lacks %s", want)
		}
	}
	c := catalogs(t)
	for _, key := range []string{"recovery.held_title", "recovery.held_subtitle", "recovery.choices", "recovery.holds"} {
		for _, lang := range []string{"en", "es"} {
			if c[lang][key] == "" {
				t.Errorf("%s catalog lacks %q", lang, key)
			}
		}
	}
}

func TestHandBrakeIsWiredAndBilingual(t *testing.T) {
	html := readFrontend(t, "index.html")
	for _, id := range []string{"hub-toggle-button", "cockpit-hub", "cockpit-hub-button", "cockpit-hub-state", "cancel-mission-button", "mission-confirm", "mission-confirm-list", "mission-confirm-yes", "mission-confirm-no"} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("index.html has no #%s", id)
		}
	}
	hub := readFrontend(t, "app/views/hub.js")
	for _, want := range []string{"./pause", "./resume", "paused_by", "paused_why", "aria-pressed"} {
		if !strings.Contains(hub, want) {
			t.Errorf("hub.js lacks %s", want)
		}
	}
	task := readFrontend(t, "app/views/task.js")
	for _, want := range []string{"GoWorkerLogic.missionTasks(", "/cancel?tree=true"} {
		if !strings.Contains(task, want) {
			t.Errorf("task.js lacks %s", want)
		}
	}
	c := catalogs(t)
	for _, key := range []string{
		"hub.pause_all", "hub.resume_all", "hub.pause_done", "hub.heading",
		"hub.state_paused_operator", "hub.state_paused_operator_plain", "hub.state_paused_recovery",
		"mission.cancel", "mission.confirm_title", "mission.confirm", "mission.keep", "mission.requested",
	} {
		for _, lang := range []string{"en", "es"} {
			if c[lang][key] == "" {
				t.Errorf("%s catalog lacks %q", lang, key)
			}
		}
	}
}

func TestMemberActivityHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	scriptBody := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const now = Date.parse("2026-12-21T12:00:00Z");
const workflows = {
  build: {steps: [{id: "plan", type: "agent", profile: "lead"}, {id: "impl", type: "agent", role: "dev"}, {id: "ok", type: "approval"}]},
  solo: {steps: [{id: "fix", type: "agent", profile: "ops"}]},
};
const members = [
  {name: "ada", profile: "dev", running: ["t_1"], queued: ["t_9"]},
  {name: "bob", profile: "dev", running: [], queued: []},
  {name: "lee", profile: "lead", running: [], queued: []},
  {name: "ops", profile: "ops", running: [], queued: []},
  {name: "zed", profile: "zed", running: [], queued: ["t_8", "t_7"]},
];
const tasks = [
  {id: "t_1", seq: 1, workflow: "build", inputs: {summary: "Login"}, status: "running", step: 1},
  {id: "t_2", seq: 2, workflow: "build", inputs: {summary: "Signup"}, status: "awaiting_approval", step: 2},
  {id: "t_3", seq: 3, workflow: "solo", inputs: {summary: "Disk"}, status: "paused", step: 0, resume_at: "2026-12-21T14:30:00Z"},
  {id: "t_4", seq: 4, workflow: "build", inputs: {summary: "Done"}, status: "succeeded", step: 3},
];
const events = new Map([
  ["t_1", [{seq: 10, kind: "step_completed", step: 0, at: "2026-12-21T11:48:00Z"}]],
  ["t_2", [{seq: 20, kind: "member_assigned", step: 1, data: {member: "bob"}, at: "2026-12-21T11:00:00Z"},
           {seq: 21, kind: "member_assigned", step: 2, data: {member: "bob"}, at: "2026-12-21T11:30:00Z"}]],
]);
const activity = logic.memberActivity({members, tasks, workflows, eventsByTask: events, nowMs: now});

// The running list names the owner, with the step and how long it has run.
assert.deepEqual(activity.get("ada"), {state: "working", taskId: "t_1", title: "Login", stepNumber: 2, stepTotal: 3,
  elapsedMs: 12 * 60000, resumeAt: null, queued: 1, others: 0});
// member_assigned for the current step names the owner of a task waiting for review.
assert.equal(activity.get("bob").state, "waiting");
assert.equal(activity.get("bob").taskId, "t_2");
// A single member on the profile owns a paused step, with the reported resume time.
assert.equal(activity.get("ops").state, "paused");
assert.equal(activity.get("ops").resumeAt, "2026-12-21T14:30:00Z");
assert.equal(activity.get("ops").elapsedMs, null);
// Finished tasks do not count; queued work without a task shows the queue.
assert.deepEqual(activity.get("lee"), {state: "idle", queued: 0, others: 0});
assert.deepEqual(activity.get("zed"), {state: "queued", queued: 2, others: 0});

// The most urgent task wins and the rest are counted.
const busy = logic.memberActivity({members: [{name: "ops", profile: "ops"}], workflows, nowMs: now, tasks: [
  {id: "t_5", seq: 5, workflow: "solo", status: "paused", step: 0},
  {id: "t_6", seq: 6, workflow: "solo", status: "running", step: 0},
]});
assert.equal(busy.get("ops").taskId, "t_6");
assert.equal(busy.get("ops").others, 1);
// Two members on one profile leave a task without a clear owner unassigned.
const shared = logic.memberActivity({members: [{name: "a", profile: "p"}, {name: "b", profile: "p"}], nowMs: now,
  workflows: {w: {steps: [{id: "s", type: "agent", profile: "p"}]}}, tasks: [{id: "t_7", workflow: "w", status: "running", step: 0}]});
assert.equal(shared.get("a").state, "idle");
assert.equal(shared.get("b").state, "idle");
assert.equal(logic.memberActivity({nowMs: now}).size, 0);
// A waiting coordinator holds no slot: it shows only when nothing else does, and
// one that spent its wakes waits for review.
const coordinating = (...list) => logic.memberActivity({members: [{name: "ops", profile: "ops"}], workflows, nowMs: now, tasks: list}).get("ops");
assert.equal(coordinating({id: "t_10", seq: 10, workflow: "solo", status: "waiting", step: 0}).state, "coordinating");
assert.equal(coordinating({id: "t_10", seq: 10, workflow: "solo", status: "waiting", step: 0},
  {id: "t_11", seq: 11, workflow: "solo", status: "paused", step: 0}).taskId, "t_11");
assert.equal(coordinating({id: "t_10", seq: 10, workflow: "solo", status: "waiting", step: 0, reason: "coordinator_budget_spent"}).state, "waiting");
// A review step has no member: the task waits on the member who worked it last,
// even when two members share the profile.
const review = logic.memberActivity({nowMs: now, workflows,
  members: [{name: "kim", profile: "dev"}, {name: "ray", profile: "dev"}],
  tasks: [{id: "t_8", seq: 8, workflow: "build", status: "awaiting_approval", step: 2}],
  eventsByTask: new Map([["t_8", [
    {seq: 1, kind: "member_assigned", step: 1, data: {member: "ray"}},
    {seq: 2, kind: "member_assigned", step: 1, data: {member: "kim"}},
    {seq: 3, kind: "member_assigned", step: 0, data: {member: "ray"}},
  ]]])});
assert.equal(review.get("kim").state, "waiting");
assert.equal(review.get("ray").state, "idle");
// A running step never takes an earlier assignment.
const earlier = logic.memberActivity({nowMs: now, workflows, members: [{name: "kim", profile: "dev"}, {name: "ray", profile: "dev"}],
  tasks: [{id: "t_9", workflow: "build", status: "running", step: 1}],
  eventsByTask: new Map([["t_9", [{seq: 1, kind: "member_assigned", step: 0, data: {member: "kim"}}]]])});
assert.equal(earlier.get("kim").state, "idle");

`
	logicPath, err := filepath.Abs(filepath.Join("frontend", "logic.js"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", scriptBody, logicPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("logic.js test failed: %v\n%s", err, out)
	}
}

func TestMemberActivityIsWired(t *testing.T) {
	team := readFrontend(t, "app/views/team.js")
	for _, want := range []string{"GoWorkerLogic.memberActivity(", "memberActivityNode(", "function refreshTeamActivity(", `t("team.activity.idle")`} {
		if !strings.Contains(team, want) {
			t.Errorf("team.js lacks %s", want)
		}
	}
	if apiJS := readFrontend(t, "app/api.js"); !strings.Contains(apiJS, "refreshTeamActivity()") || !strings.Contains(apiJS, "loadRoster()") {
		t.Error("the feed does not refresh the Team cards")
	}
	css := readFrontend(t, "style.css")
	if !strings.Contains(css, ".member-activity-glyph") {
		t.Error("states need a shape as well as a color")
	}
}

func TestWorkBoardHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	script := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);

// A task without a summary is named by its brief, issue, or first text input.
assert.equal(logic.taskTitle({workflow: "fix", inputs: {brief: "\n  Add a login page\nwith tests"}}), "Add a login page");
assert.equal(logic.taskTitle({workflow: "fix", inputs: {issue: "Crash on start", brief: "Fix it"}}), "Fix it", "brief comes first");
assert.equal(logic.taskTitle({workflow: "fix", inputs: {zeta: "z", alpha: "a"}}), "a", "other keys in name order");
assert.equal(logic.taskTitle({workflow: "fix", inputs: {brief: "  ", count: 3}}), "fix", "no text falls back to the workflow");
assert.equal(logic.taskTitle({workflow: "fix", inputs: {summary: "Repair", brief: "Other"}}), "Repair", "summary wins");
const long = logic.taskTitle({workflow: "fix", inputs: {brief: "x".repeat(100)}});
assert.equal(long.length, 80);
assert.ok(long.endsWith("…"));
assert.equal(logic.firstInputLine(null), null);

const tasks = [
  {id: "q2", seq: 2, status: "queued"}, {id: "q1", seq: 1, status: "ready"},
  {id: "r", seq: 3, status: "running"}, {id: "c", seq: 4, status: "cancelling"}, {id: "p", seq: 5, status: "paused"},
  {id: "a", seq: 6, status: "awaiting_approval"},
  {id: "s1", seq: 7, status: "succeeded"}, {id: "s2", seq: 9, status: "succeeded"}, {id: "h", seq: 8, status: "failed", handled: true},
  {id: "f", seq: 10, status: "failed"}, {id: "i", seq: 11, status: "interrupted"}, {id: "x", seq: 12, status: "cancelled"},
];
const ids = (list) => list.map((task) => task.id);
const columns = logic.boardColumns(tasks);
assert.deepEqual(ids(columns.queued), ["q1", "q2"], "queued oldest first");
assert.deepEqual(ids(columns.working), ["r", "c", "p"]);
assert.deepEqual(ids(columns.waiting), ["a"]);
assert.deepEqual(ids(columns.done), ["s2", "h", "s1"], "done newest first");
assert.deepEqual(ids(columns.problems), ["x", "i", "f"]);
assert.equal(Object.values(columns).flat().length, tasks.length, "every task lands in one column");
const coordinators = logic.boardColumns([{id: "w1", seq: 1, status: "waiting"}, {id: "w2", seq: 2, status: "waiting", reason: "coordinator_budget_spent"}]);
assert.deepEqual(ids(coordinators.working), ["w1"], "a waiting coordinator is in progress");
assert.deepEqual(ids(coordinators.waiting), ["w2"], "a coordinator out of wakes waits for you");
const pauses = [{id: "p1", seq: 1, status: "paused", reason: "provider_limit"}, {id: "p2", seq: 2, status: "paused", reason: "config_changed"}, {id: "p3", seq: 3, status: "paused", reason: "login_required"}];
assert.deepEqual(ids(logic.boardColumns(pauses).working), ["p1"], "a limit pause resumes on its own");
assert.deepEqual(ids(logic.boardColumns(pauses).waiting), ["p2", "p3"], "a repin or login pause waits for you");
const closed = ["failed", "interrupted", "cancelled"].map((status, seq) => ({id: status, seq, status, handled: true}));
assert.deepEqual(ids(logic.boardColumns([...closed, {id: "again", seq: 9, status: "failed", superseded: true}]).done), ["again", "cancelled", "interrupted", "failed"]);
assert.deepEqual(ids(logic.boardColumns([{id: "u", status: "unknown"}, {id: "r", status: "rejected"}]).problems), ["u", "r"], "a status it does not know is never hidden");
const finished = logic.boardColumns(tasks, logic.readyIds({ready: [{task_id: "s1"}]}));
assert.deepEqual([ids(finished.waiting), ids(finished.done)], [["a", "s1"], ["s2", "h"]], "finished work waits for its delivery");
assert.deepEqual(logic.boardColumns(undefined), {queued: [], working: [], waiting: [], done: [], problems: []});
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

func TestWorkBoardIsWired(t *testing.T) {
	board := readFrontend(t, "app/views/board.js")
	for _, want := range []string{"GoWorkerLogic.boardColumns(", "function renderBoard(", "storeChoice(boardDoneKey", `setAttribute("aria-expanded"`} {
		if !strings.Contains(board, want) {
			t.Errorf("board.js lacks %s", want)
		}
	}
	index := readFrontend(t, "index.html")
	for _, id := range []string{`id="work-board"`, `id="filter-project"`} {
		if !strings.Contains(index, id) {
			t.Errorf("index.html lacks %s", id)
		}
	}
}

func TestTriggerHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	script := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);

assert.deepEqual(logic.taskOrigin("trigger/nightly"), {kind: "trigger", trigger: "nightly"});
assert.deepEqual(logic.taskOrigin("agent"), {kind: "agent"});
assert.deepEqual(logic.taskOrigin("agent/t_0001"), {kind: "agent"});
assert.deepEqual(logic.taskOrigin("token/bot"), {kind: "token", token: "bot"});
assert.deepEqual(logic.taskOrigin("recovery"), {kind: "recovery"});
assert.deepEqual(logic.taskOrigin("operator"), {kind: "operator"});
assert.deepEqual(logic.taskOrigin(undefined), {kind: "operator"}, "older daemons send no source");
assert.deepEqual(logic.taskOrigin("trigger/"), {kind: "operator"});

const triggers = [{id: "b", workflow: "fix"}, {id: "a", workflow: "fix"}, {id: "c", workflow: "ship"}];
assert.deepEqual(logic.workflowTriggers(triggers, "fix").map((item) => item.id), ["a", "b"]);
assert.deepEqual(logic.workflowTriggers(null, "fix"), []);
assert.equal(logic.triggerLastEvent({events: [{seq: 3, kind: "trigger_fired"}, {seq: 9, kind: "trigger_admitted"}, {seq: 5}]}).seq, 9);
assert.equal(logic.triggerLastEvent({events: []}), null);
assert.equal(logic.triggerLastEvent(undefined), null);

// The history tells each item once, and a server that is down in one line.
const down = (seq) => ({seq, kind: "trigger_error", data: {reason: "no network"}, at: "2026-12-24T10:0" + seq + ":00Z"});
const history = logic.triggerHistory({events: [
  {seq: 9, kind: "trigger_admitted", data: {title: "Invoice", task_id: "t_3"}, at: "a"}, {seq: 8, kind: "trigger_fired", data: {title: "Invoice"}},
  {seq: 7, kind: "trigger_resumed", data: {reason: "recovered"}}, down(6), down(5), down(4), {seq: 3, kind: "trigger_skipped", data: {title: "Lunch", reason: "conditions"}},
  down(2), {seq: 1, kind: "trigger_skipped", data: {reason: "a new reason"}},
]});
assert.deepEqual(history.map((entry) => [entry.kind, entry.title, entry.taskId, entry.count, entry.skipKey]), [
  ["trigger_admitted", "Invoice", "t_3", 1, null], ["trigger_resumed", "", "", 1, null], ["trigger_error", "", "", 3, null],
  ["trigger_skipped", "Lunch", "", 1, "autonomy.skip.conditions"], ["trigger_error", "", "", 1, null], ["trigger_skipped", "", "", 1, null],
]);
assert.equal(history[2].at, "2026-12-24T10:06:00Z", "an entry has the time of its last error");
assert.deepEqual(logic.triggerHistory(undefined), []);

// A cron that the form can say in words comes back from it unchanged; any other stays a cron.
for (const [cron, repeat] of [
  ["30 9 * * *", "daily"], ["0 18 * * 1-5", "weekdays"], ["5 7 * * 0", "weekly"], ["15 23 31 * *", "monthly"], ["0 * * * *", "hourly"],
  ["*/30 9-18 * * 1-5", "cron"], ["0 9 1 1 *", "cron"], ["0 9 1 * 1", "cron"], ["99 9 * * *", "cron"], ["30 * * * *", "cron"], ["0 9 * *", "cron"],
]) {
  const choice = logic.readCron(cron);
  assert.equal(choice.repeat, repeat, cron);
  assert.equal(logic.writeCron(choice), cron);
}
assert.equal(logic.readCron("0 9 * * 7").weekday, "0", "Sunday is 0 or 7");
assert.equal(logic.writeCron({repeat: "cron", cron: "  0   9 * * * "}), "0 9 * * *");

assert.equal(logic.newTriggerID(undefined, "fix", "git"), "fix-commits");
assert.equal(logic.newTriggerID({"fix-commits": {}, "fix-commits-2": {}}, "fix", "git"), "fix-commits-3");
assert.ok(logic.newTriggerID({}, "w".repeat(64), "schedule").length <= 64);

const form = {source: "git", workflow: "fix", project: "app", repeat: "daily", time: "09:00", timezone: "UTC", catchUp: "once",
  branch: " main ", repository: "", label: "", maxOpen: "1", maxPerDay: "", inputs: {issue: "{{.title}}", note: " "}};
assert.deepEqual(logic.buildTrigger(form, {source: "schedule", cron: "0 9 * * *", limits: {max_per_hour: 3, max_per_day: 9}}), {
  source: "git", project: "app", branch: "main", target: {workflow: "fix", inputs: {issue: "{{.title}}"}}, limits: {max_per_hour: 3, max_open: 1},
}, "a new source leaves nothing of the old one, and the limit that the form does not show stays");
assert.deepEqual(logic.buildTrigger({...form, source: "schedule"}),
  {source: "schedule", project: "app", cron: "0 9 * * *", timezone: "UTC", catch_up: "once", target: {workflow: "fix", inputs: {issue: "{{.title}}"}}, limits: {max_open: 1}});
assert.deepEqual(logic.buildTrigger({...form, source: "github", repository: "octo/widgets", label: "go"}).label, "go");
const pulls = {...form, source: "pull_request", repository: " octo/widgets ", label: "go"};
assert.deepEqual(logic.buildTrigger(pulls), {
  source: "pull_request", project: "app", repository: "octo/widgets", branch: "main", target: {workflow: "fix", inputs: {issue: "{{.title}}"}}, limits: {max_open: 1},
}, "drafts wait unless the person says that they count");
assert.equal(logic.buildTrigger({...pulls, drafts: true}).drafts, true);
assert.equal(logic.newTriggerID({}, "fix", "pull_request"), "fix-pulls");

const mail = {...form, source: "mail", address: " bot@gmail.com ", from: "ana@example.com, luis@example.com;", server: "", verifier: " ", folder: "Tareas"};
assert.deepEqual(logic.buildTrigger(mail).mail, {address: "bot@gmail.com", from: ["ana@example.com", "luis@example.com"], folder: "Tareas"}, "what the daemon knows is left out");
assert.equal(logic.newTriggerID({}, "fix", "mail"), "fix-mail");
for (const [address, needed] of [["", false], ["ana@", false], ["ana@exa", false], ["Ana@Gmail.com", false], ["ana@me.com", false], ["ana@example.com", true]]) {
  assert.equal(logic.needsMailServer(address), needed, address);
}

assert.deepEqual(logic.buildTrigger({...form, match: "any", rules: [{field: "title", is: "contains", value: " release "}, {field: "title", is: "equals", value: " "}]}).conditions,
  {match: "any", rules: [{field: "title", is: "contains", value: "release"}]}, "an empty condition is left out");
assert.equal("conditions" in logic.buildTrigger(form), false);

const chained = logic.buildTrigger({...form, source: "workflow", after: "build", outcome: "failed"}, undefined);
assert.equal(chained.after + " " + chained.outcome + " " + chained.branch, "build failed undefined");
assert.equal(logic.newTriggerID({}, "fix", "workflow"), "fix-after");

const hook = {...form, source: "webhook", sample: ' {"title": "Late", "a-b": 1, "customer": "Ana"} ', maxPerDay: "20"};
assert.deepEqual(logic.buildTrigger(hook).sample, {title: "Late", "a-b": 1, customer: "Ana"});
assert.equal("sample" in logic.buildTrigger({...hook, sample: " "}), false);
assert.deepEqual(logic.sampleValues(hook.sample), ["data.title", "data.customer"], "a template cannot name a-b");
for (const text of ["", "[1]", "null", "7", "{", '"x"']) assert.equal(logic.readSample(text), null, text);
assert.equal(logic.newTriggerID({}, "fix", "webhook"), "fix-webhook");

const open = {projects: {app: {}}, webhooks: {reach: "outside", port: 9000, public_url: "https://old.example.com"}};
for (const [change, want] of [
  [{reach: ""}, undefined],
  [{reach: "computer", port: "9000", address: "https://old.example.com"}, {reach: "computer", port: 9000}],
  [{reach: "network", port: "", address: ""}, {reach: "network"}],
  [{reach: "outside", port: "8765", address: " Name.example.com/ "}, {reach: "outside", port: 8765, public_url: "https://Name.example.com"}],
  [{reach: "outside", port: "8765", address: "https://name.example.com"}, {reach: "outside", port: 8765, public_url: "https://name.example.com"}],
]) assert.deepEqual(logic.withWebhooks(open, change).webhooks, want);
assert.equal(open.webhooks.port, 9000, "the configuration in use stays as it is");
assert.deepEqual(logic.authorityChangeItems(["webhooks/network", "webhooks/other"]).map(({key}) => key), ["authority.change.webhooks.network", "authority.change.other"]);
assert.match(logic.webhookExample("https://a/hooks/b", "", true), /--cacert goworker\.pem https:\/\/a\/hooks\/b[^]*Bearer KEY"/);
assert.match(logic.webhookExample("http://a/hooks/b", "whsec_x", false), /^curl http:[^]*Bearer whsec_x"/);

const config = {projects: {app: {}}, triggers: {old: {source: "fire"}}};
const added = logic.withTrigger(config, "new", {source: "git"});
assert.deepEqual(Object.keys(added.triggers), ["old", "new"]);
assert.deepEqual(config.triggers, {old: {source: "fire"}}, "the configuration in use stays as it is");
assert.equal("triggers" in logic.withTrigger(config, "old", null), false);
assert.deepEqual(logic.authorityChangeItems(["trigger/new"]), [{key: "authority.change.trigger", params: {id: "new"}}]);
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

func TestTriggersAreWired(t *testing.T) {
	triggers := readFrontend(t, "app/views/triggers.js")
	for _, want := range []string{`request("./triggers")`, "/${action}`, post(", "GoWorkerLogic.workflowTriggers(", "GoWorkerLogic.taskOrigin("} {
		if !strings.Contains(triggers, want) {
			t.Errorf("triggers.js lacks %s", want)
		}
	}
	if !strings.Contains(readFrontend(t, "app/views/workflows.js"), "workflowTriggersNode(name)") {
		t.Error("workflow cards do not show how they start")
	}
	if !strings.Contains(readFrontend(t, "app/views/task.js"), "taskOriginNode(task)") {
		t.Error("task detail does not show the task's origin")
	}
	if !strings.Contains(readFrontend(t, "index.html"), `src="./app/views/triggers.js"`) {
		t.Error("index.html does not load triggers.js")
	}
}

func TestTaskReportHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	script := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const keys = (facts) => facts.map((fact) => fact.key);

assert.deepEqual(keys(logic.reportFacts({steps: 2, duration_ms: 3000, waited_ms: 0, tokens_in: null, tokens_out: 20, failed_checks: 1, repairs: 0, revisions: 1})), [
  "report.fact.steps", "report.fact.duration", "report.fact.tokens_out", "report.fact.failed_checks", "report.fact.repairs", "report.fact.revisions",
], "unknown tokens and no wait are left out");
assert.ok(keys(logic.reportFacts({steps: 1, duration_ms: 1, waited_ms: 250})).includes("report.fact.waited"));
assert.deepEqual(logic.reportFacts(undefined), []);
assert.deepEqual(logic.reportCut({truncated: true, omitted_tasks: 3}), {truncated: true, detailOmitted: false, omittedTasks: 3, omittedChoices: 0});
assert.deepEqual(logic.reportCut(null), {truncated: false, detailOmitted: false, omittedTasks: 0, omittedChoices: 0});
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

func TestDeliveryHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	scriptBody := `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const view = (integration) => logic.integrationView({delivery: {branch: "goworker/t_1"}, integration});
assert.equal(logic.integrationView({integration: {state: "pending", into: "develop"}}), null);
assert.equal(view(undefined), null);
assert.deepEqual(view({state: "pending", into: "develop"}), {into: "develop", protectedKey: null});
assert.equal(view({state: "pending"}).into, ""); // no branch to offer, so no button
assert.equal(view({state: "running", into: "develop"}).into, undefined);
const failed = view({state: "failed", into: "develop", method: "squash", reason: "the merge has conflicts", conflicts: ["a.go", "b.go"]});
assert.equal(failed.into, "develop");
assert.equal(failed.method, "squash");
assert.equal(failed.textKey, "deliver.conflict");
assert.deepEqual(failed.params, {files: "a.go, b.go", branch: "develop", work: "goworker/t_1"});
assert.equal(view({state: "failed", into: "develop", reason: "the check failed"}).textKey, "deliver.failed");
const open = {into: "develop", method: "squash", keep_branch: undefined};
assert.deepEqual(logic.deliverRequest(failed, ""), open);
for (const [name, integration, key] of [
  ["checked", {state: "pending", into: "main", protected: true}, "deliver.protected"],
  ["untested", {state: "pending", into: "main", protected: true, untested: true}, "deliver.protected_untested"],
  ["failed before", {state: "failed", into: "main", protected: true, reason: "check failed"}, "deliver.protected"],
]) {
  const guarded = view(integration);
  assert.equal(guarded.into, "main", name);
  assert.equal(guarded.protectedKey, key, name);
  for (const typed of ["", "mai", "Main", "main ", "develop"]) assert.equal(logic.deliverRequest(guarded, typed), null, name + ": " + typed);
  assert.equal(logic.deliverRequest(guarded, "main").confirm_protected, "main", name);
}
const done = view({state: "delivered", into: "develop", commit: "0123456789"});
assert.deepEqual(done.params, {branch: "develop", commit: "0123456"});
assert.equal(done.into, undefined);
assert.equal(done.branchDeleted, true);
assert.equal(view({state: "delivered", into: "develop", keep_branch: true}).branchDeleted, false);
const [alert] = logic.cockpitAlerts({inbox: {items: [{kind: "delivery", task_id: "t_1", status: "succeeded", reason: "check failed",
  next_actions: ["goworker deliver t_1 --into develop --merge"]}]}});
assert.equal(alert.kind, "delivery");
assert.equal(alert.tone, "red");
assert.equal(alert.reason, "check failed");
assert.deepEqual(alert.actions.map((a) => [a.kind, a.verb]), [["copy", "deliver"]]);
// Finished work comes after everything that stops something.
const inbox = {items: [{kind: "failure", task_id: "t_2", status: "failed"}], ready: [{kind: "ready", task_id: "t_3", summary: "Dark theme", into: "main"}]};
const listed = logic.cockpitAlerts({inbox, gauges: [{id: "codex", exhausted: true}]});
assert.deepEqual(listed.map((a) => a.kind), ["failed", "provider", "ready"]);
assert.deepEqual([listed[2].tone, listed[2].params.title], ["green", "Dark theme"]);
assert.deepEqual([[...logic.readyIds(inbox)], logic.readyIds(null).size], [["t_3"], 0]);
`
	cmd := exec.CommandContext(t.Context(), node, "-e", scriptBody, "./"+filepath.Join("frontend", "logic.js"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("delivery helpers: %v\n%s", err, out)
	}
}

func TestTaskReportIsWired(t *testing.T) {
	report := readFrontend(t, "app/views/report.js")
	for _, want := range []string{"/report`)", "GoWorkerLogic.reportCut(", `t("report.truncated")`, "details.open"} {
		if !strings.Contains(report, want) {
			t.Errorf("report.js lacks %s", want)
		}
	}
	if !strings.Contains(readFrontend(t, "app/views/task.js"), "syncTaskReport(task)") {
		t.Error("task detail does not keep the report in step")
	}
	index := readFrontend(t, "index.html")
	if !strings.Contains(index, `id="task-report"`) || !strings.Contains(index, `src="./app/views/report.js"`) {
		t.Error("index.html lacks the report section or its script")
	}
}

func TestCockpitPolishIsWired(t *testing.T) {
	tests := []struct {
		file string
		want []string
	}{
		// The roster loads with the first snapshot and follows the feed on every tab.
		{"app/views/hub.js", []string{"void loadRoster();", "$(\"cockpit-hub\").hidden = !paused"}},
		{"app/api.js", []string{"function loadRoster()", "currentMembers = data?.members", "void loadRoster();"}},
		// Agent lanes and Team cards share one compact token format.
		{"app/views/cockpit.js", []string{"function formatUsageTokens(", "tokens: formatUsageTokens(usage)", "lane.member ?? lane.profile", "alertActionButton(alert, action)", "mainAlertAction(alert)"}},
		{"app/views/team.js", []string{"formatUsageTokens(member?.usage_7d)"}},
	}
	for _, tt := range tests {
		src := readFrontend(t, tt.file)
		for _, want := range tt.want {
			if !strings.Contains(src, want) {
				t.Errorf("%s lacks %q", tt.file, want)
			}
		}
	}
	if strings.Contains(readFrontend(t, "app/api.js"), "refreshTeamLoad") {
		t.Error("the roster refresh must not be tied to the Team tab")
	}
}

//nolint:misspell // The assertions quote the Spanish catalog.
func TestAutonomyLogicHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	scriptBody := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const logic = require(process.argv[1]);
const catalog = vm.createContext({document: {addEventListener() {}}});
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), catalog);
const words = (lang, entry) => {
  vm.runInContext("language = " + JSON.stringify(lang), catalog);
  return logic.autonomyText(entry, vm.runInContext("t", catalog), (iso) => "on " + iso.slice(0, 10));
};
const row = (lang, kind, data, task_id = "t_1") => {
  const entry = logic.autonomyEntry({seq: 1, at: "2026-12-22T10:00:00Z", kind, task_id, data});
  return [words(lang, entry), ...entry.facts.map((fact) => words(lang, fact))];
};

const gate = {policy: "by_risk", facts: ["block secrets: private key in a.go"], judge: {verdict: "approve"}};
const cases = [
  ["approval_auto", {policy: "by_risk", outcome: "approve", facts: [], judge: {verdict: "approve"}},
    ["Approved automatically", "Reviewer's verdict: approve", "No rule was triggered."],
    ["Aprobado automáticamente", "Veredicto del revisor: aprobar", "No se activó ninguna regla."]],
  ["approval_auto", {...gate, outcome: "request_changes"},
    ["Changes requested automatically", "Reviewer's verdict: approve", "Blocked · secret in the change: private key in a.go"],
    ["Cambios pedidos automáticamente", "Veredicto del revisor: aprobar", "Bloquea · secreto en el cambio: private key en a.go"]],
  ["approval_forced", {actor: {kind: "operator"}, reason: "test key", facts: ["block diff.max_lines: 900 changed lines, more than 500"]},
    ["Approved over a rails block by you", "Reason given: test key", "Blocked · change too large: 900 changed lines, limit 500"],
    ["Aprobado pese al bloqueo de las reglas por ti", "Motivo dado: test key", "Bloquea · cambio demasiado grande: 900 líneas cambiadas, límite 500"]],
  ["review_revise", {step: "review", target: "implement", round: 1, max_rounds: 2, verdict: "changes", findings: "add tests"},
    ["review sent work back to implement (round 1 of 2)", "Reviewer's verdict: ask for changes", "add tests"],
    ["review devolvió el trabajo a implement (ronda 1 de 2)", "Veredicto del revisor: pedir cambios", "add tests"]],
  ["coordinator_woken", {n: 2}, ["Coordinator woken (wake 2)"], ["Coordinador activado (activación 2)"]],
  ["coordinator_budget_spent", {wakes: 3, max_wakes: 3}, ["Coordinator used all 3 wakes and waits for you"], ["El coordinador usó sus 3 activaciones y te espera"]],
  ["trigger_admitted", {trigger_id: "nightly", task_id: "t_1"}, ["Trigger nightly started a task"], ["El disparador nightly inició una tarea"]],
  ["trigger_skipped", {trigger_id: "nightly", reason: "max_open"},
    ["Trigger nightly did not start a task", "Too many of its tasks are open; it waits."],
    ["El disparador nightly no inició una tarea", "Tiene demasiadas tareas abiertas; queda en espera."]],
  ["trigger_error", {trigger_id: "nightly", reason: "source polling failed"},
    ["Trigger nightly failed", "source polling failed"], ["El disparador nightly falló", "source polling failed"]],
  ["budget_exhausted", {scope: "tasks_per_day", level: "project/repo", limit: 40, used: 40, resume_at: "2026-12-23T00:00:00Z"},
    ["Budget spent: daily tasks", "40 of 40 used", "Limit of project repo", "Resumes on 2026-12-23"],
    ["Presupuesto agotado: tareas diarias", "40 de 40 usados", "Límite del proyecto repo", "Se reanuda el on 2026-12-23"]],
  ["rail_blocked_admission", {reason: "paths_deny", detail: "rails block it", facts: ["block paths.deny: .env matches .env"], trigger_id: "issues", item: "42"},
    ["The rails blocked new work", "Trigger issues, item 42", "It declares a forbidden path.", "Blocked · forbidden path: .env matches .env"],
    ["Las reglas bloquearon un trabajo nuevo", "Disparador issues, elemento 42", "Declara una ruta prohibida.", "Bloquea · ruta prohibida: .env coincide con .env"]],
  ["rail_blocked_admission", {reason: "frozen", detail: "project is frozen", workflow: "fix", project: "repo"},
    ["The rails blocked new work", "fix on repo", "frozen", "project is frozen"],
    ["Las reglas bloquearon un trabajo nuevo", "fix en repo", "frozen", "project is frozen"]],
  ["autonomy_paused", {by: "operator", why: "release"}, ["Automatic actions paused by you", "release"], ["Acciones automáticas pausadas por ti", "release"]],
  ["autonomy_resumed", {}, ["Automatic actions resumed by you"], ["Acciones automáticas reanudadas por ti"]],
];
for (const [kind, data, en, es] of cases) {
  assert.deepEqual(row("en", kind, data), en, kind);
  assert.deepEqual(row("es", kind, data), es, kind);
}

const by = (lang, actor) => words(lang, {key: "events.by", params: {who: logic.who(actor)}});
for (const [actor, en, es] of [
  [{kind: "operator"}, "by you", "por ti"],
  [{kind: "token", name: "bot"}, "by the external agent bot", "por el agente externo bot"],
  [{kind: "agent", name: "t_0001"}, "by the agent of t_0001", "por el agente de t_0001"],
  [{kind: "auto"}, "by the automatic rules", "por las reglas automáticas"],
  ["recovery", "by recovery", "por recovery"],
]) assert.deepEqual([by("en", actor), by("es", actor)], [en, es]);

// A hub event names its task in its data; other events are not listed.
assert.equal(logic.autonomyEntry({kind: "trigger_admitted", task_id: null, data: {task_id: "t_4"}}).taskId, "t_4");
assert.equal(logic.autonomyEntry({kind: "budget_exhausted", task_id: null}).taskId, null);
assert.equal(logic.autonomyEntry({kind: "trigger_fired", data: {}}), null);

const fact = (text) => words("es", logic.factEntry(text));
assert.equal(fact("require paths.require_approval: ci/a.yml matches ci/**"), "Requiere una persona · ruta protegida: ci/a.yml coincide con ci/**");
assert.equal(fact("elevated dependencies: go.mod"), "Más riesgo · cambian las dependencias: go.mod");

// Reasons are worded by their code; without a known one the daemon's text stays.
const why = (lang, reason, code) => words(lang, logic.riskEntries({reasons: [reason], codes: code ? [code] : undefined})[0]);
const reasons = [
  ["rail_blocked", "block secrets: private key in a.go", "Bloquea · secreto en el cambio: private key en a.go"],
  ["rails_require", "require paths.require_approval: ci/a.yml matches ci/**", "Requiere una persona · ruta protegida: ci/a.yml coincide con ci/**"],
  ["elevated_risk", "elevated dependencies: go.mod", "Más riesgo · cambian las dependencias: go.mod"],
  ["judge_needs_human", "any sentence", "El revisor quiere que decida una persona."],
  ["judge_needs_human", "any sentence: touches auth", "El revisor quiere que decida una persona: touches auth"],
  ["judge_verdict", 'any sentence "changes"', "El veredicto del revisor es pedir cambios, no aprobar."],
  ["judge_verdict", "any sentence", "El revisor no dio veredicto."],
  ["policy_always", "any", "La política siempre pide una persona."],
  ["check_not_passed", "any", "Ninguna comprobación pasó sobre el trabajo revisado."],
  ["unconfined", "any", "Nadie lo revisó y el agente trabajó sin aislamiento."],
  ["autonomy_paused", "any", "Las aprobaciones automáticas están en pausa, así que decide una persona."],
  ["new_code", "the daemon says so", "the daemon says so"],
  [undefined, "the judge asks for a person", "the judge asks for a person"],
];
for (const [code, reason, es] of reasons) assert.equal(why("es", reason, code), es, code);

// A budget pause resumes by itself: it is not waiting for the operator.
const paused = {status: "paused", reason: "budget", resume_at: "2026-12-23T00:00:00Z"};
assert.equal(logic.taskStatus(paused), "paused_budget");
assert.equal(logic.taskStopBanner(paused, 0).kind, "paused_budget");
assert.equal(logic.taskStopBanner(paused, 0).resumeAt, "2026-12-23T00:00:00Z");
assert.equal(logic.boardColumns([paused]).waiting.length, 0);

const now = Date.parse("2026-12-22T12:00:00Z");
const task = (id, extra) => ({id, inputs: {summary: "Work " + id}, ...extra});
const tasks = [
  task("t_1", {source: "operator"}), task("t_2", {source: "trigger/nightly"}), task("t_3", {source: "agent", parent_id: "t_1"}),
  task("t_4", {source: "agent"}), task("t_5", {source: "trigger/nightly"}), task("t_6", {source: "operator"}), task("t_7", {}),
  task("t_8", {source: "token/bot"}), task("t_9", {source: "recovery", parent_id: "t_1"}),
];
const queued = (hoursAgo) => [{kind: "queued", at: new Date(now - hoursAgo * 3600000).toISOString()}];
const eventsByTask = new Map([["t_1", queued(1)], ["t_2", queued(2)], ["t_3", queued(1)], ["t_4", queued(3)], ["t_5", queued(1)], ["t_6", queued(9)], ["t_8", queued(1)], ["t_9", queued(4)]]);
const taken = logic.intake({tasks, eventsByTask, nowMs: now, windowMs: 6 * 3600000, latest: 1});
assert.equal(taken.total, 7);
assert.deepEqual(taken.groups.map((g) => [g.kind, g.name, g.count, g.latest.map((l) => l.id)]), [
  ["you", "", 2, ["t_1"]], ["trigger", "nightly", 2, ["t_5"]], ["coordinator", "t_1", 1, ["t_3"]], ["token", "bot", 1, ["t_8"]], ["agent", "", 1, ["t_4"]],
]);
assert.equal(taken.groups[0].latest[0].title, "Work t_1");

const approval = (reason, code, text) => ({kind: "approval", task_id: "t_1", reason, risk: {reasons: [text], codes: [code]}, next_actions: []});
const inbox = {items: [
  approval("rail_blocked", "rail_blocked", "block paths.deny: .env matches .env"),
  approval("", "judge_needs_human", "any sentence"),
  approval("", "policy_always", "any"),
  {kind: "budget", task_id: "t_2", reason: "", resume_at: "2026-12-23T00:00:00Z", next_actions: ["goworker cancel t_2"]},
  {kind: "mystery", task_id: "t_3", next_actions: []},
]};
const alerts = logic.cockpitAlerts({inbox, tasks: [], autonomy: {by: "operator", why: "release"}});
assert.deepEqual(alerts.map((a) => a.kind), ["autonomy_paused", "rail_blocked", "needs_human", "approval", "budget", "other"]);
assert.equal(alerts[0].reason, "release");
assert.deepEqual(alerts[0].actions.map((x) => [x.kind, x.labelKey]), [["autonomy_resume", "autonomy.resume"]]);
assert.equal(alerts[1].reason, "");
assert.deepEqual([alerts[4].resumeAt, alerts[4].actions.map((x) => x.kind)], ["2026-12-23T00:00:00Z", ["cancel"]]);
assert.equal(words("en", alerts[1].facts[0]), "Blocked · forbidden path: .env matches .env");
// The daemon's own item has no task, is not repeated, and offers its command.
const own = logic.cockpitAlerts({inbox: {items: [{kind: "autonomy_paused", task_id: "", reason: "release", next_actions: ["goworker autonomy resume"]}]}, autonomy: {by: "operator"}});
assert.deepEqual(own.map((x) => [x.kind, x.taskId, x.reason, x.actions.map((y) => y.kind)]), [["autonomy_paused", "", "release", ["autonomy_resume"]]]);
// A trigger that stopped working names its workflow and leads to its form.
const stopped = logic.cockpitAlerts({inbox: {items: [{kind: "trigger", task_id: "", trigger_id: "mail", workflow: "review", reason: "no network", next_actions: ["goworker triggers log mail"]}]}});
assert.deepEqual(stopped.map((x) => [x.kind, x.tone, x.params, x.reason, x.actions.map((y) => y.kind)]), [["trigger", "red", {id: "mail", workflow: "review"}, "no network", ["trigger"]]]);
// Any other autonomy command stays a command to copy.
assert.deepEqual(logic.alertActions({kind: "autonomy_paused", next_actions: ["goworker autonomy pause"]}).map((x) => x.kind), ["copy"]);
`
	logicPath, err := filepath.Abs(filepath.Join("frontend", "logic.js"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "-e", scriptBody, logicPath, filepath.Join(filepath.Dir(logicPath), "i18n.js"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("autonomy logic test failed: %v\n%s", err, out)
	}
}

func TestAutonomyVisibilityIsWired(t *testing.T) {
	html := readFrontend(t, "index.html")
	for _, id := range []string{"autonomy-chip", "cockpit-intake", "cockpit-log"} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("index.html has no %q", id)
		}
	}
	if !strings.Contains(readFrontend(t, "app/api.js"), "isAutonomyEvent") {
		t.Error("the feed does not keep the autonomy events")
	}
}

// TestFlowEditorTextsAreTranslated checks that both languages define the texts of the role selector.
func TestFlowEditorTextsAreTranslated(t *testing.T) {
	t.Parallel()
	got := catalogs(t)
	for _, lang := range []string{"en", "es"} {
		for _, key := range []string{
			"picker.roles",
			"picker.members",
			"picker.people.one",
			"picker.people.other",
			"workflows.step.role_nobody",
			"workflows.step.cross_provider_dropped",
		} {
			if got[lang][key] == "" {
				t.Errorf("%s does not define %q", lang, key)
			}
		}
	}
}

// TestAPIErrorCodesHaveTexts fails when a code of docs/API.md has neither a text in the catalog nor a
// place in unreachableCodes, so that the window never shows the daemon's English message unexplained.
func TestAPIErrorCodesHaveTexts(t *testing.T) {
	t.Parallel()
	// Codes that the window cannot get: it sends the operator token, never an agent or scoped token, and
	// it neither calls the agent tools, nor stops the daemon, nor sends a request that the router refuses.
	unreachableCodes := map[string]bool{
		"UNAUTHORIZED":         true, // agent bearer token on /agent/v1/
		"PERSON_REQUIRED":      true, // a scoped token on a route for a person
		"SHUTDOWN_UNAVAILABLE": true, // POST /shutdown
		"TOOL_DENIED":          true, // agent tools
		"TOOL_INVALID_INPUT":   true,
		"TOOL_NOT_FOUND":       true,
		"TOOL_TIMEOUT":         true,
	}
	data, err := os.ReadFile(filepath.Join("..", "docs", "API.md"))
	if err != nil {
		t.Fatal(err)
	}
	codes := regexp.MustCompile("(?m)^\\| `([A-Z_]+)` \\| \\d{3} \\|").FindAllStringSubmatch(string(data), -1)
	if len(codes) < 20 {
		t.Fatalf("docs/API.md lists %d error codes, want at least 20", len(codes))
	}
	got := catalogs(t)
	for _, code := range codes {
		name := code[1]
		for _, lang := range []string{"en", "es"} {
			_, has := got[lang]["errors."+name]
			switch {
			case unreachableCodes[name] && has:
				t.Errorf("%s: %s has a text but is listed as unreachable", lang, name)
			case !unreachableCodes[name] && !has:
				t.Errorf("%s: error code %s has no text in the catalog and is not in unreachableCodes", lang, name)
			}
		}
	}
}

// The daemon's own message follows the text only for the codes whose message says why.
func TestFormatAPIErrorKeepsDetailForSomeCodes(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	script := `
const assert = require("node:assert/strict");
const vm = require("node:vm");
const source = require("node:fs").readFileSync(process.argv[1], "utf8");
const start = source.indexOf("const DETAIL_CODES");
const end = source.indexOf("// errorText formats");
assert.ok(start >= 0 && end > start, "formatAPIError not found in ui.js");
const context = {
  has: (key) => key.startsWith("errors."),
  t: (key) => "TEXT[" + key + "]",
};
vm.createContext(context);
vm.runInContext(source.slice(start, end) + "\nthis.formatAPIError = formatAPIError;", context);
for (const [payload, status, want] of [
  [{code: "DELIVERY_FAILED", message: "merge conflicts in a.go"}, 409, "TEXT[errors.DELIVERY_FAILED] merge conflicts in a.go (DELIVERY_FAILED)"],
  [{code: "RAIL_BLOCKED", message: "rail max_changed_files blocked it"}, 409, "TEXT[errors.RAIL_BLOCKED] rail max_changed_files blocked it (RAIL_BLOCKED)"],
  [{code: "DELIVERY_FAILED"}, 409, "TEXT[errors.DELIVERY_FAILED] (DELIVERY_FAILED)"],
  [{code: "TRIGGER_PAUSED", message: "trigger t is paused"}, 409, "TEXT[errors.TRIGGER_PAUSED] (TRIGGER_PAUSED)"],
]) assert.equal(context.formatAPIError(payload, status), want);
`
	cmd := exec.CommandContext(t.Context(), node, "-e", script, filepath.Join("frontend", "app", "ui.js"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// The log of a failed task is the reason as the daemon sent it, so the lines and the log both show.
func TestTaskBannerLogIsTheRawReason(t *testing.T) {
	t.Parallel()
	task := readFrontend(t, "app/views/task.js")
	for _, want := range []string{
		"const rawReason = banner.reason || bannerReason;",
		`element("pre", "review-output", rawReason)`,
		"GoWorkerLogic.failedLines(banner.reason)",
	} {
		if !strings.Contains(task, want) {
			t.Errorf("task.js lacks %s", want)
		}
	}
	if strings.Contains(task, `element("pre", "review-output", bannerReason)`) {
		t.Error("the log block prints the translated text instead of the raw reason")
	}
}
