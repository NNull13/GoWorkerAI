package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Each state of a task, with what the inbox says of it, goes to each column as the daemon allows.
func TestBoardMovesOfEachState(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const failure = {kind: "failure"}, held = {kind: "failure", holds: "app"}, retained = {kind: "failure", retained: true};
const resolution = {base_task: "t_0", acceptance: "The task was already done and approved, but its work conflicts with branch main."};
const branch = {workflow: "dev · Tests"};
// The four columns in order: "action" or "action?" when it asks first, "-reason" when it is refused, and
// "home" for the column of the card. The last one is how the menu ends the task.
const cases = [
  ["waits to start", {status: "paused", reason: "start_approval"}, {kind: "paused"}, "-approve_first start -comes_alone -not_started reject"],
  ["queued", {status: "queued"}, null, "home -starts_alone -comes_alone -not_done cancel"],
  ["ready to go on", {status: "ready"}, null, "home -starts_alone -comes_alone -not_done cancel"],
  ["running", {status: "running"}, null, "-team_moves home -team_moves -team_ends cancel"],
  ["waiting for others", {status: "waiting"}, null, "-team_moves home -team_moves -team_ends cancel"],
  ["paused by a quota", {status: "paused", reason: "provider_limit"}, null, "-team_moves home -team_moves -team_ends cancel"],
  ["cancelling", {status: "cancelling"}, null, "-team_moves home -team_moves -team_ends null"],
  ["approval", {status: "awaiting_approval"}, {kind: "approval", max_revisions: 2}, "-no_return changes? home approve? reject"],
  ["approval, second round", {status: "awaiting_approval"}, {kind: "approval", max_revisions: 2, revisions: 1}, "-no_return changes? home approve? reject"],
  ["approval without rounds left", {status: "awaiting_approval"}, {kind: "approval", max_revisions: 2, revisions: 2}, "-no_return -no_rounds home approve? reject"],
  ["approval of a workflow without rounds", {status: "awaiting_approval"}, {kind: "approval"}, "-no_return -no_rounds home approve? reject"],
  ["approval, inbox not read yet", {status: "awaiting_approval"}, undefined, "-no_return changes? home approve? reject"],
  ["failed", {status: "failed"}, failure, "-no_return retry home handle? null"],
  ["failed, inbox not read yet", {status: "failed"}, undefined, "-no_return retry home handle? null"],
  ["failed resolution", {status: "failed", ...resolution}, failure, "-no_return resolve:t_0 home handle? null"],
  ["interrupted, holds its project", {status: "interrupted"}, held, "-no_return recover home keep? null"],
  ["interrupted, retains its work", {status: "interrupted", handled: true}, retained, "-no_return recover home keep? null"],
  ["interrupted resolution, holds", {status: "interrupted", ...resolution}, held, "-no_return -decide_first home keep? null"],
  ["interrupted branch, holds", {status: "interrupted", ...branch}, held, "-no_return -part home keep? null"],
  ["interrupted, holds nothing", {status: "interrupted"}, failure, "-no_return retry home handle? null"],
  ["interrupted, inbox not read yet", {status: "interrupted"}, undefined, "-no_return open home open null"],
  ["ready to deliver", {status: "succeeded"}, {kind: "ready", into: "main"}, "-was_done -ended home deliver? null"],
  ["ready, without a branch", {status: "succeeded"}, {kind: "ready"}, "-was_done -ended home -no_branch null"],
  ["delivery with conflicts", {status: "succeeded"}, {kind: "delivery", conflicts: ["a.go"]}, "-was_done resolve home redeliver? null"],
  ["delivery whose check failed", {status: "succeeded"}, {kind: "delivery"}, "-was_done -no_conflict home redeliver? null"],
  ["login", {status: "paused", reason: "login_required"}, {kind: "paused", reason: "login_required"}, "-no_return open home open cancel"],
  ["path to choose", {status: "paused", reason: "decision_needed"}, {kind: "paused", reason: "decision_needed"}, "-no_return open home open cancel"],
  ["coordinator without turns", {status: "waiting"}, {kind: "coordinator"}, "-no_return open home open cancel"],
  ["failed and handled", {status: "failed", handled: true}, null, "-no_return retry -comes_alone home null"],
  ["failed and replaced", {status: "failed", superseded: true}, null, "-no_return -replaced -comes_alone home null"],
  ["failed branch", {status: "failed", handled: true, ...branch}, null, "-no_return -part -comes_alone home null"],
  ["cancelled", {status: "cancelled"}, null, "-no_return retry -comes_alone home null"],
  ["cancelled resolution", {status: "cancelled", ...resolution}, null, "-no_return resolve:t_0 -comes_alone home null"],
  ["rejected", {status: "rejected"}, null, "-no_return retry -comes_alone home null"],
  ["done", {status: "succeeded"}, null, "-finished -finished -finished home null"],
  ["delivered", {status: "succeeded", integration: {state: "delivered"}}, null, "-finished -finished -finished home null"],
  ["interrupted and recovered", {status: "interrupted", handled: true}, null, "-finished -finished -finished home null"],
];
const words = (move) => !move ? "home" : move.refused ? "-" + move.refused : move.action + (move.asks ? "?" : "") + (move.of ? ":" + move.of : "");
for (const [name, task, item, want] of cases) {
  const full = {id: "t_1", ...task};
  const moves = logic.boardMoves(full, item);
  assert.equal([...["queued", "working", "needs", "done"].map((column) => words(moves[column])), String(moves.end)].join(" "), want, name);
  if (moves.queued?.refused === "approve_first") continue;
  const columns = logic.boardColumns([full], item === undefined ? null : new Set(item ? ["t_1"] : []));
  assert.equal(columns[["queued", "working", "needs", "done"].find((column) => !moves[column])].length, 1, name + ": home is where the board draws it");
}
`, "logic.js")
}

// The window knows a resolution by the words that the daemon refuses to submit again.
func TestBoardKnowsTheResolutionsOfTheDaemon(t *testing.T) {
	t.Parallel()
	state, err := os.ReadFile("../internal/tasks/state.go")
	if err != nil {
		t.Fatal(err)
	}
	words := regexp.MustCompile(`const ResolutionStart = ("[^"]+")`).FindSubmatch(state)
	if len(words) != 2 || !strings.Contains(readFrontend(t, "logic.js"), "const resolutionStart = "+string(words[1])) {
		t.Errorf("logic.js does not start a resolution with %s", words)
	}
}

