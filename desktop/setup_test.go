package main

import "testing"

// A setup goes from one team to another without what is personal.
func TestSetupFile(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context } = makeWindow();
context.GoWorkerLogic = require(process.argv[1]);
context.document.addEventListener = () => {};
context.structuredClone = (value) => value === undefined ? undefined : vm.runInContext("(text) => JSON.parse(text)", context)(JSON.stringify(value));
load(context, ...process.argv.slice(2));
const same = (got, want, note = "differs") => assert.deepEqual(JSON.parse(JSON.stringify(got)), want, note);

const ana = {
  language: "es", executables: { codex: "/Users/ana/codex" }, webhooks: { reach: "computer" }, max_slots: 3, rails: { approval: { policy: "always" } },
  projects: { shop: { root: "/Users/ana/shop", check: { argv: ["npm", "test"] } }, site: { root: "/Users/ana/site" } },
  profiles: { dev: { adapter: "codex", tools: ["mail", "docs.read", "tax"], skills: ["tone"] } },
  team: { dev: { profile: "dev", role: "Implementer" } }, skills: { tone: { description: "x", files: [] } },
  tools: [
    { name: "mail", kind: "mail", address: "ana@x.com", recipients: ["b@x.com"], server: "s:1", credential: "secret:mail" },
    { name: "docs", kind: "mcp", command: "/Users/ana/bin/npx", args: ["docs"], env: { KEY: "secret:docs" }, expose: ["read"] },
    { name: "tax", kind: "code", source: 'os.Getenv("TAX_KEY")' },
  ],
  workflows: { fix: { projects: ["shop", "site"], steps: [] } },
  triggers: { night: { source: "schedule", project: "site", target: { workflow: "fix" } }, inbox: { source: "mail", mail: { address: "ana@x.com" } } },
};
const before = JSON.stringify(ana);
const file = JSON.stringify(context.setupOf(ana));
assert.equal(JSON.stringify(ana), before);
assert.ok(!/ana|x\.com|webhooks|"language"/.test(file), "nothing personal is in the file: " + file);
const theirs = context.readSetup(file);
assert.throws(() => context.readSetup("{}"), /not a GoWorkerAI setup/);
assert.throws(() => context.readSetup('{"goworker":"setup","version":2,"config":{}}'), /newer version/);
same(ana.tools.flatMap(context.setupKeys), ["mail", "docs", "tax_key"]);

// The work that a step sends to another project goes to the one that is here, also from inside a path or a branch.
const sender = { projects: { shop: { root: "/a" }, site: { root: "/b" } }, workflows: { fix: { projects: ["site"], steps: [] }, plan: { projects: ["shop"], steps: [
  { id: "send", type: "workflow", workflow: "fix", project: "site" }, { id: "route", type: "decision", paths: [{ name: "a", steps: [{ id: "more", type: "workflow", workflow: "fix", project: "site" }] }] },
  { id: "both", type: "parallel", on_failure: "continue", branches: [{ name: "a", label: "A", steps: [{ id: "one", type: "workflow", workflow: "fix", project: "site" }] }, { name: "b", steps: [{ id: "two", type: "agent" }] }] },
] } } };
const brought = context.withSetup({ projects: { web: { root: "/w" } } }, context.readSetup(JSON.stringify(context.setupOf(sender))), { projects: { shop: { root: "/s" }, site: { id: "web" } }, tools: {}, replace: false });
same(brought.workflows.plan.steps.map((step) => step.project ?? (step.paths ?? step.branches)[0].steps[0].project), ["web", "web", "web"]);
same([brought.workflows.plan.steps[2].on_failure, brought.workflows.plan.steps[2].branches[0].label, brought.workflows.plan.steps[2].branches[1]], ["continue", "A", sender.workflows.plan.steps[2].branches[1]]);
same(brought.workflows.fix.projects, ["web"]);

// From nothing: the project without a folder stays out, and everything goes to the other one.
const done = { mail: { address: "bo@y.com", recipients: ["c@y.com"] }, docs: { command: "/opt/npx" } };
const first = context.withSetup(null, theirs, { projects: { shop: { root: "/bo/shop" } }, tools: done, triggers: false, replace: false });
same(first.projects, { shop: { root: "/bo/shop", check: { argv: ["npm", "test"] } } });
same(first.workflows.fix.projects, ["shop"]);
same([first.triggers ?? "none", first.max_slots, first.rails], ["none", 3, ana.rails]);
same(first.tools.map(({ name, address, command }) => [name, address ?? command ?? ""]), [["mail", "bo@y.com"], ["docs", "/opt/npx"], ["tax", ""]]);
for (const part of ["team", "workflows", "tools", "skills"]) for (const name of Object.keys(context.asMap(theirs[part]))) assert.equal(context.setupKind(part, name, first, theirs), "same", part + " " + name);

const launcher = (...workflows) => ({ tools: [{ name: "task.submit", kind: "hub", workflows }] });
for (const replace of [false, true]) {
  same(context.withSetup(launcher("a"), launcher("b"), { projects: {}, tools: {}, replace }).tools[0].workflows.toSorted(), ["a", "b"]);
}

// On top of a team: what has the same name stays, unless the person says so.
const mine = { rails: {}, projects: { shop: { root: "/bo/other" }, web: { root: "/bo/web" } }, team: { dev: { profile: "dev", role: "Designer" } }, profiles: { dev: { adapter: "claude" } }, workflows: { own: { projects: ["web"] } }, triggers: { mine: { source: "fire" } } };
const choice = { projects: { shop: { root: "/bo/shop" }, site: { id: "web", root: "/bo/web" } }, tools: done, triggers: true };
const added = context.withSetup(mine, theirs, { ...choice, replace: false, without: ["docs"] });
same(Object.keys(added.projects), ["shop", "web", "shop-2"]);
same(added.workflows, { own: { projects: ["web"] }, fix: { projects: ["shop-2", "web"], steps: [] } });
same([added.team.dev.role, added.profiles.dev.adapter, added.rails, added.max_slots ?? "none"], ["Designer", "claude", {}, "none"]);
same([Object.keys(added.triggers), added.triggers.night.project, added.tools.map(({ name }) => name)], [["mine", "night"], "web", ["mail", "tax"]]);
const replaced = context.withSetup(mine, theirs, { ...choice, replace: true, without: ["docs"] });
same([replaced.team.dev.role, replaced.profiles.dev.tools], ["Implementer", ["mail", "tax"]]);
assert.equal(context.setupKind("team", "dev", mine, theirs), "different");
assert.equal(context.setupKind("skills", "tone", mine, theirs), "new");
`, "logic.js", "i18n.js", "app/ui.js", "app/views/setup.js")
}

func TestSetupCancelReturnsFocus(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, focused } = makeWindow();
load(context, process.argv[1]);
context.initSetup();
const dialog = $("setup-dialog");
dialog.showModal = () => { dialog.open = true; };
dialog.close = () => { dialog.open = false; dialog.onclose(); };
for (const [opener, control] of [["setup-export", "setup-cancel"], ["setup-file", "setup-close"]]) {
  vm.runInContext("setupForm = {};", context);
  context.openSetup("title", "note", $(opener));
  assert.equal(dialog.open, true);
  $(control).dispatchEvent({type: "click"});
  assert.equal(dialog.open, false);
  assert.equal(focused.at(-1), $(opener));
  assert.equal(vm.runInContext("setupForm", context), null);
}
`, "app/views/setup.js")
}
