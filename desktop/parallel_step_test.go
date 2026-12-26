package main

import "testing"

// parallelPage is the page of a workflow with branches: together makes a parallel step, and edits a step
// that changes files.
const parallelPage = `
const together = (id, branches, more) => ({ id, type: "parallel", branches: Object.entries(branches).map(([name, steps]) => ({ name, steps })), ...more });
const branch = (name, label, steps) => ({ name, label, steps });
const review = (id, ...of) => ({ id, type: "approval", of });
const verdict = { output: { fields: [{ name: "verdict", ...text(20, { required: true, enum: ["approve", "changes"] }) }, { name: "note", ...text(300) }] } };
const decide = (id, field, steps, more) => ({ id, type: "decision", paths: [{ name: "yes", rules: rules(field, "equals", "approve"), steps }], ...more });
const publishes = (page) => vm.runInContext("validateWorkflowFormBeforePublish()", page.context);
const visible = (page) => page.byClass("review-warning").filter(({ hidden }) => !hidden);
const finds = (page) => { page.$("workflow-steps-list").querySelector = (selector) => page.card(/data-uid="([^"]+)"/.exec(selector)?.[1]); };
const ids = (steps) => steps.map((step) => step.branches ? step.branches.map((one) => ids(one.steps)) : step.paths ? step.paths.map((one) => ids(one.steps)) : step.id);
`

