"use strict";

// The graph of the workflow editor, from top to bottom. Every step is a card, the lines say what comes
// next, and a dashed line at the side goes back to the step that a later one repeats. A step is dragged
// to another line, a new one from the bar above, and a loop from the round handle of a step to an
// earlier one. The handle is also a menu with the steps that it can go back to. The branches of a parallel
// step open from one point and close in another, side by side or one under another when the graph is narrow.

const graphCard = { w: 200, h: 58 };
const graphZooms = [0.5, 0.65, 0.8, 1, 1.25];
const newStepKinds = ["agent", "check", "tool", "action", "workflow", "parallel", "approval", "decision"];
const readableZoom = 0.65;
let graphZoom = 1;

// ---- What the graph can change ---------------------------------------------------

// graphPlace is the list of steps with a key: that of the workflow, "", or that of a path or a branch.
function graphPlace(key) {
  if (!key) return { list: workflowEditorState.steps, inside: [] };
  for (const { step, branches } of GoWorkerLogic.placedSteps(workflowEditorState.steps)) {
    const path = GoWorkerLogic.lanesOf(step).find((item) => item.uid === key);
    if (path) return { list: path.steps, inside: [...branches.map((branch) => branch.step), step] };
  }
  return null;
}

// fitsIn says that a step, or a new one of a kind, can go to a place. A step does not move to where it
// already is.
function fitsIn({ step, kind }, key, index) {
  const { list, inside } = graphPlace(key);
  return step ? stepFits(step, inside) && list[index] !== step && list[index - 1] !== step : kindFits(kind, inside);
}

// fixerOf is the agent that repairs what a check finds: the one right before it.
function fixerOf(check) {
  const { list, index } = placeOf(check);
  return list[index - 1]?.type === "agent" ? list[index - 1] : null;
}

// loopTargets lists the earlier steps that a step can send the work back to.
function loopTargets(step) {
  if (step.type === "check") return [fixerOf(step)].filter(Boolean).map(({ id }) => id);
  if (!["agent", "approval"].includes(step.type)) return [];
  return earlierSteps(step).filter(({ type, sure, near }) => type === "agent" && sure && near).map(({ id }) => id);
}

// stepLoops lists the lines that go back from a step. An approval always has one: what the person
// asks to change goes to the last agent, or to the step they chose.
function stepLoops(step) {
  if (step.type === "agent" && step.rework) {
    return [{ id: step.rework.step, kind: "rework", text: tn("flow.loop.times", { count: Number(step.rework.max_rounds) || 2 }) }];
  }
  if (step.type === "approval") {
    const id = step.revise || loopTargets(step).at(-1);
    return id ? [{ id, kind: "revise", text: t("flow.loop.you") }] : [];
  }
  const fixer = step.type === "check" ? fixerOf(step) : null;
  const times = Number(fixer?.max_fix_attempts) || 0;
  return times > 0 ? [{ id: fixer.id, kind: "fix", text: tn("flow.loop.fix", { count: times }) }] : [];
}

// newLoop is a loop with an answer to decide it. A step without one gets a verdict and its findings.
function newLoop(step, target) {
  let field = step.outputFields.find(({ kind, choices }) => kind === "choice" && choices.split(",").filter((one) => one.trim()).length > 1);
  if (!field) {
    field = { ...newEditorField(), name: freeFieldName(step, "verdict"), kind: "choice", choices: "approve, changes" };
    step.outputFields.push(field, { ...newEditorField(), name: freeFieldName(step, "findings"), required: false, max_bytes: "4000" });
  }
  const choices = field.choices.split(",").map((one) => one.trim());
  return { step: target, field: field.uid, equals: choices.includes("changes") ? "changes" : choices.at(-1), max_rounds: "2" };
}

function freeFieldName(step, base) {
  return GoWorkerLogic.freeId(base, new Set(step.outputFields.map(({ name }) => name.trim())));
}

// sendBack makes a step send the work back to an earlier one.
function sendBack(step, target) {
  changeGraph(t("flow.loop.added", { step: stepTitle(step), target: stepTitleOf(target) }), () => {
    if (step.type === "approval") step.revise = target;
    else if (step.type === "check") fixerOf(step).max_fix_attempts = "2";
    else step.rework = step.rework ? { ...step.rework, step: target } : newLoop(step, target);
  });
  openLoop(step);
}

// openLoop shows where a loop is set. That of a check belongs to the agent that repairs.
function openLoop(step) {
  workflowEditorState.open = (step.type === "check" ? fixerOf(step) : step).uid;
  renderEditorSteps();
  focusFlow(workflowEditorState.open, step.type === "check" ? ".step-fix-attempts-input" : ".step-loop-group select");
}

