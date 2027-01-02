package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTeamMemberRow(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, calls } = makeWindow();
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), teamConfigLoaded: true, currentTeam: null,
  currentSnapshot: { tasks: [] }, currentConfig: {
    team: { sam: { role: "Reviewer", description: "Reads changes." } },
    profiles: { sam: { adapter: "codex", access: "read_only" } },
  },
  roleLabel: String, icon: name => name, openTask: id => calls.push(id), setTab: tab => calls.push(tab),
  waitingMembers: () => new Map([["sam", [{ id: "one" }]]]),
});
load(context, ...process.argv.slice(2));
const grid = $("team-grid");
grid.querySelectorAll = () => [];
vm.runInContext("teamWork = []; renderTeam()", context);
const row = grid.children[0];
assert.equal(row.dataset.member, "sam");
assert.deepEqual(row.children.map(n => n.className), [
  "member-identity", "member-status", "member-about", "member-foot",
]);
const [identity, status, results, foot] = row.children;
const [facts, edit] = foot.children;
assert.deepEqual(identity.children[1].children.map(n => n.textContent), ["sam", "Reviewer"]);
assert.equal(facts.children[1].textContent, "team.permission.read_only");
assert.equal(row.dataset.role, "reviewer");
assert.equal(results.textContent, "Reads changes.", "a member without results says what it is for");
const [live, waits] = status.children;
assert.equal(live.tag, "p");
assert.equal(waits.hidden, false);
assert.equal(results.tag, "p");
assert.deepEqual([waits, edit].map(n => n.type), ["button", "button"]);
assert.equal(edit.dataset.editMember, "sam");
assert.match(edit.attributes["aria-label"], /sam/);
waits.onclick();
context.memberWaits([{ id: "one" }, { id: "two" }]).onclick();
assert.deepEqual(calls, ["one", "work"]);
assert.equal(context.memberWaits().hidden, true);
`, "logic.js", "app/ui.js", "app/views/team.js", "app/views/team_work.js")
}

func TestTeamActivityLabels(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, calls } = makeWindow();
Object.assign(context, { icon: name => name, openTask: id => calls.push(id) });
context.document.addEventListener = () => {};
load(context, ...process.argv.slice(1));
for (const [state, en, es, icon, tone, taskId] of [
  ["working", "Working", "Trabajando", "start", "blue", "t1"],
  ["paused", "Paused", "En pausa", "pause", "amber", "t2"],
  ["coordinating", "Coordinating", "Coordinando", "parallel", "blue", "t3"],
  ["queued", "1 task pending", "1 tarea pendiente", "schedule", "neutral"],
  ["idle", "Free", "Libre", "done", "neutral"],
]) {
  const activity = { state, taskId, title: "Fix login", queued: 1 };
  vm.runInContext('language = "en"', context);
  const node = context.memberActivityNode(activity);
  assert.equal(node.dataset.state, state);
  assert.ok(node.className.split(" ").includes("tone-" + tone));
  const [glyph, word] = node.children;
  assert.equal(glyph.attributes["aria-hidden"], "true");
  assert.equal(glyph.children[0], icon);
  assert.equal(word.textContent, en);
  vm.runInContext('language = "es"', context);
  assert.equal(context.memberActivityNode(activity).children[1].textContent, es);
  assert.equal(node.tag, taskId ? "button" : "p");
  if (taskId) {
    assert.match(node.title, /Fix login/);
    node.onclick();
    assert.equal(calls.pop(), taskId);
  }
}
`, "i18n.js", "app/ui.js", "app/views/team.js")
}

