package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The commands typed in Settings give a manifest that the daemon accepts, with and without tests.
func TestProjectCommandsPassValidation(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const script = `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
for (const [argv, text] of [
  [undefined, ""], [["go", "test", "./..."], "go test ./..."], [["sh", "-c", "a && b"], "a && b"], [["pytest", "-k", "a b"], "pytest -k 'a b'"], [["echo", "it's"], "echo 'it'\\''s'"],
]) assert.equal(logic.commandText(argv), text);
assert.deepEqual(["", "10m0s", "1h30m0s", "90s"].map(logic.commandMinutes), [10, 10, 90, 1.5]);
assert.deepEqual(logic.checkArgv("./check.sh fast"), ["sh", "-c", "./check.sh fast"], "a script of the project");
assert.deepEqual(logic.checkArgv("/usr/bin/make test"), ["/usr/bin/make", "test"]);

const members = ["coordinator", "implementer", "designer", "reviewer"].map((role) => ({ role, provider: "claude" }));
const start = logic.starterManifest({ projects: [{ root: process.argv[2], name: "app", check: null }], members });
const form = { setup: "", check: "", lint: "", minutes: "10" };
assert.deepEqual(logic.withProjectCommands(start, "app", form, true), start, "nothing typed, nothing changed");
assert.deepEqual(logic.projectTests(start, "app"), { run: [], own: [], could: ["design", "implement", "write-tests"] }, "who only reads runs no tests");

const typed = { setup: "npm ci", check: "./check.sh", lint: "npm run lint", minutes: "25" };
const tested = logic.withProjectCommands(start, "app", typed, true);
assert.deepEqual(tested.projects.app.setup, { argv: ["npm", "ci"], timeout: "10m" });
assert.deepEqual(tested.projects.app.check, { argv: ["sh", "-c", "./check.sh"], timeout: "25m", lint: { argv: ["npm", "run", "lint"], timeout: "10m" } });
assert.deepEqual(logic.projectTests(tested, "app"), { run: ["design", "implement", "write-tests"], own: [], could: [] });
assert.equal(tested.workflows["review-pr"].steps[0].check, undefined);
assert.deepEqual(logic.projectTests(logic.withProjectCommands(start, "app", typed, false), "app").run, [], "only when the person wants it");
assert.deepEqual(logic.withProjectCommands(tested, "app", form, true), start, "without tests the workflows stop running them");

// What the form does not show stays, and a command that did not change keeps its exact words.
const odd = structuredClone(tested);
odd.projects.app.max_parallel = 3;
odd.projects.app.check = { argv: ["pytest", "-k", "a b"], timeout: "90s", format: "go_test", max_parallel: 2 };
const same = { setup: "npm ci", check: "pytest -k 'a b'", lint: "", minutes: "1.5" };
assert.deepEqual(logic.withProjectCommands(odd, "app", same, true), odd);
assert.deepEqual(logic.withProjectCommands(odd, "app", { ...same, check: "pytest" }, true).projects.app.check, { ...odd.projects.app.check, argv: ["pytest"] });

// A step of its own is told apart.
const two = structuredClone(start);
two.workflows.implement.steps.splice(1, 0, { id: "tests", type: "check" });
assert.deepEqual(logic.projectTests(two, "app").own, ["implement"]);

// The same team in several projects. Only the ones with tests run them.
const web = { root: process.argv[3], name: "web", setup: null, check: ["npm", "test"] };
const both = logic.starterManifest({ projects: [{ root: process.argv[2], name: "app", check: null }, web], members });
for (const { projects } of Object.values(both.workflows)) assert.deepEqual(projects, ["app", "web"]);
assert.deepEqual(both.tools[0].projects, ["app", "web"], "a goal can be split between them");
assert.equal(both.workflows.implement.steps[0].check, true);
assert.deepEqual([both.projects.app.check, both.projects.web.check.argv], [undefined, ["npm", "test"]]);
assert.deepEqual(logic.withProjects(start, [web]), both, "adding it later gives the same team");
assert.deepEqual(logic.withoutProject(both, "web"), start, "and so does taking it out, tests included");
assert.throws(() => logic.withProjects(both, [web]), /invalid project name/);
const triple = logic.withProjects(both, [{ ...web, name: "docs", check: null }]);
assert.deepEqual(triple.tools[0].projects, ["app", "web", "docs"]);
assert.equal(logic.withoutProject(triple, "app").workflows.implement.steps[0].check, true, "web still has tests");
const apart = structuredClone(both);
delete apart.tools[0].projects;
assert.equal(logic.withProjects(apart, [{ ...web, name: "docs" }]).tools[0].projects, undefined, "a coordinator kept to its project stays there");
assert.equal(logic.withProjectCommands(triple, "web", form, true).workflows.implement.steps[0].check, undefined, "no project has tests any more");

// What needs a project keeps it.
assert.deepEqual(logic.projectUses(both, "web"), []);
const needed = structuredClone(both);
needed.workflows.design.projects = ["web"];
needed.workflows.implement.steps.splice(1, 0, { id: "tests", type: "check" });
needed.triggers = { nightly: { target: { workflow: "implement", project: "web" } } };
assert.deepEqual(logic.projectUses(needed, "web"), ["design", "implement", "nightly"]);
assert.deepEqual(logic.projectUses(needed, "app"), []);
process.stdout.write(JSON.stringify([start, tested, logic.withProjectCommands(tested, "app", form, true), both, triple, logic.withoutProject(triple, "app")]));`
	data, err := exec.CommandContext(t.Context(), node, "-e", script, logic, dir, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v: %s", err, data)
	}
	var configs []json.RawMessage
	if err := json.Unmarshal(data, &configs); err != nil {
		t.Fatal(err)
	}
	binary := buildGoworker(t)
	for i, config := range configs {
		path := filepath.Join(dir, fmt.Sprintf("config%d.yaml", i))
		if err := os.WriteFile(path, config, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", path).CombinedOutput(); err != nil {
			t.Errorf("config validate: %v: %s\n%s", err, out, config)
		}
	}
}