// changeGraph makes a change that the person can undo.
function changeGraph(text, change) {
  const before = structuredClone(workflowEditorState.steps);
  const { open } = workflowEditorState;
  change();
  cleanStepRefs(workflowEditorState.steps);
  renderEditorSteps();
  offerUndo(text, () => {
    workflowEditorState.steps = before;
    workflowEditorState.open = open;
    renderEditorSteps();
  });
  announceFlow(text);
}

// moveTo takes a step from its place to another one.
function moveTo(step, list, index) {
  const own = placeOf(step);
  own.list.splice(own.index, 1);
  list.splice(list === own.list && index > own.index ? index - 1 : index, 0, step);
}

// ---- Drawing ---------------------------------------------------------------------

function renderEditorMap() {
  const { steps, open } = workflowEditorState;
  const placed = GoWorkerLogic.placedSteps(steps);
  const owner = new Map(placed.flatMap(({ step }) => GoWorkerLogic.lanesOf(step).map((path) => [path, step])));
  const box = $("workflow-map");
  // The branches go side by side while the whole graph fits. Then they go down, first the widest ones.
  let map, starts, width;
  for (const room of [Infinity, graphRoom(), 0]) {
    map = GoWorkerLogic.graphLayout(steps, { card: graphCard, text: (path) => pathTitle(owner.get(path), path), loopsOf: stepLoops, room });
    starts = graphTriggers(map.nodes[0]);
    width = Math.max(starts.left, map.left) + Math.max(map.width - map.left, starts.right);
    if (width <= graphRoom()) break;
  }
  const { stop: focused, trigger: onTrigger } = document.activeElement?.dataset ?? {};

  const svg = svgNode("svg", { viewBox: `0 0 ${map.width} ${map.height}`, width: map.width, height: map.height, class: "flow-map-lines", "aria-hidden": "true" });
  svg.append(arrowHead());
  const left = Math.max(starts.left, map.left), top = Math.max(starts.top, map.top);
  svg.append(...starts.paths);
  for (const { d } of map.edges) svg.append(svgNode("path", { d, class: "flow-edge" }));
  for (const { d, kind } of map.loops) svg.append(svgNode("path", { d, class: `graph-loop is-${kind}`, "marker-end": "url(#graph-arrow)" }));
  for (const { x, y } of map.caps) svg.append(svgNode("circle", { cx: x, cy: y, r: 5, class: "flow-cap flow-cap-end" }));

  // The cards are in the order of the steps, so that is the order of the keyboard.
  const parts = new Map();
  for (const node of map.nodes) parts.set(node.key, graphNode(node, open));
  for (const { key, path, x, y, w, last } of map.labels) {
    const step = owner.get(path);
    const tag = graphStop(key, `flow-tag${last ? " is-else" : ""}${step.branches ? " is-branch" : ""}`, open);
    tag.textContent = tag.title = pathTitle(step, path);
    if (!step.branches) {
      parts.set(key, [place(tag, x, y - 12, w)]);
      continue;
    }
    const menu = branchMenu(step, path);
    menu.classList.add("graph-branch-menu");
    parts.set(key, [place(tag, x, y - 12, w - 28), place(menu, x + w - 24, y - 12)]);
  }
  const order = (list) => list.flatMap((step) => [step.uid, ...GoWorkerLogic.lanesOf(step).flatMap((path) => [path.uid, ...order(path.steps)])]);
  const loops = map.loops.map(({ key, x, y, text, kind }) => {
    const label = flowButton(`graph-loop-label is-${kind}`, text, () => openLoop(placed.find(({ step }) => step.uid === key).step));
    label.tabIndex = -1;
    return place(label, x, y);
  });
  const adds = map.adds.map(({ key, x, y }) => {
    const { step } = placed.find((one) => one.step.uid === key);
    const add = flowButton("graph-add-branch", t("flow.branch.add"), () => addBranch(step));
    add.setAttribute("aria-label", t("flow.branch.add_to", { name: decisionTitle(step) }));
    add.hidden = step.branches.length >= GoWorkerLogic.maxBranches;
    return place(add, x, y - 12);
  });
  const canvas = element("div", "graph-canvas");
  canvas.style.setProperty("--unzoom", 1 / graphZoom);
  canvas.style.width = `${map.width}px`;
  canvas.style.height = `${map.height}px`;
  canvas.style.transform = `scale(${graphZoom})`;
  canvas.style.left = `${left * graphZoom}px`;
  canvas.style.top = `${top * graphZoom}px`;
  canvas.append(svg, ...starts.nodes, ...["start", ...order(steps)].flatMap((key) => parts.get(key) ?? []), ...loops, ...map.slots.map(graphSlot), ...adds);
  const size = element("div", "graph-size");
  const height = top + map.height;
  size.style.width = `${width * graphZoom}px`;
  size.style.height = `${height * graphZoom}px`;
  size.append(canvas);
  box.replaceChildren(size);
  workflowEditorState.mapSize = { width, height };
  if (focused) graphCardOf(focused)?.focus({ preventScroll: true });
  else if (onTrigger) (box.querySelector(`[data-trigger="${onTrigger}"]`) ?? box.querySelector('[data-trigger="new"]')).focus({ preventScroll: true });
  $("workflow-zoom-level").textContent = `${Math.round(graphZoom * 100)}%`;
}

