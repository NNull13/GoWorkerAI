package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTeamAfterEmptyStart(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
Object.assign(context, {
  GoWorkerLogic: logic, teamConfigLoaded: true, currentTeam: { members: [] }, currentSnapshot: { tasks: [] },
  currentConfig: logic.starterManifest({ start: "empty", projects: [{ root: "/work/shop", name: "shop" }] }),
  renderTeamWork() {}, waitingMembers: () => new Map(),
});
$("team-grid").querySelectorAll = () => [];
load(context, process.argv[2]);
vm.runInContext("renderTeam();", context);
assert.equal($("team-empty").hidden, false);
assert.equal($("team-no-config").hidden, true);
assert.equal($("team-grid").hidden, false);
`, "logic.js", "app/views/team.js")
}

// Duplicating a member opens the same form as a new one, saves nothing until Save, and leaves the original alone.
func TestDuplicateMember(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, focused } = makeWindow();
const logic = require(process.argv[1]);
const profile = { adapter: "claude", model: "sonnet", alternates: [{ adapter: "codex", model: "gpt" }], adapter_strategy: "rotate", access: "read_only", network: true,
  instructions: "Read it all.", tools: ["search", "tracker.read"], skills: ["go"], timeout: "1h0m0s", isolation: "none", max_turns: 9, max_continues: 1 };
const config = {
  tools: [{ name: "search", kind: "script" }, { name: "tracker", kind: "mcp" }],
  profiles: { "reviewer-profile": profile, "reviewer-2": { adapter: "fake", access: "read_only" } },
  team: { reviewer: { profile: "reviewer-profile", role: "Reviewer", description: "Reads the change.", max_parallel: 2 } },
  workflows: { implement: { steps: [{ id: "review", type: "agent", role: "Reviewer" }] } },
};
const before = structuredClone(config);
const radios = {}, sent = [], discards = [];
let changed = false;
class RequestError extends Error { constructor(payload) { super(); this.payload = payload; } }
Object.assign(context, { GoWorkerLogic: logic, currentConfig: config, currentConfigRevision: "r1", teamDrawerState: null, pendingAuthorityPublish: null, RequestError,
  joinNames: (names) => names.join("+"), post: JSON.parse, renderAuthorityChanges() {}, initConnections() {}, initSkills() {}, guardDrawer() {},
  askToDiscard: (discard) => discards.push(discard),
  request: async (_, body) => { sent.push(body); throw new RequestError({ code: "AUTHORITY_CONFIRMATION" }); } });
load(context, ...process.argv.slice(2));
Object.assign(context, { renderProviders() {}, refreshDrawerChips() {}, ensureAdapterOption() {}, populateIsolationOptions: (value) => { $("member-isolation").value = value; },
  setRadioValue: (name, value, fallback) => { radios[name] = value || fallback; }, selectedRadioValue: (name) => radios[name],
  memberDraft: () => "", isMemberChanged: () => changed });
for (const id of ["team-drawer", "team-authority-dialog"]) $(id).showModal = () => { $(id).open = true; };
for (const id of ["team-drawer-form", "member-provider-group", "team-grid"]) $(id).querySelectorAll = () => [];
const pressed = new context.FakeNode("the role");
$("member-roles").querySelector = () => pressed;
$("member-name").select = () => { $("member-name").selected = true; };
const run = (source) => vm.runInContext(source, context);
const save = () => run("submitTeamDrawer({ preventDefault() {} })");
const duplicate = () => $("team-drawer-duplicate").dispatchEvent({ type: "click" });
(async () => {
  run("initTeamView()");
  run("openTeamDrawer(null, null)");
  assert.equal($("team-drawer-duplicate").hidden, true, "a member that is not saved has nothing to duplicate");
  run('openTeamDrawer("reviewer", $("edit"))');
  assert.equal($("team-drawer-duplicate").hidden, false);
  assert.equal($("member-role-shared").textContent, "", "an original says nothing about sharing");

  changed = true;
  duplicate();
  assert.equal(run("teamDrawerState.isNew"), false, "unsaved changes ask first");
  changed = false;
  discards[0]();
  assert.equal($("team-drawer-title").textContent, 'team.drawer.duplicate_title{"name":"reviewer"}');
  assert.equal($("team-drawer-duplicate").hidden, true);
  assert.equal($("member-name").value, "reviewer-2");
  assert.equal($("member-name-wrap").hidden, false);
  assert.equal(focused.at(-1), $("member-name"));
  assert.equal($("member-name").selected, true);
  assert.equal($("member-workflow-row").hidden, true, "a copy brings no workflow");
  assert.match($("member-role-shared").textContent, /role_shared.free.*reviewer/);
  assert.equal(sent.length, 0, "nothing is saved yet");

  await save();
  assert.equal(sent.length, 1);
  assert.equal(sent[0].confirm, false);
  assert.equal($("team-authority-dialog").open, true, "it asks for the same confirmation as a new member");
  const next = sent[0].config;
  // The name is free in the team, but another profile has it.
  assert.deepEqual(next.team["reviewer-2"], { ...before.team.reviewer, profile: "reviewer-2-2" });
  assert.deepEqual(next.profiles["reviewer-2-2"], { ...profile, timeout: "1h" });
  delete next.team["reviewer-2"];
  delete next.profiles["reviewer-2-2"];
  assert.deepEqual(next, before, "the rest stays as it was");
  assert.deepEqual(config, before);

  $("member-name").value = "reviewer";
  await save();
  assert.match($("error-member-name").textContent, /name_taken/);
  $("member-name").value = "reviewer-2";
  radios.access = "edit_and_run";
  $("team-drawer-form").dispatchEvent({ type: "change" });
  assert.match($("member-role-shared").textContent, /role_shared.edits.*implement/);
  await save();
  assert.equal(sent.length, 1, "a copy that would break a workflow is not sent");
  assert.equal(focused.at(-1), pressed);
  $("member-role").value = "Second reader";
  await save();
  assert.equal(sent.length, 2, "with a role of its own it is");
  assert.equal(sent[1].config.team["reviewer-2"].role, "Second reader");
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/views/member_role.js", "app/views/team.js")
}

func TestCopyNames(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
for (const [name, taken, want] of [
  ["reviewer", [], "reviewer-2"],
  ["reviewer", ["reviewer-2"], "reviewer-3"],
  ["reviewer-2", ["reviewer"], "reviewer-3"],
  ["reviewer-2", [], "reviewer-3"],
  ["implementer-claude", [], "implementer-claude-2"],
  ["a".repeat(32), [], "a".repeat(28) + "-2"],
  ["a".repeat(27) + "-bcde", [], "a".repeat(27) + "-2"],
]) {
  const team = Object.fromEntries([name, ...taken].map((id) => [id, {}]));
  assert.equal(logic.copyName({ team }, name), want, name + " with " + taken);
}
`, "logic.js")
}