// boardPage is a page with the elements of the board that its moves need: a tree of nodes with classes,
// selectors and events that bubble. draw() draws the board again as the window does, without its marks.
const boardPage = fakeWindow + `
class Node {
  constructor(tag) {
    Object.assign(this, {tag, parent: null, children: [], dataset: {}, attributes: {}, style: {}, listeners: {}, classes: new Set(), words: "", hidden: false, disabled: false});
    this.classList = {
      contains: (name) => this.classes.has(name), add: (name) => this.classes.add(name),
      toggle: (name, on) => { on ? this.classes.add(name) : this.classes.delete(name); },
    };
  }
  get className() { return [...this.classes].join(" "); }
  set className(value) { this.classes = new Set(value.split(" ").filter(Boolean)); }
  get textContent() { return this.words + this.children.map((child) => child.textContent).join(""); }
  set textContent(value) { this.words = String(value); this.children = []; }
  append(...nodes) { for (const node of nodes) { node.remove(); node.parent = this; this.children.push(node); } }
  remove() {
    if (!this.parent) return;
    this.parent.children.splice(this.parent.children.indexOf(this), 1);
    this.parent = null;
    if (page.active && !page.body.contains(page.active)) page.active = page.body;
  }
  replaceChildren(...nodes) { for (const child of [...this.children]) child.remove(); this.append(...nodes); }
  contains(node) { return node === this || Boolean(node?.parent) && this.contains(node.parent); }
  setAttribute(name, value) { this.attributes[name] = value; }
  getAttribute(name) { return this.attributes[name] ?? null; }
  removeAttribute(name) { delete this.attributes[name]; if (name === "data-task") delete this.dataset.task; }
  cloneNode() {
    const copy = new Node(this.tag);
    copy.className = this.className;
    copy.words = this.words;
    Object.assign(copy.dataset, this.dataset);
    copy.append(...this.children.map((child) => child.cloneNode()));
    return copy;
  }
  is(part) {
    const pieces = part.match(/^[a-z]+|#[\w-]+|\.[\w-]+|\[[^\]]+\]|:enabled/g);
    return pieces.every((piece) => {
      if (piece[0] === "#") return this.id === piece.slice(1);
      if (piece[0] === ".") return this.classes.has(piece.slice(1));
      if (piece === ":enabled") return !this.disabled;
      if (piece[0] !== "[") return this.tag === piece;
      const [, name, value] = piece.match(/^\[data-(\w+)(?:="(.*)")?\]$/);
      return name in this.dataset && (value === undefined || this.dataset[name] === value);
    });
  }
  matches(selector) {
    return selector.split(", ").some((path) => {
      const parts = path.split(" ");
      if (!this.is(parts.pop())) return false;
      let node = this.parent;
      for (const part of parts.reverse()) {
        while (node && !node.is(part)) node = node.parent;
        if (!node) return false;
        node = node.parent;
      }
      return true;
    });
  }
  closest(selector) { return this.matches(selector) ? this : this.parent?.closest(selector) ?? null; }
  querySelectorAll(selector) { return this.children.flatMap((child) => [...(child.matches(selector) ? [child] : []), ...child.querySelectorAll(selector)]); }
  querySelector(selector) { return this.querySelectorAll(selector)[0] ?? null; }
  addEventListener(type, run) { (this.listeners[type] ??= []).push(run); }
  removeEventListener(type, run) { this.listeners[type] = (this.listeners[type] ?? []).filter((other) => other !== run); }
  getBoundingClientRect() { return {left: 10, top: 20, right: 110, bottom: 60, width: 100, height: 40}; }
  setPointerCapture() {}
  focus() { page.active = this; fire("focusin", this); }
  click() { fire("click", this); }
}
const page = {captures: {}, bubbles: {}, active: null, under: null, body: new Node("body")};
page.active = page.body;

// fire sends an event through the page: first who captures it, then the node and what holds it.
function fire(type, target, extra = {}) {
  const event = {type, target, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }, ...extra};
  for (const run of page.captures[type] ?? []) if (!event.stopped) run(event);
  for (let node = target; node && !event.stopped; node = node.parent) {
    for (const run of [...(node.listeners[type] ?? []), ...(node["on" + type] ? [node["on" + type]] : [])]) run(event);
  }
  for (const run of page.bubbles[type] ?? []) if (!event.stopped) run(event);
  return event;
}

const names = ["queued", "working", "needs", "done"];
const make = (tag, classes = "", words = "") => { const node = new Node(tag); node.className = classes; node.words = words; return node; };
const byId = {};
const $ = (id) => byId[id] ??= Object.assign(make("div"), {id});

function openBoard(tasks, items = []) {
  page.captures = {}; page.bubbles = {}; page.body.children = []; page.active = page.body;
  for (const id of Object.keys(byId)) delete byId[id];
  page.body.append($("start-waiting"), $("work-board"), $("elsewhere"));
  const {context} = makeWindow();
  const calls = [], frames = [];
  let watch, timer;
  const listen = (type, run, capture) => (page[capture === true ? "captures" : "bubbles"][type] ??= []).push(run);
  const document = {addEventListener: listen, createElement: (tag) => new Node(tag), body: page.body, elementFromPoint: () => page.under, get activeElement() { return page.active; }};
  Object.assign(context, {
    document, $, calls, GoWorkerLogic: require(process.argv[1]), CSS: {escape: String}, icon: (name) => make("svg", "icon-" + name),
    place: (node, left, top) => Object.assign(node.style, {left, top}), matchMedia: () => ({matches: true}),
    setTimeout: (run, wait) => { timer = {run, wait}; return 1; }, clearTimeout: () => { timer = null; },
    requestAnimationFrame: (run) => frames.push(run), cancelAnimationFrame: () => { frames.length = 0; },
    MutationObserver: class { constructor(run) { watch = run; } observe() {} takeRecords() {} },
    currentSnapshot: {tasks, hub: {}}, activeTab: "work", selectedTaskId: null, daemonLive: () => true, cancellableStatuses: new Set(["queued", "running", "paused"]),
    sentBatchesOf: () => context.sent ?? [], sent: null, pendingRecoveryConfirm: null, startRejecting: "", startRejectFocus: false,
  });
  context.window = Object.assign(context.win = {innerHeight: 800, innerWidth: 1200, scrollX: 0, scrollY: 0}, {addEventListener: () => {}, scrollBy: ({top}) => { context.win.scrollY += top; }});
  const saysError = (words) => { const node = $("action-feedback"); node.hidden = !words; node.className = words ? "tone-red" : ""; node.textContent = words; };
  const answers = {};
  load(context, ...process.argv.slice(2));
  Object.assign(context, {
    patchChildren: (node, next) => node.replaceChildren(...next), setFeedback: (words) => saysError(words), needs: () => items && {items},
    waitsToStart: (task) => task.reason === "start_approval",
    sendAction: async (url, body) => { calls.push(url + (body ? JSON.stringify(body) : "")); await answers.wait; if (answers.error) saysError(answers.error); },
    sendStart: async ({id}, decision) => { calls.push("start " + id + " " + decision); },
    refreshState: async () => { answers.next?.(); draw(); }, loadInbox: async () => {}, renderBoard: () => calls.push("renderBoard"),
    renderRecoveryBanner: () => calls.push("banner"), loadTaskSteps: async (id) => calls.push("detail " + id),
  });
  for (const name of ["openTask", "openQuestion", "openDecisionMode", "resolveDelivery", "openHandleDialog"]) context[name] = (id) => { calls.push(name + " " + id); if (name === "openTask") context.selectedTaskId = id; };
  for (const id of ["deliver-button", "cancel-task-button"]) $(id).onclick = () => calls.push("press " + id);
  $("deliver-confirm").hidden = true;

  // The window keeps the elements of a card that stays in its column, and sets their classes again.
  function draw() {
    const waits = context.currentSnapshot.tasks.filter((task) => task.reason === "start_approval");
    const columns = context.GoWorkerLogic.boardColumns(context.currentSnapshot.tasks.filter((task) => !waits.includes(task)), items && new Set(items.map((item) => item.task_id)));
    $("start-waiting").replaceChildren(...waits.map((task) => {
      const row = make("li", "start-row"), actions = make("div", "start-actions");
      row.dataset.key = task.id;
      actions.append(make("input"));
      row.append(make("button", "start-title", task.id), actions);
      return row;
    }));
    if (!$("work-board").children.length) $("work-board").append(...names.map((name) => { const column = make("section"); column.append(make("div", "board-drop"), make("ol")); return column; }));
    names.forEach((name, i) => {
      const column = $("work-board").children[i], [zone, list] = column.children;
      column.className = "board-column board-" + name;
      zone.replaceChildren();
      const old = new Map(list.children.map((card) => [card.dataset.task, card]));
      const cards = columns[name].map(({id}) => old.get(id) ?? card(id));
      for (const node of cards) { node.className = "board-card"; node.querySelector(".board-card-error")?.remove(); node.querySelector(".board-card-menu").setAttribute("aria-expanded", "false"); }
      for (const node of [...list.children]) if (!cards.includes(node)) node.remove();
      for (const node of cards) if (!list.contains(node)) list.append(node);
    });
    watch?.();
  }
  function card(id) {
    const node = make("article"), title = make("button", "board-card-title", id);
    node.dataset.task = id;
    title.onclick = () => context.openTask(id);
    node.append(title, make("button", "board-card-menu"));
    return node;
  }
  draw();
  const at = (id, part = ".board-card-title") => page.body.querySelector('[data-task="' + id + '"]')?.querySelector(part);
  const column = (name) => $("work-board").querySelector(".board-" + name);
  const pointer = (type, target, x, y, extra = {}) => fire("pointer" + type, target, {pointerId: 1, isPrimary: true, button: 0, buttons: 1, pointerType: "mouse", clientX: x, clientY: y, ...extra});
  return {
    context, calls, frames, answers, draw, at, column, pointer, timer: () => timer,
    said: () => $("selection-announcement").textContent, ghosts: () => page.body.querySelectorAll(".board-ghost").length, menu: () => page.body.querySelector(".board-menu"),
    key: (key, target = page.active) => fire("keydown", target, {key}),
    // take lifts a card and holds it over a column, and drop lets go. A browser may click a card then.
    take(id, name, extra) { pointer("down", at(id) ?? page.body.querySelector(".start-title"), 50, 400, extra); page.under = column(name); pointer("move", $("elsewhere"), 60, 400, extra); },
    drop() { pointer("up", $("elsewhere"), 60, 400); fire("click", page.body.querySelector(".board-card-title"), {detail: 1}); },
  };
}
const settle = () => new Promise((done) => setImmediate(done));
const run = (test) => test().catch((error) => { console.error(error); process.exitCode = 1; });
`