func TestTeamPhoneLayout(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const css = fs.readFileSync(process.argv[1], "utf8");
assert.match(css, /\.team-panel :is\(button, select\)\s*\{[^}]*min-height: var\(--team-target\)/);
assert.match(css, /@media \(max-width: 520px\)\s*\{\s*\.team-panel\s*\{[^}]*--team-target: 44px/);
assert.match(css, /\.team-grid\s*\{[^}]*auto-fill, minmax\(min\(100%, 272px\), 1fr\)/);
`, "style.css")
}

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
const profile = { adapter: "claude", model: "sonnet", effort: "max", alternates: [{ adapter: "codex", model: "gpt" }], adapter_strategy: "rotate", access: "read_only", network: true,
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

func TestMemberModelPicker(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
const logic = require(process.argv[1]);
const requests = [];
const provider = {adapter: "codex", model: "old", models: ["old", "second"]};
Object.assign(context, {
  GoWorkerLogic: logic, teamDrawerState: {effort: "", providers: [provider]},
  request: (url) => new Promise((resolve) => requests.push({url, resolve})),
});
load(context, ...process.argv.slice(2));
const fields = context.memberModelFields(provider, true);
const [choices, status, controls] = fields.children;
const [first, manual] = choices.children[0].children;
const settle = () => new Promise(setImmediate);
(async () => {
  assert.equal(manual.hidden, false);
  assert.equal(manual.value, "old");
  assert.equal(requests[0].url, "./models/codex");
  requests[0].resolve({providers: [{id: "codex", state: "ok", models: [{id: "current", name: "Current"}]}]});
  await settle();
  assert.equal(manual.hidden, true);
  assert.equal(first.hidden, false);
  assert.deepEqual(first.children.map(o => [o.value, o.textContent]), [
    ["current", "Current (current)"], ["old", 'team.models.missing{"id":"old"}'],
  ]);
  assert.equal(first.value, "old");
  const second = choices.children[1].children[0];
  assert.equal(second.value, "second");
  assert.ok(second.children.every(option => option.value !== ""));
  first.value = "current";
  first.onchange();
  assert.deepEqual(provider.models, ["current", "second"]);

  controls.children[1].onclick();
  const pending = choices.children[2].children[0];
  assert.equal(pending.value, "");
  assert.equal(pending.children[0].disabled, true);
  assert.equal(pending.children[0].textContent, "team.models.choose");
  choices.children[2].children[2].onclick();
  choices.children[1].children[2].onclick();
  assert.equal(choices.children[0].children[0].children[0].textContent, "team.field.model_default");
  controls.children[1].onclick();
  const [remaining, fallbackInput] = choices.children[0].children;
  const [, secondInput] = choices.children[1].children;
  secondInput.value = "second";
  secondInput.oninput();

  controls.children[0].onclick();
  assert.equal(requests[1].url, "./models/codex?refresh=1");
  requests[1].resolve({providers: [{id: "codex", state: "signed_out", models: []}]});
  await settle();
  assert.equal(status.textContent, "team.models.signed_out");
  assert.equal(remaining.hidden, true);
  assert.equal(fallbackInput.hidden, false);
  assert.equal(fallbackInput.value, "current");
  fallbackInput.value = "manual";
  fallbackInput.oninput();
  assert.deepEqual(provider.models, ["manual", "second"]);

  const config = { team: { ada: {} }, profiles: { ada: { adapter: "codex", models: ["old", "second"], model_strategy: "rotate" } } };
  const edit = { originalName: "ada", adapter: "codex", alternates: [], models: provider.models };
  const next = logic.applyMemberEdit(config, edit);
  assert.deepEqual(next.profiles.ada.models, ["manual", "second"]);
  assert.equal(next.profiles.ada.model_strategy, "rotate");
  assert.equal(next.profiles.ada.model, undefined);
  const switched = logic.applyMemberEdit(config, {...edit, adapter: "claude", model: "one", models: undefined});
  assert.equal(switched.profiles.ada.models, undefined);
  assert.equal(switched.profiles.ada.model, "one");
  assert.equal(switched.profiles.ada.model_strategy, undefined);
})().catch((error) => { console.error(error); process.exitCode = 1; });
`, "logic.js", "app/ui.js", "app/views/team.js")
}