// What the form says about sharing a role follows what the daemon accepts and what a step of the role needs.
func TestSharedRole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	frontend, err := filepath.Abs("frontend")
	if err != nil {
		t.Fatal(err)
	}
	relativeDir, err := filepath.Rel(frontend, dir)
	if err != nil {
		t.Fatal(err)
	}
	runNode(t, `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const logic = require(process.argv[1]);
const dir = process.argv[2];
const config = {
  apiVersion: "goworker/v1",
  projects: { shop: { root: "/work/shop", base_branch: "main", check: { argv: ["make", "test"] } } },
  tools: [{ name: "task.submit", kind: "hub", workflows: ["implement"], max_children: 3 }],
  profiles: {
    maker: { adapter: "codex", access: "edit_and_run" }, reader: { adapter: "claude", access: "read_only" }, lead: { adapter: "claude", access: "read_only", tools: ["task.submit"] },
  },
  team: {
    maker: { profile: "maker", role: "Implementer", description: "Makes it." }, reader: { profile: "reader", role: "Reviewer", description: "Reads it." },
    lead: { profile: "lead", role: "Coordinator", description: "Splits it." },
  },
  workflows: {
    implement: { projects: ["shop"], steps: [
      { id: "implement", type: "agent", role: "Implementer", check: true },
      { id: "review", type: "agent", role: "Reviewer", cross_provider: true },
      { id: "approve", type: "approval", of: ["implement", "review"] },
    ] },
    goal: { projects: ["shop"], steps: [{ id: "lead", type: "agent", role: "Coordinator" }, { id: "accept", type: "approval", of: ["lead"] }] },
  },
};
for (const [name, source, change, problem, workflows] of [
  ["same", "maker", {}, "", []],
  ["same-reader", "reader", {}, "", []],
  ["same-lead", "lead", {}, "", []],
  ["reads", "maker", { access: "read_only" }, "read_only", ["implement"]],
  ["edits", "reader", { access: "edit" }, "edits", ["implement"]],
  ["alone", "lead", { tools: [] }, "submit", ["goal"]],
  ["unreviewed", "maker", { adapter: "claude" }, "provider", ["implement"]],
  ["own-role", "maker", { adapter: "claude", access: "read_only", role: "Helper" }, "", []],
]) {
  const { adapter, access, tools = [] } = config.profiles[source];
  const copy = { role: config.team[source].role, adapter, access, tools, ...change };
  const share = logic.sharedRole(config, { ...copy, adapters: [copy.adapter] });
  assert.deepEqual([share.problem, share.workflows], [problem, workflows], name);
  assert.deepEqual(share.names, copy.role === "Helper" ? [] : [source], name);
  const next = logic.applyMemberEdit(config, { ...copy, isNew: true, name: "copy", source: { member: config.team[source], profile: config.profiles[source] } });
  fs.writeFileSync(path.join(dir, name + ".yaml"), logic.toYAML(next));
}
// An editor on a path of a decision is reviewed too, unless an editor that always runs comes after it.
const agent = (id, role) => ({ id, type: "agent", role });
const decision = { id: "size", type: "decision", paths: [
  { name: "small", rules: [{ field: "files", is: "starts_with", value: "docs/" }], steps: [agent("small", "Implementer")] },
], else: { steps: [agent("big", "Implementer")] } };
const review = { ...agent("review", "Reviewer"), cross_provider: true };
for (const [name, between, problem] of [["decided", [], "provider"], ["covered", [agent("polish", "Polisher")], ""]]) {
  const flow = structuredClone(config);
  flow.team.polisher = { profile: "maker", role: "Polisher", description: "Finishes it." };
  flow.workflows.implement.steps = [decision, ...between, review, { id: "approve", type: "approval", of: ["review"] }];
  const copy = { role: "Implementer", adapter: "claude", access: "edit_and_run", tools: [] };
  assert.equal(logic.sharedRole(flow, { ...copy, adapters: [copy.adapter] }).problem, problem, name);
  const next = logic.applyMemberEdit(flow, { ...copy, isNew: true, name: "copy", source: { member: flow.team.maker, profile: flow.profiles.maker } });
  fs.writeFileSync(path.join(dir, name + ".yaml"), logic.toYAML(next));
}
`, "logic.js", relativeDir)

	binary := buildGoworker(t)
	for _, tt := range []struct{ name, wantRefused string }{
		{name: "same"}, {name: "same-reader"}, {name: "same-lead"}, {name: "own-role"}, {name: "covered"},
		{name: "decided", wantRefused: `no cross-provider reviewer for member "copy"`},
		{name: "reads", wantRefused: `it needs "edit"`},
		{name: "unreviewed", wantRefused: `no cross-provider reviewer for member "copy"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := exec.CommandContext(t.Context(), binary, "config", "validate", filepath.Join(dir, tt.name+".yaml")).CombinedOutput()
			if (err != nil) != (tt.wantRefused != "") || !strings.Contains(string(out), tt.wantRefused) {
				t.Errorf("config validate = %v, want refused %q: %s", err, tt.wantRefused, out)
			}
		})
	}
}