func runBoardPage(t *testing.T, script string) {
	t.Helper()
	runNode(t, boardPage+"run(async () => {\n"+script+"\n});\n", "logic.js", "app/ui.js", "app/views/board_moves.js")
}

func TestBoardDragShowsWhereACardGoes(t *testing.T) {
	t.Parallel()
	runBoardPage(t, `
const board = openBoard([{id: "t_1", status: "failed"}, {id: "t_2", status: "queued"}], [{kind: "failure", task_id: "t_1"}]);
const marks = () => names.map((name) => [...board.column(name).classes].filter((mark) => mark.startsWith("is-")).join(" ") + "|" + board.column(name).querySelector(".board-drop").textContent);
const none = ["|", "|", "|", "|"];

// Less than six pixels is a click, and it opens the task.
board.pointer("down", board.at("t_1"), 50, 400);
board.pointer("move", board.at("t_1"), 55, 400);
assert.equal(board.ghosts(), 0);
board.pointer("up", board.at("t_1"), 55, 400);
fire("click", board.at("t_1"), {detail: 1});
assert.deepEqual(board.calls, ["openTask t_1"]);
board.context.selectedTaskId = null;

board.take("t_1", "working");
const want = ["is-closed|board.move.no.no_return", 'is-target is-over|board.move.drop{"verb":"board.move.do.retry"}', "is-home|", "is-target|board.move.do.handle"];
assert.deepEqual(marks(), want);
assert.ok($("work-board").classes.has("is-moving"));
assert.ok(board.at("t_1").parent.classes.has("is-held"));
const ghost = page.body.querySelector(".board-ghost");
assert.deepEqual([ghost.attributes["aria-hidden"], ghost.inert, "task" in ghost.dataset, ghost.style.left, ghost.style.top], ["true", true, false, 20, 20]);

// A redraw sets the classes again, and even then the drag goes on.
board.draw();
assert.deepEqual(marks(), want);
assert.ok(board.at("t_1").parent.classes.has("is-held"));

// Escape puts the card back. The other keys do nothing, and letting go does not open the task.
assert.equal(board.key("n").stopped, true);
assert.equal(board.ghosts(), 1);
board.key("Escape");
board.drop();
assert.deepEqual([board.ghosts(), marks(), $("work-board").className, board.calls.length], [0, none, "", 1]);

for (const [name, end] of [
  ["the browser takes the pointer", () => board.pointer("cancel", $("elsewhere"), 0, 0)],
  ["the task is gone", () => { board.context.currentSnapshot.tasks = [{id: "t_2", status: "queued"}]; board.draw(); }],
]) {
  board.take("t_1", "working");
  end();
  assert.equal(board.ghosts(), 0, name);
  assert.deepEqual(marks(), none, name);
  board.drop();
  assert.equal(board.calls.length, 1, name);
}

// The button went up outside the window before the drag began.
board.pointer("down", board.at("t_2"), 50, 400);
board.pointer("move", $("elsewhere"), 200, 400, {buttons: 0});
assert.equal(board.ghosts(), 0);

// Near an edge the page scrolls.
board.take("t_2", "done");
board.pointer("move", $("elsewhere"), 60, 790);
board.frames.shift()();
assert.ok(board.context.win.scrollY > 0);
board.key("Escape");
assert.equal(board.frames.length, 0);
`)
}

