package main

import (
	"testing"
)

// The first screen shows the way of a change, and who does each step once the person chose.
func TestOnboardingMap(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
let drawn = [];
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]),
  pathName: () => "",
  has: () => true,
  flowMap: (steps, { name }) => { drawn = steps.map((step) => name(step).filter(Boolean).join("=")); return new context.FakeNode("div"); },
});
load(context, ...process.argv.slice(2));
const draw = (given) => {
  Object.assign(context, { given });
  vm.runInContext("onboardingStep = given.step; onboardingPicker = { projects: () => given.projects ?? [] }; onboardingMembers = given.members ?? null; renderOnboardingMap();", context);
  return drawn.map((text) => text.replace(/onboarding\.(role|map)\./g, "")).join(" ");
};
const shop = { root: "/work/shop", name: "shop", check: null };
const tested = (check) => ({ ...shop, check });
assert.equal(draw({ step: 1 }), "implementer tests reviewer you=decide", "the promise, before any choice");
assert.equal(draw({ step: 1, projects: [tested(["go", "test", "./..."])] }), "implementer tests=go test ./... reviewer you=decide");
assert.equal(draw({ step: 1, projects: [tested(["go", "test"]), shop] }), "implementer tests=go test reviewer you=decide", "one of two has tests");
assert.equal(draw({ step: 1, projects: [tested(["go", "test"]), tested(["npm", "test"])] }), "implementer tests reviewer you=decide", "each project has its own");
assert.equal(draw({ step: 1, projects: [shop] }), "implementer reviewer you=decide", "a project without tests runs none");
assert.match(draw({ step: 2, projects: [shop] }), /reviewer=onboarding.simulated/);
assert.equal(draw({ step: 2, projects: [shop], members: [{ role: "implementer" }] }), "implementer=onboarding.simulated you=decide", "a team without a reviewer");
`, "logic.js", "app/views/onboarding.js")
}

func TestOnboardingStartChoices(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, focused } = makeWindow();
let projects = [{ root: "/work/shop", name: "shop", check: null }];
const sent = [];
const copied = [];
const destinations = [];
let detect;
let refusal;
let projectError = "";
class RequestError extends Error {
  constructor(payload) { super(payload.message); this.payload = payload; }
}
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]),
  copyText: (text) => copied.push(text),
  RequestError,
  projectPicker: () => ({ projects: () => projects, settle: async () => true, refuse() {}, render() {}, clear() { projects = []; },
    focus: () => $("onboarding-folder").focus(),
    fail: (path, detail, reveal) => {
      if (!path.startsWith("projects.")) return false;
      reveal();
      assert.equal($("onboarding-step-1").hidden, false, "open the step before focusing the project error");
      projectError = detail;
      $("onboarding-folder").focus();
      return true;
    },
  }),
  pathName: String, joinNames: (names) => names.join(", "), flowMap: () => new context.FakeNode("map"),
  post: (body) => body, loadSnapshot: async () => ({}), renderSnapshot() {},
  loadRoster: async () => {}, openNewTask: async (id) => destinations.push(id),
  setTab: (id) => destinations.push(id),
  request: async (url, body) => {
    if (url.startsWith("./providers")) return new Promise((resolve) => { detect = resolve; });
    sent.push(JSON.parse(body));
    if (refusal) throw refusal;
    return { revision: "revision" };
  },
});
$("submit-inputs").querySelector = () => null;
load(context, ...process.argv.slice(2));
const run = (code) => vm.runInContext(code, context);
const events = { preventDefault() {} };
const select = (start) => $("onboarding-" + start).listeners.change();
const submit = () => $("onboarding-form").listeners.submit(events);
const checkboxes = () => $("onboarding-workflows").children.map((row) => row.children[0]);
run("let currentConfig = null, currentConfigRevision = '', homeConfigChecked = true; initOnboardingView();");
(async () => {
  const next = run("advanceOnboardingStep()");
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(focused.at(-1), $("onboarding-sample"), "Sample team is the default and takes focus");
  assert.equal($("onboarding-publish").disabled, true, "waiting for sign-in status");
  select("empty");
  assert.equal($("onboarding-sample-details").hidden, true);
  assert.equal($("onboarding-publish").disabled, false, "Empty does not wait for providers");
  refusal = new RequestError({ code: "CONFIG_INVALID", path: "projects.shop.root", message: "Folder unavailable" });
  await submit();
  assert.equal(projectError, "Folder unavailable");
  assert.equal(focused.at(-1), $("onboarding-folder"));
  assert.equal($("onboarding-step-1").hidden, false);
  assert.deepEqual(sent[0].config.team, undefined);
  assert.deepEqual(destinations, []);
  await run("advanceOnboardingStep()");
  assert.equal(focused.at(-1), $("onboarding-empty"), "returning keeps the chosen start");
  detect({ providers: [{ id: "codex", installed: true, auth: "signed_in" }] });
  await next;

  select("sample");
  assert.equal($("onboarding-providers-next").hidden, true, "one tool is enough");
  const claude = $("onboarding-providers").children[1];
  assert.match(claude.children.at(-2).textContent, /claude\.ai\/install\.sh/);
  claude.children.at(-1).listeners.click();
  assert.deepEqual(copied, [claude.children.at(-2).textContent]);
  run("onboardingProviders = null; renderOnboardingTeam();");
  assert.equal($("onboarding-providers-next").hidden, false, "no tool is ready");
  run("onboardingProviders = { providers: [{ id: 'codex', installed: true, auth: 'signed_in' }] }; renderOnboardingTeam();");
  const implement = checkboxes().find(({ id }) => id === "onboarding-workflow-implement");
  assert.equal(implement.checked, true);
  assert.equal(implement.disabled, true);
  const design = checkboxes().find(({ id }) => id === "onboarding-workflow-design");
  design.checked = false;
  design.listeners.change();
  run("refreshOnboardingLanguage()");
  assert.equal(checkboxes().find(({ id }) => id === design.id).checked, false);
  refusal = new Error("Offline");
  await submit();
  assert.equal($("onboarding-error").hidden, false);
  assert.equal($("onboarding-publish").disabled, false);
  assert.ok(!sent[1].config.workflows.design);
  assert.ok(sent[1].config.workflows.implement);

  refusal = null;
  await submit();
  assert.deepEqual(sent[1], sent[2], "retry publishes the same choice");
  assert.deepEqual(destinations, ["implement"]);
  run("currentConfig = null; renderOnboarding();");
  await run("setOnboardingStep(2)");
  select("empty");
  await submit();
  assert.deepEqual(destinations, ["implement", "team"]);
  assert.equal(focused.at(-1), $("tab-team"));
  assert.equal(sent[3].config.workflows, undefined);

  run("currentConfig = null; renderOnboarding();");
  projects = [{ root: "/work/shop", name: "shop", check: null }];
  const skip = run("advanceOnboardingStep(true)");
  assert.deepEqual(projects, []);
  assert.equal($("onboarding-title").textContent, "onboarding.team_title_no_project");
  detect({ providers: [{ id: "codex", installed: true, auth: "signed_in" }] });
  await skip;
  await submit();
  assert.deepEqual(sent[4].config.projects, {});
  assert.ok(sent[4].config.team.coordinator);
  assert.ok(Object.values(sent[4].config.workflows).every(({ projects }) => !projects.length));
  assert.equal(destinations.at(-1), "team");
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/onboarding.js")
}