// Opening and saving a workflow with branches that a person wrote by hand changes nothing.
func TestParallelStepKeepsWhatWasWritten(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
const looks = (id, more) => agent(id, "reader", more);
for (const [name, steps, tools] of Object.entries({
  "as in the documentation": [together("review", { correctness: [looks("review-code")], tests: [looks("review-tests")] }), review("gate", "review")],
  "every option": [looks("plan", verdict), { id: "work", type: "parallel", on_failure: "continue", branches: [
    branch("code", "The code", [agent("write", "dev", { from: ["plan"], check: true, max_fix_attempts: 2, allow_empty: true }), looks("read", { ...verdict, from: ["write"], rework: { step: "write", when: { field: "verdict", equals: "changes" }, max_rounds: 2 } }), { id: "ok", type: "approval", of: ["write", "read"], revise: "write", judge: "read" }]),
    branch("Docs", "Docs", [agent("docs", "dev")]),
    branch("sorted", "Sorted out", [decide("sort", "plan.verdict", [looks("deep", { fresh_session: true })], { else: { then: "finish" } }), looks("last")]),
    { name: "sent", steps: [{ id: "send", type: "workflow", workflow: "implement", with: { task: { from: "input.task" }, summary: { from: "plan.note" } } }] },
  ] }, looks("sum", { from: ["work"] }), { id: "verify", type: "check" }, review("gate", "work", "sum")],
  "the default written": [together("both", { a: [looks("a")], b: [looks("b")] }, { on_failure: "stop" })],
  "inside a path": [looks("read", verdict), decide("route", "read.verdict", [together("both", { a: [looks("a", { from: ["read"] })], b: [looks("b")] }), review("near", "both")]), review("gate", "read")],
  "read by a decision and by a send": [together("both", { a: [looks("a")], b: [looks("b")] }), { id: "route", type: "decision", paths: [{ name: "bad", rules: rules("both.failed", "greater_than", "0"), steps: [looks("tell", { from: ["both"] })] }] }, { id: "send", type: "workflow", workflow: "implement", with: { size: { from: "both.total" }, dry: { from: "both.ok" }, task: { from: "input.task" } } }],
  "eight branches": [together("many", Object.fromEntries(Array.from({ length: 8 }, (_, i) => ["b" + i, [looks("s" + i)]])))],
})) {
  const config = base(steps);
  if (name === "every option") config.projects.app.check = { argv: ["true"] };
  if (name === "every option") config.workflows.plan.steps[1].branches[1].steps[0].check = true;
  assert.equal(daemonSays(config), "", name);
  const page = flowPage(config, "plan");
  assert.equal(publishes(page), true, name);
  same(saved(page), config, name);
}
`)
}

// A person builds the branches, and every picker offers what the daemon lets them read.
func TestParallelStep(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
const page = flowPage(base([agent("plan", "reader", verdict), agent("end", "reader")]), "plan");
const { context, state } = page;
finds(page);
context.graphPlace("");
context.addStep("parallel", state.steps, 1);
const both = state.steps[1];
assert.equal(both.id, "parallel");
same(both.branches.map((one) => context.pathTitle(both, one)), ["Branch 1", "Branch 2"]);
same(context.stepSentence(both), ["At the same time", "2 branches: Branch 1 and Branch 2"]);
same(page.lastFocus()[0], both.uid);

// An empty branch is not published, and says so next to it.
assert.equal(publishes(page), false);
assert.equal(page.$("path-error-" + both.branches[0].uid).textContent, "Add at least one step to “Branch 1”, or delete the branch.");

const [left, right] = both.branches;
context.addStep("agent", left.steps);
context.addStep("agent", left.steps);
context.addStep("agent", right.steps);
const [first, second] = left.steps, [other] = right.steps;
for (const step of [first, second, other]) step.profile = "reader";
first.outputFields = [{ ...context.newEditorField(), name: "note" }];
left.title = "The code";
context.renameParallel(both, "Two reviews");
assert.equal(both.id, "two-reviews");
same(saved(page).workflows.plan.steps[1], { id: "two-reviews", type: "parallel", branches: [
  { name: "the-code", steps: [{ id: first.id, type: "agent", profile: "reader", output: { fields: [{ name: "note", type: "string", required: true, max_bytes: 2000 }] } }, { id: second.id, type: "agent", profile: "reader" }] },
  { name: "branch-2", steps: [{ id: other.id, type: "agent", profile: "reader" }] },
] });
assert.equal(daemonSays(saved(page)), "");

// Every reference that the editor offers is one that the daemon takes, and the rest it refuses.
const end = state.steps[2];
const places = context.GoWorkerLogic.placedSteps(state.steps).map(({ step }) => step);
for (const step of [second, other, end]) {
  const offered = context.earlierSteps(step).map(({ id }) => id);
  same(offered, { [second.id]: ["plan", first.id], [other.id]: ["plan"], end: ["plan", "two-reviews"] }[step.id]);
  for (const { id } of places) {
    if (id === step.id) continue;
    step.from = [id];
    assert.equal(!daemonSays(saved(page)), offered.includes(id), step.id + " from " + id);
  }
  step.from = [];
}
context.addStep("decision", left.steps);
context.addStep("decision", state.steps);
const [inside, after] = [left.steps.at(-1), state.steps.at(-1)];
const read = (step) => context.ruleSources(step).map(({ field, step: from }) => (from ? from.id + "." : "") + field.name);
same(read(inside), ["task", "plan.verdict", "plan.note", first.id + ".note"]);
same(read(after), ["task", "plan.verdict", "plan.note", "two-reviews.total", "two-reviews.succeeded", "two-reviews.failed", "two-reviews.ok"]);
left.steps.pop();
state.steps.pop();

// A review inside a branch is only for that branch, and one after it takes the parallel step.
context.addStep("approval", left.steps);
context.addStep("approval", state.steps);
same(left.steps.at(-1).of, [first.id, second.id]);
same(state.steps.at(-1).of, ["plan", "two-reviews", "end"]);
same(context.loopTargets(left.steps.at(-1)), [first.id, second.id]);
same(context.loopTargets(state.steps.at(-1)), ["plan", "end"]);
assert.equal(publishes(page), true);
assert.equal(daemonSays(saved(page)), "");

// The rest of the workflow follows a new name of the step.
context.renameParallel(both, "Reviews");
same(state.steps.at(-1).of, ["plan", "reviews", "end"]);
both.goOn = true;
assert.equal(saved(page).workflows.plan.steps[1].on_failure, "continue");
`)
}