func TestBoardDragWithAFinger(t *testing.T) {
	t.Parallel()
	runBoardPage(t, `
const finger = {pointerType: "touch"};
const board = openBoard([{id: "t_1", status: "failed"}], [{kind: "failure", task_id: "t_1"}]);
const touchmove = () => fire("touchmove", board.at("t_1")).defaultPrevented;

// A finger that moves at once scrolls the page.
board.pointer("down", board.at("t_1"), 50, 400, finger);
assert.equal(board.timer().wait, 350);
assert.equal(touchmove(), false);
board.pointer("move", board.at("t_1"), 50, 380, finger);
assert.deepEqual([board.timer(), board.ghosts()], [null, 0]);

// One that holds still takes the card, and the page stays.
board.pointer("down", board.at("t_1"), 50, 400, finger);
page.under = board.column("needs");
board.timer().run();
assert.equal(board.ghosts(), 1);
assert.equal(touchmove(), true);
page.under = board.column("working");
board.pointer("up", board.at("t_1"), 60, 400, finger);
await settle();
assert.deepEqual(board.calls, ["./tasks/t_1/retry"]);
assert.equal(touchmove(), false);
`)
}

// Each drop runs the action that the window has, or opens its question.
func TestBoardDropRunsTheAction(t *testing.T) {
	t.Parallel()
	runBoardPage(t, `
const ready = {kind: "ready", task_id: "t_1", into: "main"};
for (const [name, task, item, column, want] of [
  ["approve the start", {status: "paused", reason: "start_approval"}, null, "working", ["start t_1 approve"]],
  ["approve", {status: "awaiting_approval"}, {kind: "approval", max_revisions: 1}, "done", ["openTask t_1", "openDecisionMode approve"]],
  ["request changes", {status: "awaiting_approval"}, {kind: "approval", max_revisions: 1}, "working", ["openTask t_1", "openDecisionMode changes"]],
  ["retry", {status: "failed"}, {kind: "failure"}, "working", ["./tasks/t_1/retry"]],
  ["retry a cancelled one", {status: "cancelled"}, null, "working", ["./tasks/t_1/retry"]],
  ["handle", {status: "failed"}, {kind: "failure"}, "done", ["openHandleDialog t_1"]],
  ["recover", {status: "interrupted"}, {kind: "failure", holds: "app"}, "working", ["./tasks/t_1/recovery/retry"]],
  ["keep", {status: "interrupted"}, {kind: "failure", holds: "app"}, "done", ["banner"]],
  ["deliver", {status: "succeeded"}, ready, "done", ["openTask t_1", "detail t_1", "press deliver-button"]],
  ["deliver again", {status: "succeeded"}, {kind: "delivery"}, "done", ["openTask t_1", "detail t_1", "press deliver-button"]],
  ["send back", {status: "succeeded"}, {kind: "delivery", conflicts: ["a.go"]}, "working", ["resolveDelivery t_1"]],
  ["send back what a resolution left", {status: "failed", base_task: "t_0", acceptance: "The task was already done and approved, but"}, {kind: "failure"}, "working", ["resolveDelivery t_0"]],
  ["sign in", {status: "paused", reason: "login_required"}, {kind: "paused"}, "done", ["openTask t_1"]],
  ["choose a path", {status: "paused", reason: "decision_needed"}, {kind: "paused"}, "working", ["openQuestion t_1"]],
]) {
  const board = openBoard([{id: "t_1", ...task}], item ? [{task_id: "t_1", ...item}] : []);
  board.take("t_1", column);
  board.drop();
  await settle();
  assert.deepEqual(board.calls, want, name);
  assert.equal(board.ghosts(), 0, name);
}

// A refused drop sends nothing, says why, and leaves the focus on the card. So does its own column, in silence.
const refused = openBoard([{id: "t_1", status: "queued"}]);
refused.take("t_1", "queued");
refused.drop();
assert.equal(refused.said(), "");
refused.take("t_1", "done");
refused.drop();
assert.match(refused.said(), /board\.move\.no\.not_done$/);
assert.deepEqual([refused.calls, page.active], [[], refused.at("t_1")]);

// Without a branch to offer, the page of the task stays without a question.
const hidden = openBoard([{id: "t_1", status: "succeeded"}], [ready]);
$("deliver-button").hidden = true;
hidden.take("t_1", "done");
hidden.drop();
await settle();
assert.deepEqual(hidden.calls, ["openTask t_1", "detail t_1"]);
`)
}