func TestMemberEffortPicker(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const logic = require(process.argv[1]);
const levels = (...names) => names.map((effort) => ({ effort }));
const provider = { adapter: "codex", model: "" };
const state = { effort: "max", providers: [provider] };
let answer;
Object.assign(context, { GoWorkerLogic: logic, teamDrawerState: state, request: () => new Promise((resolve) => { answer = resolve; }) });
load(context, ...process.argv.slice(2));
const select = $("member-effort");
const offered = () => select.children.map((option) => option.value);
const fields = context.memberModelFields(provider, true);
context.renderEfforts();
assert.deepEqual(offered(), ["", "low", "medium", "high", "xhigh", "max"], "without a list every effort is offered");
(async () => {
  answer({ providers: [{ id: "codex", state: "ok", models: [
    { id: "small", name: "Small", supported_reasoning_levels: levels("low", "high", "ultra"), default_reasoning_level: "low" },
    { id: "other", name: "Other", supported_reasoning_levels: levels("high", "max") },
    { id: "silent", name: "Silent" },
  ] }] });
  await new Promise(setImmediate);
  const model = fields.children[0].children[0].children[0];
  model.value = "small";
  model.onchange();
  assert.deepEqual(offered(), ["", "low", "high", "max"]);
  assert.equal(select.value, "max", "a saved effort stays chosen");
  assert.equal(select.children.at(-1).textContent, 'team.effort.missing{"effort":"team.effort.max"}');
  assert.deepEqual(select.children.filter((option) => option.disabled).map((option) => option.value), ["max"], "it cannot be chosen again");
  assert.equal(select.children[0].textContent, 'team.effort.default_named{"effort":"team.effort.low"}');
  select.value = "high";
  select.onchange();
  assert.equal(state.effort, "high");
  model.value = "silent";
  model.onchange();
  assert.equal(offered().length, 6, "a model that does not say accepts all");
  assert.equal(select.value, "high");

  const catalogs = new Map([["codex", [{ id: "a", supported_reasoning_levels: levels("low", "high") }]], ["claude", [{ id: "b", supported_reasoning_levels: levels("high", "max") }]]]);
  assert.deepEqual(logic.memberEfforts([{ adapter: "codex", model: "a" }, { adapter: "claude", model: "b" }], catalogs), { offered: ["high"], byDefault: "" });
  catalogs.get("codex").push({ id: "old", supported_reasoning_levels: levels("low") });
  const primary = { adapter: "codex", model: "a", models: ["a", "old"] };
  assert.deepEqual(logic.memberEfforts([primary], catalogs).offered, ["low"]);
  assert.deepEqual(logic.memberEfforts([primary, { adapter: "claude", model: "b" }], catalogs).offered, ["high"], "with a second provider the old list does not run");

  const only = (effort) => ({ providers: [{ id: "codex", state: "ok", models: [{ id: "small", name: "Small", supported_reasoning_levels: levels(effort) }] }] });
  provider.model = "small";
  context.memberModelFields(provider, true);
  const answerOld = answer;
  context.memberModelFields(provider, true);
  answer(only("high"));
  await new Promise(setImmediate);
  assert.deepEqual(offered(), ["", "high"]);
  answerOld(only("low"));
  await new Promise(setImmediate);
  context.renderEfforts();
  assert.deepEqual(offered(), ["", "high"], "the answer of a picker that is gone changes nothing");

  const config = { team: { ada: {} }, profiles: { ada: { adapter: "codex", effort: "low" } } };
  const edited = (effort) => logic.applyMemberEdit(config, { originalName: "ada", effort }).profiles.ada.effort;
  assert.deepEqual([edited("high"), edited(""), edited(undefined)], ["high", undefined, "low"]);
  assert.equal(logic.memberFieldForPath("profiles.ada.effort", "ada", "ada"), "effort");
})().catch((error) => { console.error(error); process.exitCode = 1; });
`, "logic.js", "app/ui.js", "app/views/team.js")
}

// An edit cannot save an effort that the new model does not accept, but a pair saved before stays.
func TestMemberEffortConflict(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, focused } = makeWindow();
const logic = require(process.argv[1]);
const radios = {}, sent = [];
class RequestError extends Error {}
Object.assign(context, { GoWorkerLogic: logic, currentConfigRevision: "r1", pendingAuthorityPublish: null, RequestError, post: JSON.parse,
  request: async (_, body) => { sent.push(body.config.profiles.ada); return {}; } });
load(context, ...process.argv.slice(2));
Object.assign(context, { renderProviders() {}, refreshDrawerChips() {}, ensureAdapterOption() {}, populateIsolationOptions() {}, finishTeamSave() {},
  showMemberRole() {}, copyRoleShare: () => null, memberDraft: () => "",
  setRadioValue: (name, value, fallback) => { radios[name] = value || fallback; }, selectedRadioValue: (name) => radios[name] });
vm.runInContext('modelCatalogs.set("codex", ' + JSON.stringify([
  { id: "big", supported_reasoning_levels: [{ effort: "low" }, { effort: "high" }] },
  { id: "small", supported_reasoning_levels: [{ effort: "low" }] },
  { id: "tiny", supported_reasoning_levels: [{ effort: "low" }] },
]) + ')', context);
const open = (profile) => {
  context.currentConfig = { team: { ada: { role: "Dev" } }, profiles: { ada: { adapter: "codex", ...profile } } };
  context.teamDrawerState = { isNew: false, memberName: "ada" };
  context.populateDrawerFromConfig();
  return context.teamDrawerState;
};
const save = async () => {
  const before = sent.length;
  await context.submitTeamDrawer({ preventDefault() {} });
  return sent.length > before ? sent.at(-1) : null;
};
(async () => {
  let state = open({ model: "big" });
  state.effort = "high";
  state.providers[0].model = "small";
  assert.equal(await save(), null, "the new pair is not sent");
  assert.equal($("error-member-effort").textContent, "team.effort.unsupported");
  assert.equal($("error-member-effort").hidden, false);
  assert.equal($("member-advanced").open, true);
  assert.equal(focused.at(-1), $("member-effort"));
  state.effort = "low";
  assert.equal((await save()).effort, "low");
  state.effort = "";
  assert.equal((await save()).effort, undefined, "the agent default is always accepted");

  state = open({ model: "big", effort: "high" });
  state.providers[0].model = "small";
  assert.equal(await save(), null, "a saved effort does not follow to a model that rejects it");

  state = open({ model: "small", effort: "high" });
  $("member-instructions").value = "Be brief.";
  const kept = await save();
  assert.deepEqual([kept.model, kept.effort, kept.instructions], ["small", "high", "Be brief."], "a saved pair stays");
  state.effort = "max";
  assert.equal(await save(), null, "another effort that it rejects is new");

  state = open({ models: ["small", "big"], effort: "high" });
  state.providers[0].models.reverse();
  state.providers[0].model = "big";
  assert.deepEqual((await save()).models, ["big", "small"], "a new order adds no pair");
  state.providers[0].models.push("tiny");
  assert.equal(await save(), null, "one more model that rejects it does");
})().catch((error) => { console.error(error); process.exitCode = 1; });
`, "logic.js", "app/views/team.js")
}

func TestMemberModelReplacesListForSameAdapter(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const config = { team: { ada: {} }, profiles: { ada: {
  adapter: "codex", models: ["a", "b"], model_strategy: "rotate",
} } };
for (const [model, want] of [["c", { model: "c" }], ["", {}]]) {
  const next = logic.applyMemberEdit(config, {
    originalName: "ada", adapter: "codex", alternates: [], model, models: undefined,
  });
  assert.deepEqual(next.profiles.ada, { adapter: "codex", ...want });
}
`, "logic.js")
}