// Steps move, copy and go away in a branch like in any other place, and a branch never holds another
// parallel step.
func TestParallelStepMoves(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
const start = () => base([agent("plan", "reader"), together("both", { a: [agent("a1", "reader", { from: ["plan"] }), agent("a2", "reader", { from: ["a1"] })], b: [agent("b1", "reader")] }), together("again", { c: [agent("c1", "reader")], d: [agent("d1", "reader")] }), agent("end", "reader", { from: ["both"] })]);
let page = flowPage(start(), "plan");
let { context, state } = page;
const find = (id) => context.GoWorkerLogic.placedSteps(state.steps).find(({ step }) => step.id === id).step;
const spots = (step) => context.stepPlaces(step).map(({ name }) => name);
same(spots(find("end")), ["Both: A", "Both: B", "After “Both”", "Again: C", "Again: D", "After “Again”", "At the end of the workflow"]);
same(spots(find("again")), ["After “Both”", "At the end of the workflow"]);
const [both, again] = [find("both"), find("again")];
assert.equal(context.fitsIn({ step: again }, both.branches[0].uid, 0), false);
assert.equal(context.fitsIn({ kind: "parallel" }, both.branches[0].uid, 0), false);
assert.equal(context.fitsIn({ kind: "decision" }, both.branches[0].uid, 0), true);
assert.equal(context.fitsIn({ step: find("end") }, both.branches[0].uid, 0), true);

// By keyboard, a step goes along its branch, and what it named goes with its order.
const key = (step, key, altKey = false) => context.graphKey({ key, altKey, preventDefault() {}, currentTarget: null }, step);
key(find("a1"), "ArrowDown", true);
same(ids(both.branches[0].steps), ["a2", "a1"]);
same([find("a2").from, find("a1").from], [[], ["plan"]]);
key(find("a2"), "Delete");
same(ids(state.steps), ["plan", [["a1"], ["b1"]], [["c1"], ["d1"]], "end"]);

// What reads from another branch is dropped when the step leaves its own.
find("a1").from = ["plan"];
context.moveTo(find("b1"), both.branches[0].steps, 1);
find("b1").from = ["a1"];
context.moveTo(find("b1"), both.branches[1].steps, 0);
context.cleanStepRefs(state.steps);
same(find("b1").from, []);
assert.equal(daemonSays(saved(page)), "");

// A copy has names of its own, inside and out.
const [copy] = context.copySteps([both], new Set(context.allStepIds()), new Map());
same([copy.id, ids([copy])], ["both-2", [[["a1-2"], ["b1-2"]]]].flat(0));
state.steps.push(copy);
assert.equal(daemonSays(saved(page)), "");
state.steps.pop();

// Branches go up to eight, change places, and never fewer than two are left.
for (let i = 0; i < 6; i++) context.addBranch(both);
assert.equal(both.branches.length, 8);
context.renderEditorSteps();
assert.equal(page.byClass("add-branch", page.card(both.uid))[0].hidden, true);
const menu = (one, text) => page.all((node) => node.tag === "button" && node.textContent === text, page.card(one.uid))[0];
const [a, b] = both.branches;
menu(b, "Move before").onclick();
same(both.branches.slice(0, 2).map(({ name }) => name), ["b", "a"]);
assert.equal(menu(b, "Move before"), undefined);
for (const one of both.branches.slice(2)) menu(one, "Delete branch").onclick();
assert.equal(both.branches.length, 2);
const dialog = page.$("flow-dialog");
menu(a, "Delete branch").onclick();
assert.equal(both.branches.length, 2);
assert.equal(dialog.open, true);
assert.match(page.$("flow-dialog-body").children[0].textContent, /at least two branches/);
same(page.$("flow-dialog-actions").children.map(({ textContent }) => textContent), ["Keep the branch"]);

// The steps of a branch that goes away can stay, after the join.
context.addBranch(both);
menu(a, "Delete branch").onclick();
page.press("Move its steps after the branches", page.$("flow-dialog-actions"));
same(ids(state.steps), ["plan", [["b1"], []], "a1", [["c1"], ["d1"]], "end"]);
key(again, "Delete");
page.press("Keep the steps, one after another", page.$("flow-dialog-actions"));
same(ids(state.steps), ["plan", [["b1"], []], "a1", "c1", "d1", "end"]);
`)
}

// A branch that changes files needs a review, in it or after the join, where the daemon asks for one.
func TestParallelReviews(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
const writes = (id, more) => agent(id, "dev", more), looks = (id, more) => agent(id, "reader", more);
for (const [name, steps, gaps, fixed] of [
  ["nobody changes files", [together("both", { a: [looks("a")], b: [looks("b")] })], [], null],
  ["no review", [together("both", { a: [writes("a")], b: [looks("b")] })], [["This branch changes files with no review after it.", "Add Your review after the branches"]], [[["a"], ["b"]], "review"]],
  ["both change files", [together("both", { a: [writes("a")], b: [writes("b")] })], Array(2).fill(["This branch changes files with no review after it.", "Add Your review after the branches"]), [[["a"], ["b"]], "review"]],
  ["reviewed after", [together("both", { a: [writes("a")], b: [writes("b")] }), review("ok", "both")], [], null],
  ["reviewed inside", [together("both", { a: [writes("a"), review("ok", "a")], b: [looks("b")] })], [], null],
  ["reviewed before the change", [together("both", { a: [looks("r"), review("ok", "r"), writes("a")], b: [looks("b")] })], [["This branch changes files with no review after it.", "Add Your review after the branches"]], [[["r", "ok", "a"], ["b"]], "review"]],
  ["one inside does not review the other", [together("both", { a: [writes("a"), review("ok", "a")], b: [writes("b")] })], [["This branch changes files with no review after it.", "Add Your review after the branches"]], [[["a", "ok"], ["b"]], "review"]],
  ["a path of a branch that ends it", [looks("plan", verdict), together("both", { a: [writes("a"), decide("route", "plan.verdict", [], { paths: [{ name: "yes", rules: rules("plan.verdict", "equals", "approve"), then: "finish" }] }), review("ok", "a")], b: [looks("b")] })], [["This branch changes files with no review after it.", "Add Your review after the branches"]], ["plan", [["a", [[], []], "ok"], ["b"]], "review"]],
  ["inside a path", [looks("plan", verdict), decide("route", "plan.verdict", [together("both", { a: [writes("a")], b: [looks("b")] })])], [["This branch changes files with no review after it.", "Add Your review after the branches"]], ["plan", [[[["a"], ["b"]]], []], "review"]],
  ["changes before the branches, with no decision", [writes("w"), together("both", { a: [looks("a")], b: [looks("b")] })], [], null],
]) {
  const config = base(steps);
  const page = flowPage(config, "plan");
  same(visible(page).map(({ children: [text, button] }) => [text.textContent, button.textContent]), gaps, name);
  assert.equal(/REVIEW_MISSING/.test(daemonSays(config)), gaps.length > 0, name + ": " + daemonSays(config));
  if (!fixed) {
    assert.equal(daemonSays(config), "", name);
    continue;
  }
  visible(page)[0].children[1].onclick();
  same(ids(page.state.steps), fixed, name);
  assert.equal(visible(page).length, 0, name);
  assert.equal(daemonSays(saved(page)), "", name);
}
`)
}