// graphRoom is how wide a graph can be to fit in the window at the smallest zoom that can be read.
function graphRoom() {
  const { clientWidth } = $("workflow-map");
  return clientWidth ? (clientWidth - 64) / readableZoom : Infinity;
}

function arrowHead() {
  const marker = svgNode("marker", { id: "graph-arrow", viewBox: "0 0 8 8", refX: 5, refY: 4, markerWidth: 7, markerHeight: 7, orient: "auto" });
  marker.append(svgNode("path", { d: "M0 0 8 4 0 8z" }));
  return marker;
}

function graphCardOf(key) {
  return $("workflow-map").querySelector(`[data-stop="${key}"]`);
}

// graphStop is a button that opens a step or a path in the panel.
function graphStop(key, className, open) {
  const node = flowButton(className + (key === open ? " is-picked" : ""), "", () => openStep(key));
  node.dataset.stop = key;
  if (key === open) node.setAttribute("aria-current", "step");
  return node;
}

function graphNode({ key, type, step, x, y }, open) {
  const card = graphStop(key, `graph-node flow-${type}`, open);
  const [title, what, who] = step ? stepSentence(step) : [t("flow.start"), $("workflow-start-what").textContent];
  const disc = element("span", "flow-disc");
  disc.append(icon(type));
  const words = element("span", "graph-words");
  words.append(element("span", "graph-title", title), element("span", "graph-what", who || what));
  // Where the work goes shows whole: a long name takes more lines, and then also the one below it.
  if (type === "workflow" && title.length > 18) words.classList.add("is-long");
  if (type === "workflow" && title.length > 36) words.children[1].hidden = true;
  card.append(disc, words);
  card.title = [title, what, who].filter(Boolean).join(" · ");
  card.setAttribute("aria-keyshortcuts", step ? "Alt+ArrowUp Alt+ArrowDown Delete" : "");
  place(card, x - graphCard.w / 2, y - graphCard.h / 2, graphCard.w);
  card.style.height = `${graphCard.h}px`;
  if (!step) return [card];
  card.onkeydown = (event) => graphKey(event, step);
  const targets = loopTargets(step);
  if (targets.length === 0) return [card];
  const handle = cardMenu(t("flow.loop.open", { step: title }), targets.toReversed().map((id) => [t("flow.loop.to", { step: stepTitleOf(id) }), () => sendBack(step, id)]));
  handle.classList.add("graph-handle");
  const grip = handle.children[0];
  grip.textContent = "↺";
  grip.title = t("flow.loop.handle");
  grip.dataset.loop = key;
  return [card, place(handle, x + graphCard.w / 2, y + 12)];
}

function stepTitleOf(id) {
  return stepTitle(GoWorkerLogic.placedSteps(workflowEditorState.steps).find(({ step }) => step.id === id).step);
}