func TestBoardWaitsForTheDaemon(t *testing.T) {
	t.Parallel()
	runBoardPage(t, `
const failed = {id: "t_1", status: "failed"};
const items = [{kind: "failure", task_id: "t_1"}];
const board = openBoard([failed], items);
let answer;
board.answers.wait = new Promise((done) => { answer = done; });
board.take("t_1", "working");
board.drop();
board.draw();
const card = board.at("t_1").parent;
assert.ok(board.column("needs").contains(card), "the card stays until the daemon says otherwise");
assert.ok(card.classes.has("is-sending"));

// Meanwhile the card cannot move again.
board.take("t_1", "done");
assert.equal(board.ghosts(), 0);
board.pointer("up", $("elsewhere"), 60, 400);
board.key("m", board.at("t_1"));
assert.equal(board.menu(), null);

// The next state puts it in its column, as a new element, and the focus follows it.
board.at("t_1").focus();
board.answers.next = () => { items.length = 0; board.context.currentSnapshot.tasks = [{...failed, superseded: true}]; };
answer();
await settle();
assert.ok(board.column("done").contains(board.at("t_1")));
assert.notEqual(board.at("t_1").parent, card);
assert.equal(board.at("t_1").parent.classes.has("is-sending"), false);
assert.equal(page.active, board.at("t_1"));
assert.deepEqual(board.calls, ["./tasks/t_1/retry"]);

// An error stays on the card, also after a redraw, until the task changes.
const broken = openBoard([failed], [{kind: "failure", task_id: "t_1"}]);
broken.answers.error = "There is no room.";
broken.take("t_1", "working");
broken.drop();
await settle();
broken.draw();
const why = () => broken.at("t_1", ".board-card-error")?.textContent;
assert.equal(why(), "There is no room.");
assert.ok(broken.column("needs").contains(broken.at("t_1")));
broken.context.currentSnapshot.tasks = [{id: "t_1", status: "cancelled"}];
broken.draw();
assert.equal(why(), undefined);
`)
}