// A person makes a workflow with two branches that change files from nothing, and the daemon takes it.
func TestParallelStepFromNothing(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
const page = flowPage(base([agent("work", "dev")]), "plan");
finds(page);
const { context } = page;
page.state = context.workflowEditorState = context.buildInitialEditorState("", "blank", null);
page.state.name = "two-at-once";
page.state.projects = ["app"];
page.state.steps.length = 0;
context.addStep("parallel", page.state.steps);
const [both] = page.state.steps;
for (const one of both.branches) {
  context.addStep("agent", one.steps);
  Object.assign(one.steps[0], { profile: "dev", prompt: "Change a part" });
}
context.renderEditorSteps();
assert.equal(visible(page).length, 2);
visible(page)[1].children[1].onclick();
assert.equal(publishes(page), true);
const made = saved(page);
assert.equal(daemonSays(made), "");
same(ids(made.workflows["two-at-once"].steps), [[["agent"], ["agent-2"]], "review"]);
same(made.workflows["two-at-once"].steps[1].of, ["parallel"]);
`)
}

// What the daemon refuses shows at the branch or at the step of a branch that it names.
func TestParallelRefusals(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
const page = flowPage(base([agent("plan", "reader", verdict), { id: "both", type: "parallel", branches: [branch("a", "A", [agent("a1", "reader")]), branch("b", "B", [decide("route", "plan.verdict", [agent("b1", "reader")])])] }]), "plan");
const { context, state, $ } = page;
Object.assign(context, { RequestError: class extends Error { constructor(payload) { super(); this.payload = payload; } } });
const [, both] = state.steps, [a, b] = both.branches;
const refuse = (path) => context.handleWorkflowSaveError(new context.RequestError({ code: "CONFIG_INVALID", path, message: "INVALID_VALUE at " + path + ": it is wrong" }), "plan");
finds(page);
for (const [path, id] of [
  ["workflows.plan.steps[1].branches[1].label", "path-error-" + b.uid],
  ["workflows.plan.steps[1].branches[0].steps", "path-error-" + a.uid],
  ["workflows.plan.steps[1].branches", "step-error-" + both.uid],
]) {
  refuse(path);
  assert.equal($(id).textContent, "it is wrong", path);
}
const at = (path) => context.placeAt(context.GoWorkerLogic.workflowFieldForPath("workflows.plan." + path, "plan")).step.id;
assert.equal(at("steps[1].branches[0].steps[0].profile"), "a1");
assert.equal(at("steps[1].branches[1].steps[0].paths[0].steps[0].prompt"), "b1");
assert.equal(at("steps[1].branches[1].steps[0].paths[0].rules[0].field"), "route");
`)
}