// graphKey moves a card along its line, or takes it away.
function graphKey(event, step) {
  const delta = event.altKey ? { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[event.key] : 0;
  if (delta) {
    event.preventDefault();
    moveStep(step, delta, ".step-open");
  } else if (event.key === "Delete" || event.key === "Backspace") {
    event.preventDefault();
    const { list, index } = placeOf(step);
    if (GoWorkerLogic.lanesOf(step).length) deleteDecision(step, event.currentTarget);
    else removeStep(list, index, []);
  }
}

// graphSlot is the + on a line: it adds a step there, and takes the one that is dropped on it. At the end
// of a branch it says so in words.
function graphSlot({ list, index, x, y, last }) {
  const kinds = newStepKinds.filter((kind) => fitsIn({ kind }, list, index));
  const menu = cardMenu(t("flow.add_here"), kinds.map((kind) => [t(`workflows.steps.add_${kind}`).replace(/^\+ /, ""), () => addStep(kind, graphPlace(list).list, index)]));
  menu.classList.add("graph-slot");
  menu.children[0].textContent = last ? t("flow.path.add_step") : "+";
  if (last) menu.classList.add("is-last");
  menu.children[0].title = t("flow.add_here");
  menu.dataset.list = list;
  menu.dataset.index = index;
  return place(menu, x, y);
}

// ---- Size --------------------------------------------------------------------------

function setGraphZoom(zoom) {
  graphZoom = Math.min(Math.max(zoom, graphZooms[0]), graphZooms.at(-1));
  renderEditorMap();
}

function stepGraphZoom(delta) {
  const next = delta > 0 ? graphZooms.find((zoom) => zoom > graphZoom + 0.01) : graphZooms.findLast((zoom) => zoom < graphZoom - 0.01);
  if (next) setGraphZoom(next);
}

// fitGraph makes the whole workflow fit, but no smaller than least.
function fitGraph(least = graphZooms[0]) {
  const box = $("workflow-map");
  renderEditorMap(); // The size of the window may be new, and it decides the drawing.
  const { width, height } = workflowEditorState.mapSize;
  setGraphZoom(Math.min(1, Math.max(least, Math.min((box.clientWidth - 64) / width, (box.clientHeight - 64) / height))));
}

// ---- Dragging ------------------------------------------------------------------------

// graphGrab says what the pointer took: a loop, a new step, a step, or the paper itself.
function graphGrab(target) {
  const loop = target.closest("[data-loop]");
  if (loop) return { what: "loop", step: stepWithUid(loop.dataset.loop) };
  const add = target.closest("[data-add]");
  if (add) return { what: "step", kind: add.dataset.add };
  if (target.closest(".card-menu, .graph-loop-label, .graph-trigger")) return null;
  const stop = target.closest("[data-stop]");
  if (!stop) return $("workflow-map").contains(target) ? { what: "paper" } : null;
  const step = stepWithUid(stop.dataset.stop);
  return step ? { what: "step", step } : null;
}

function stepWithUid(uid) {
  return GoWorkerLogic.placedSteps(workflowEditorState.steps).find(({ step }) => step.uid === uid)?.step;
}

function startGraphDrag(event) {
  if (event.button !== 0 || !workflowEditorState || event.pointerType === "touch") return;
  const grab = graphGrab(event.target);
  if (!grab) return;
  const box = $("workflow-map");
  const from = { x: event.clientX, y: event.clientY, left: box.scrollLeft, top: box.scrollTop };
  const over = new AbortController();
  let drag = null;
  const listen = (type, run) => window.addEventListener(type, run, { signal: over.signal, capture: true });
  const end = (drop) => {
    over.abort();
    if (!drag) return;
    // The button under the pointer does not get a click from a drag.
    const swallow = (click) => { click.stopPropagation(); click.preventDefault(); };
    window.addEventListener("click", swallow, { capture: true, once: true });
    setTimeout(() => window.removeEventListener("click", swallow, { capture: true }));
    drag.end(drop);
  };
  listen("pointermove", (move) => {
    if (!drag && Math.hypot(move.clientX - from.x, move.clientY - from.y) < 5) return;
    move.preventDefault();
    drag ??= grab.what === "paper" ? dragPaper(box, from) : grab.what === "loop" ? dragLoop(box, grab.step) : dragStep(box, grab);
    drag.move(move.clientX, move.clientY);
  });
  listen("pointerup", () => end(true));
  listen("pointercancel", () => end(false));
  // A field that loses the focus is not the window that loses it.
  listen("blur", ({ target }) => { if (target === window) end(false); });
  listen("keydown", (key) => {
    if (key.key !== "Escape" || !drag) return;
    key.preventDefault();
    key.stopPropagation();
    end(false);
  });
}

function dragPaper(box, from) {
  box.classList.add("is-panning");
  return {
    move: (x, y) => { box.scrollTo(from.left + from.x - x, from.top + from.y - y); },
    end: () => box.classList.remove("is-panning"),
  };
}

// nearEdge scrolls the graph while something is held near its border.
function nearEdge(box) {
  let at = null;
  const timer = setInterval(() => {
    if (!at) return;
    const { left, right, top, bottom } = box.getBoundingClientRect();
    const push = (value, low, high) => value < low + 48 && value > low - 24 ? -14 : value > high - 48 && value < high + 24 ? 14 : 0;
    box.scrollBy(push(at.x, left, right), push(at.y, top, bottom));
  }, 16);
  return { move: (x, y) => { at = { x, y }; }, stop: () => clearInterval(timer) };
}

function dragStep(box, { step, kind }) {
  const slots = [...box.querySelectorAll(".graph-slot")].filter(({ dataset }) => fitsIn({ step, kind }, dataset.list, Number(dataset.index)));
  const ghost = element("div", `graph-ghost flow-${step?.type ?? kind}`);
  const disc = element("span", "flow-disc");
  disc.append(icon(step?.type ?? kind));
  ghost.append(disc, element("span", "", step ? stepSentence(step)[0] : t(`workflows.steps.add_${kind}`).replace(/^\+ /, "")));
  $("workflow-drawer").append(ghost);
  box.classList.add("is-placing");
  for (const slot of slots) slot.classList.add("is-free");
  if (step) graphCardOf(step.uid)?.classList.add("is-held");
  const edge = nearEdge(box);
  let chosen = null;
  return {
    move: (x, y) => {
      edge.move(x, y);
      ghost.style.transform = `translate(${x + 12}px, ${y + 12}px)`;
      const near = slots.map((slot) => {
        const { left, top, width, height } = slot.getBoundingClientRect();
        return { slot, far: Math.hypot(left + width / 2 - x, top + height / 2 - y) };
      }).sort((a, b) => a.far - b.far)[0];
      chosen?.classList.remove("is-near");
      chosen = near && near.far < 110 ? near.slot : null;
      chosen?.classList.add("is-near");
    },
    end: (drop) => {
      edge.stop();
      ghost.remove();
      box.classList.remove("is-placing");
      for (const slot of slots) slot.classList.remove("is-free", "is-near");
      if (step) graphCardOf(step.uid)?.classList.remove("is-held");
      if (!drop || !chosen) return;
      const { list } = graphPlace(chosen.dataset.list);
      const index = Number(chosen.dataset.index);
      if (!step) {
        addStep(kind, list, index);
        return;
      }
      changeGraph(t("flow.step.dropped", { step: stepTitle(step) }), () => moveTo(step, list, index));
      graphCardOf(step.uid)?.focus({ preventScroll: true });
    },
  };
}

function dragLoop(box, step) {
  const canvas = box.querySelector(".graph-canvas");
  const cards = loopTargets(step).map((id) => [id, graphCardOf(GoWorkerLogic.placedSteps(workflowEditorState.steps).find((place) => place.step.id === id).step.uid)]);
  const line = svgNode("path", { class: "graph-loop is-drawn", "marker-end": "url(#graph-arrow)" });
  canvas.querySelector("svg").append(line);
  box.classList.add("is-looping");
  const own = graphCardOf(step.uid);
  own.classList.add("is-held");
  for (const [, card] of cards) card.classList.add("is-target");
  const edge = nearEdge(box);
  const x1 = own.offsetLeft + graphCard.w, y1 = own.offsetTop + graphCard.h / 2 + 12;
  let chosen = "";
  return {
    move: (x, y) => {
      edge.move(x, y);
      const { left, top } = canvas.getBoundingClientRect();
      const x2 = (x - left) / graphZoom, y2 = (y - top) / graphZoom, far = Math.max(x1, x2) + 70;
      line.setAttribute("d", `M${x1} ${y1}C${far} ${y1} ${far} ${y2} ${x2 + 4} ${y2}`);
      chosen = "";
      for (const [id, card] of cards) {
        const area = card.getBoundingClientRect();
        const inside = x > area.left - 16 && x < area.right + 16 && y > area.top - 24 && y < area.bottom + 24;
        card.classList.toggle("is-near", inside);
        if (inside) chosen = id;
      }
    },
    end: (drop) => {
      edge.stop();
      line.remove();
      box.classList.remove("is-looping");
      own.classList.remove("is-held");
      for (const [, card] of cards) card.classList.remove("is-target", "is-near");
      if (drop && chosen) sendBack(step, chosen);
    },
  };
}

function initFlowGraph() {
  for (const kind of newStepKinds) $(`workflow-add-step-${kind}`).dataset.add = kind;
  $("workflow-drawer").addEventListener("pointerdown", startGraphDrag);
  $("workflow-zoom-out").addEventListener("click", () => stepGraphZoom(-1));
  $("workflow-zoom-in").addEventListener("click", () => stepGraphZoom(1));
  $("workflow-zoom-fit").addEventListener("click", () => fitGraph());
  let room = 0;
  window.addEventListener("resize", () => {
    if (!workflowEditorState || room === graphRoom()) return;
    room = graphRoom();
    renderEditorMap();
  });
  $("workflow-map").addEventListener("wheel", (event) => {
    if (!event.ctrlKey && !event.metaKey) return;
    event.preventDefault();
    setGraphZoom(graphZoom * Math.exp(-event.deltaY / 300));
  }, { passive: false });
}