func TestBoardFromTheKeyboard(t *testing.T) {
	t.Parallel()
	runBoardPage(t, `
const tasks = [
  {id: "t_1", seq: 1, status: "queued"}, {id: "t_2", seq: 2, status: "queued"},
  {id: "t_3", seq: 3, status: "failed"}, {id: "t_4", seq: 4, status: "succeeded"}, {id: "t_5", seq: 5, status: "paused", reason: "start_approval"},
];
const items = [{kind: "failure", task_id: "t_3"}];
const board = openBoard(tasks, items);
const at = () => page.active.closest("[data-task]")?.dataset.task;

// The arrows go between the cards, and across a column that has none.
board.at("t_1").focus();
for (const [key, want] of [["ArrowUp", "t_1"], ["ArrowDown", "t_2"], ["ArrowDown", "t_2"], ["ArrowRight", "t_3"], ["ArrowRight", "t_4"], ["ArrowRight", "t_4"], ["ArrowLeft", "t_3"], ["ArrowLeft", "t_1"]]) {
  board.key(key);
  assert.equal(at(), want, key);
}
assert.equal(board.key("Enter").defaultPrevented, false, "Enter presses the title, which opens the task");

// Space and M open the moves that the card has, and Escape goes back to it.
const entries = () => board.menu().children.map((node) => [node.tag, node.className, node.textContent].join("|"));
for (const key of [" ", "m", "M"]) {
  board.at("t_3").focus();
  assert.equal(board.key(key).defaultPrevented, true);
  assert.deepEqual(entries(), ["small||board.move.to", "button||work.board.workingboard.move.do.retry", "button||work.board.doneboard.move.do.handle"], key);
  assert.equal(page.active, board.menu().children[1]);
  board.key("ArrowUp");
  assert.equal(page.active, board.menu().children[2]);
  board.key("ArrowDown");
  assert.equal(page.active, board.menu().children[1]);
  board.key("Escape");
  assert.deepEqual([board.menu(), at()], [null, "t_3"], key);
}

// The Space that opens the menu does not pick its first entry when it goes up.
board.key(" ");
assert.equal(fire("keyup", page.active, {key: " "}).defaultPrevented, true);
board.key(" ");
assert.equal(fire("keyup", page.active, {key: " "}).defaultPrevented, false);
page.active.click();
await settle();
assert.deepEqual([board.calls, board.menu(), at()], [["./tasks/t_3/retry"], null, "t_3"]);

// Writing the reason of a rejection above the board is only writing.
board.key("m", page.body.querySelector("input"));
assert.equal(board.menu(), null);
`)
}