// The editor says that the branches take turns where the daemon warns of it.
func TestParallelTurns(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
for (const [slots, places, want] of [
  [undefined, undefined, /one task at a time.*max_slots.*In app and docs .*max_parallel/],
  [4, undefined, /^In app and docs .*their max_parallel/],
  [4, [3, 1], /^In docs .*its max_parallel/],
  [1, [3, 3], /^The branches will take turns.*max_slots in the configuration file\.$/],
  [4, [3, 3], null],
]) {
  const config = base([together("both", { a: [agent("a", "reader")], b: [agent("b", "reader")] })]);
  config.workflows.plan.projects = ["app", "docs"];
  if (slots) config.max_slots = slots;
  if (places) [config.projects.app.max_parallel, config.projects.docs.max_parallel] = places;
  const { byClass } = flowPage(config, "plan");
  const [note] = byClass("parallel-turns");
  if (want) assert.match(note.textContent, want);
  else assert.equal(note, undefined);
  assert.equal(daemonAnswers(config).warnings.some((one) => one.includes("run one after another")), Boolean(want));
}
`)
}

// The branches are side by side while the graph can be read whole, and one under another when it cannot.
func TestParallelRoom(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
for (const [count, width, rows, zoom] of [
  [2, 1100, 1, "100%"], [3, 1100, 1, "100%"], [3, 720, 1, "98%"], [8, 1100, 8, "100%"], [8, 1300, 1, "68%"],
  [2, 372, 1, "70%"], [3, 372, 3, "93%"], [8, 372, 8, "93%"],
]) {
  const page = flowPage(base([together("many", Object.fromEntries(Array.from({ length: count }, (_, i) => ["b" + i, [agent("s" + i, "reader")]])))]), "plan");
  Object.assign(page.$("workflow-map"), { clientWidth: width, clientHeight: 5000 });
  page.context.fitGraph(0.65);
  const name = count + " branches in " + width;
  assert.equal(new Set(page.all((node) => node.className?.includes("is-branch"), page.$("workflow-map")).map(({ style }) => style.top)).size, rows, name);
  assert.equal(page.$("workflow-zoom-level").textContent, zoom, name);
}
`)
}

// The template publishes as it opens, in both languages, and reads a pull request without changing it.
func TestAnglesTemplate(t *testing.T) {
	t.Parallel()
	runSendPage(t, parallelPage+`
for (const [lang, id, labels] of [["en", "review-from-several-angles", ["Correctness", "Security", "Tests"]], ["es", "revisar-desde-varios-angulos", ["Corrección", "Seguridad", "Pruebas"]]]) {
  const page = flowPage(base([agent("work", "reader")]), "plan", lang);
  page.state = page.context.workflowEditorState = page.context.buildInitialEditorState("", "review-angles", null);
  page.context.renderEditorSteps();
  assert.equal(publishes(page), true, lang);
  const config = saved(page);
  assert.equal(daemonSays(config), "", lang);
  const { starts_from, steps: [reviews, sum, gate] } = config.workflows[id];
  assert.equal(starts_from, "pull_request");
  same(reviews.branches.map(({ name, label }) => label ?? page.context.pathName({ name })), labels);
  for (const { steps } of reviews.branches) assert.equal(steps[0].profile, "reader");
  same([sum.from, gate.type, gate.of], [[reviews.id], "approval", [reviews.id, sum.id]]);
}

// In the sample team it is there to be ticked.
const logic = require(process.argv[1]);
const start = { projects: [{ root: os.tmpdir(), name: "app" }], members: logic.proposeTeam([]) };
assert.equal(logic.starterManifest(start).workflows["review-angles"], undefined);
const { context } = flowPage(base([]), "plan");
const sample = logic.starterManifest({ ...start, excluded: new Set(), say: context.t });
assert.equal(sample.workflows["review-angles"].steps[0].branches[0].steps[0].role, "Reviewer");
assert.equal(daemonSays(sample), "");
`)
}