func TestProjectCommandsForm(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
const run = (code) => vm.runInContext(code, context);
context.GoWorkerLogic = require(require("node:path").resolve(process.argv[2]));
context.joinNames = (names) => names.join("+");
context.option = (value) => ({value});
run("let currentConfig = null;");
load(context, process.argv[1]);
const published = [];
let failure = null, reloaded = 0;
context.picked = [];
context.loadWorkflows = async () => { reloaded++; };
context.publishConfig = async (config, handlers) => { published.push(config); await (failure ? handlers.onError(failure) : handlers.onPublished({})); };
context.adoptConfig = async (response, config) => { context.next = config; run("currentConfig = next"); };
const save = () => run("saveCommandSettings({preventDefault() {}})");
const type = (values) => { for (const [name, value] of Object.entries(values)) $("commands-" + name).value = value; run("renderCommandTests()"); };

(async () => {
  run("settingsPicker = {clear() {}, settle: async () => true, projects: () => picked, refuse() {}, focus() {}, fail: () => false}");
  run("openCommandSettings()");
  assert.equal($("settings-commands").hidden, true, "nothing to change before there is a project");
  const members = ["coordinator", "implementer"].map((role) => ({role, provider: "claude"}));
  context.next = context.GoWorkerLogic.starterManifest({projects: [{ root: "/app", name: "app", check: null }], members});
  run("currentConfig = next; openCommandSettings()");
  assert.deepEqual([$("settings-commands").hidden, $("projects-remove").hidden, $("commands-start-row").hidden], [false, true, true]);
  assert.match($("commands-tests").textContent, /tests_none/);

  type({lint: "npm run lint"});
  await save();
  assert.deepEqual([$("commands-error").textContent, focused.at(-1), $("commands-advanced").open], ["commands.error.lint", $("commands-lint"), true]);
  type({lint: "", check: "npm test", minutes: "0"});
  assert.equal($("commands-start-row").hidden, false);
  assert.match($("commands-start-text").textContent, /implement/);
  await save();
  assert.equal($("commands-error").textContent, "commands.error.minutes");
  assert.equal(published.length, 0);

  type({minutes: "5"});
  await save();
  assert.equal(published[0].workflows.implement.steps[0].check, true);
  assert.equal($("commands-state").textContent, "commands.saved");
  assert.match($("commands-tests").textContent, /tests_run.*implement/);
  type({check: ""});
  assert.match($("commands-tests").textContent, /tests_stop.*implement/);

  failure = {payload: {code: "REVISION_CONFLICT"}};
  await save();
  assert.deepEqual([$("commands-error").textContent, reloaded, $("commands-save").disabled], ["failed", 1, false]);

  run('currentConfig.workflows.implement.steps.splice(1, 0, {id: "tests", type: "check"})');
  published.length = 0;
  await save();
  assert.match($("commands-error").textContent, /error.own.*implement/);
  assert.equal(published.length, 0, "a step of its own is taken out by the person");

  failure = null;
  context.picked = [{root: "/web", name: "web", setup: null, check: null}];
  await run("addProjects({preventDefault() {}})");
  assert.deepEqual(Object.keys(published.at(-1).projects), ["app", "web"]);
  assert.deepEqual([$("commands-project").value, $("projects-remove").hidden], ["web", false]);
  assert.match($("commands-state").textContent, /projects.added.*web/);
  await run("removeProject()");
  assert.deepEqual(Object.keys(published.at(-1).projects), ["app"]);
  assert.match($("commands-state").textContent, /projects.removed.*web/);
  published.length = 0;
  await run("addProjects({preventDefault() {}})");
  run('currentConfig.workflows.implement.projects = ["web"]; removeProject()');
  assert.match($("commands-error").textContent, /projects.used.*implement/);
  assert.equal(published.length, 1, "a project that a workflow needs stays");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/project_commands.js", "logic.js")
}

func TestConnectFirstProjectOpensSettingsPicker(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
const connect = $("connect");
const logic = require(process.argv[1]);
const config = logic.starterManifest({ projects: [], members: logic.proposeTeam([]) });
context.document.querySelectorAll = () => [connect];
Object.assign(context, {
  GoWorkerLogic: logic, currentConfig: config, onLanguageChange() {},
  joinNames: (names) => names.join(", "), option: (value) => ({value}),
  projectPicker: () => ({ clear() {}, focus: () => $("projects-folder").focus() }),
  openSettings: () => vm.runInContext("openCommandSettings()", context),
});
$("new-task-dialog").open = true;
$("new-task-dialog").close = () => { $("new-task-dialog").open = false; };
load(context, process.argv[2]);
vm.runInContext("initCommandSettings()", context);
connect.onclick();
assert.equal($("new-task-dialog").open, false);
assert.equal($("settings-commands").hidden, false);
assert.equal($("commands-form").hidden, true);
assert.equal($("projects-add").open, true);
assert.equal(focused.at(-1), $("projects-folder"));
`, "logic.js", "app/views/project_commands.js")
}