func TestBoardMenu(t *testing.T) {
	t.Parallel()
	runBoardPage(t, `
const open = (task, item) => {
  const board = openBoard([{id: "t_1", ...task}], item ? [{task_id: "t_1", ...item}] : []);
  fire("click", board.at("t_1", ".board-card-menu"), {detail: 1});
  return board;
};
const more = (board) => board.at("t_1", ".board-card-menu");

// Its button opens it, says so also after a redraw, and closes it. So does a press elsewhere.
const board = open({status: "running"});
assert.deepEqual(board.menu().children.map((node) => [node.tag, node.className, node.textContent].join("|")), ["small||board.move.none", "hr||", "button|is-danger|task.cancel"]);
board.draw();
assert.equal(more(board).attributes["aria-expanded"], "true");
fire("pointerdown", more(board));
fire("click", more(board), {detail: 1});
assert.deepEqual([board.menu(), more(board).attributes["aria-expanded"], page.active], [null, "false", more(board)]);
fire("click", more(board), {detail: 1});
fire("pointerdown", $("elsewhere"));
assert.equal(board.menu(), null);

// It goes away when the task changes under it. A move picked before that sends nothing.
fire("click", more(board), {detail: 1});
board.context.currentSnapshot.tasks = [{id: "t_1", status: "succeeded"}];
board.draw();
assert.equal(board.menu(), null);
board.context.makeBoardMove("t_1", "working", {action: "retry"});
assert.match(board.said(), /board\.move\.changed$/);
assert.deepEqual(board.calls, []);

// Without the daemon, only what opens a page works.
const offline = openBoard([{id: "t_1", status: "failed"}], [{kind: "failure", task_id: "t_1"}]);
offline.context.daemonLive = () => false;
fire("click", more(offline), {detail: 1});
assert.deepEqual(offline.menu().querySelectorAll("button").map((item) => item.disabled), [true, false]);

// The entry at the end cancels or rejects, with the question that the window has for it.
for (const [name, task, item, want] of [
  ["cancel", {status: "running"}, null, ["./tasks/t_1/cancel"]],
  ["reject an approval", {status: "awaiting_approval"}, {kind: "approval"}, ["openTask t_1", "openDecisionMode reject"]],
]) {
  const ends = open(task, item);
  ends.menu().querySelector(".is-danger").click();
  await settle();
  assert.deepEqual(ends.calls, want, name);
}
const waits = open({status: "waiting"});
waits.context.GoWorkerLogic = {...waits.context.GoWorkerLogic, stoppedWith: () => [{id: "t_2"}]};
waits.menu().querySelector(".is-danger").click();
assert.deepEqual(waits.calls, ["openTask t_1", "press cancel-task-button"], "a cancel that stops more tasks lists them first");
const start = openBoard([{id: "t_1", status: "paused", reason: "start_approval"}]);
start.key("m", page.body.querySelector(".start-title"));
start.menu().querySelector(".is-danger").click();
assert.deepEqual([start.calls, start.context.startRejecting], [["renderBoard"], "t_1"]);
`)
}
