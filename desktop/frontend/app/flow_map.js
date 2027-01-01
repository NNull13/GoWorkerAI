"use strict";

// The map of a flow: one line with a stop for each step, that opens at a decision and closes below it.
// The shape says what a step is. The colour says its kind on a workflow, and its state on a task.

const svgNS = "http://www.w3.org/2000/svg";
const iconPaths = {
  agent: "M8 1.5v2M3.5 3.5h9a1.5 1.5 0 0 1 1.5 1.5v6a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 11V5a1.5 1.5 0 0 1 1.5-1.5zM5.7 7v1.6M10.3 7v1.6",
  check: "M6 1.8h4M6.8 1.8v4.4L3 12.4a1.2 1.2 0 0 0 1 1.8h8a1.2 1.2 0 0 0 1-1.8L9.2 6.2V1.8M5 9.8h6",
  decision: "M2 8h3.5M5.5 8c3 0 2.5-4.5 5.5-4.5h2.5M5.5 8c3 0 2.5 4.5 5.5 4.5h2.5M11.5 1.5l2 2-2 2M11.5 10.5l2 2-2 2",
  approval: "M1.5 8S4 3.5 8 3.5 14.5 8 14.5 8 12 12.5 8 12.5 1.5 8 1.5 8zM8 6.2a1.8 1.8 0 1 1 0 3.6 1.8 1.8 0 0 1 0-3.6z",
  search: "M7 2.5a4.5 4.5 0 1 1 0 9 4.5 4.5 0 0 1 0-9zM10.4 10.4l3.1 3.1",
  go: "M3 8h9.5M9 4.5 12.5 8 9 11.5",
  start: "M5 3.2v9.6l7.5-4.8z",
  schedule: "M8 1.8a6.2 6.2 0 1 1 0 12.4A6.2 6.2 0 0 1 8 1.8zM8 4.6V8l2.4 1.6",
  git: "M1.5 8h3.7M10.8 8h3.7M8 5.2a2.8 2.8 0 1 1 0 5.6 2.8 2.8 0 0 1 0-5.6z",
  github: "M8 1.8a6.2 6.2 0 1 1 0 12.4A6.2 6.2 0 0 1 8 1.8zM8 7.2a.8.8 0 1 1 0 1.6.8.8 0 0 1 0-1.6z",
  pull_request: "M4 2a1.7 1.7 0 1 1 0 3.4A1.7 1.7 0 0 1 4 2zM4 5.4v5.2M4 10.6A1.7 1.7 0 1 1 4 14a1.7 1.7 0 0 1 0-3.4zM12 10.6a1.7 1.7 0 1 1 0 3.4 1.7 1.7 0 0 1 0-3.4zM12 10.6V6.2a2 2 0 0 0-2-2H7.5M9.3 2.2l-2 2 2 2",
  code: "M5.5 4.5 2 8l3.5 3.5M10.5 4.5 14 8l-3.5 3.5M9 3 7 13",
  tool: "M5.5 4.5 2 8l3.5 3.5M10.5 4.5 14 8l-3.5 3.5M9 3 7 13",
  action: "M9 1.8 3.5 9H8l-1 5.2L12.5 7H8z",
  mail: "M2 3.5h12v9H2zM2 4.2l6 4.6 6-4.6",
  workflow: "M2 4.5h4v7H2zM10 4.5h4v7h-4zM6 8h4",
  parallel: "M1.5 8H4M4 8c1.5 0 1.5-4 3-4h2c1.5 0 1.5 4 3 4M4 8h8M4 8c1.5 0 1.5 4 3 4h2c1.5 0 1.5-4 3-4M12 8h2.5",
  webhook: "M9 1.8 3.5 9H8l-1 5.2L12.5 7H8z",
  fire: "M5 3.2v9.6l7.5-4.8z",
  done: "M3 8.5l3.2 3.2L13 4.8",
  failed: "M4 4l8 8M12 4l-8 8",
  alert: "M8 2.8v6.4M8 12.6v.4",
  chevron: "M6 3.5 10.5 8 6 12.5",
  back: "M6 4 2.5 7.5 6 11M2.5 7.5H10a3.3 3.3 0 0 1 0 6.6H8",
  rules: "M8 1.8 13 3.6v4c0 3.2-2.1 5.4-5 6.6-2.9-1.2-5-3.4-5-6.6v-4z",
  you: "M8 2.2a2.8 2.8 0 1 1 0 5.6 2.8 2.8 0 0 1 0-5.6zM2.8 13.8c.4-2.7 2.4-4.2 5.2-4.2s4.8 1.5 5.2 4.2",
  pause: "M5.5 3.5v9M10.5 3.5v9",
  stop: "M8 1.8a6.2 6.2 0 1 1 0 12.4A6.2 6.2 0 0 1 8 1.8zM3.7 3.7l8.6 8.6",
  pen: "M3 13l.8-3L11 2.8 13.2 5 6 12.2z",
  flag: "M4 14V2.5h8L10 5.5l2 3H4",
  split: "M3 8h3l3-4h4M6 8l3 4h4",
  more: "M4 8h.01M8 8h.01M12 8h.01",
  ship: "M8 2v8M4.5 6.5 8 10l3.5-3.5M3 13.5h10",
};

function svgNode(tag, attributes) {
  const node = document.createElementNS(svgNS, tag);
  for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, value);
  return node;
}

function icon(name) {
  const svg = svgNode("svg", { viewBox: "0 0 16 16", class: "icon", "aria-hidden": "true" });
  svg.append(svgNode("path", { d: iconPaths[name] ?? iconPaths.agent }));
  return svg;
}

function place(node, left, top, width) {
  node.style.left = `${left}px`;
  node.style.top = `${top}px`;
  if (width) node.style.width = `${width}px`;
  return node;
}

// roundsOf lists the reviews that send work back to an earlier step of the same line, as the two ends of
// an arc below it. A line that opens in between has no room for one.
function roundsOf(map) {
  return map.nodes.flatMap((node) => {
    const back = map.nodes.find(({ id }) => id === node.step?.rework?.step);
    const open = !back || back.x >= node.x || back.y !== node.y || map.labels.some(({ x }) => x > back.x && x < node.x);
    return open ? [] : [{ from: node.x, to: back.x, y: node.y + 14 }];
  });
}

// flowMap draws the map. label is its sentence for a screen reader. name(step) gives the two lines under a
// step, which named "trunk" keeps for the steps outside every path. onPick(key) makes every stop and
// path a button; picked is the key of the one in use.
function flowMap(steps, { label, name = null, named = "all", pathText, states = null, taken = {}, onPick = null, picked = "" }) {
  const map = GoWorkerLogic.flowLayout(steps, { named: name ? named : "", text: pathText, states, taken });
  const root = element("div", `flow-map${states ? " is-live" : ""}${picked ? " has-picked" : ""}`);
  if (label) {
    root.setAttribute("role", onPick ? "group" : "img");
    root.setAttribute("aria-label", label);
  } else {
    root.setAttribute("aria-hidden", "true");
  }
  if (!map.nodes.length) return root;
  // With names below the steps there is no room for the arcs.
  const rounds = name ? [] : roundsOf(map);
  if (rounds.length) map.height = Math.max(map.height, ...rounds.map(({ y }) => y + 20));
  const canvas = element("div", "flow-map-canvas");
  canvas.style.width = `${map.width}px`;
  canvas.style.height = `${map.height}px`;
  const svg = svgNode("svg", { viewBox: `0 0 ${map.width} ${map.height}`, width: map.width, height: map.height, class: "flow-map-lines", "aria-hidden": "true" });
  // What a task did goes over what it did not.
  const order = ["skipped", "pending", "", "done", "failed", "active"];
  for (const { d, state } of map.edges.toSorted((a, b) => order.indexOf(a.state) - order.indexOf(b.state))) svg.append(svgNode("path", { d, class: `flow-edge${state ? ` is-${state}` : ""}` }));
  for (const { from, to, y } of rounds) svg.append(svgNode("path", { d: `M${from} ${y + 3}v5a8 8 0 0 1-8 8H${to + 8}a8 8 0 0 1-8-8v-4m-3.5 3.5L${to} ${y + 3}l3.5 3.5`, class: "flow-round" }));
  for (const { x, y, state, kind } of map.caps) svg.append(svgNode("circle", { cx: x, cy: y, r: kind === "start" ? 3 : 3.5, class: `flow-cap flow-cap-${kind}${state ? ` is-${state}` : ""}` }));
  canvas.append(svg);
  const stop = (key, className) => {
    const node = element(onPick ? "button" : "span", className + (key === picked ? " is-picked" : ""));
    if (onPick) {
      node.type = "button";
      // The list below the map has the same steps in reading order, so the keyboard goes there at once.
      node.tabIndex = -1;
      node.dataset.stop = key;
      node.onclick = () => onPick(key);
      if (key === picked) node.setAttribute("aria-current", "step");
    }
    return node;
  };
  for (const { key, path, x, y, w, state, last } of map.labels) {
    const tag = stop(key, `flow-tag${last ? " is-else" : ""}${state ? ` is-${state}` : ""}`);
    tag.textContent = pathText(path);
    tag.title = pathText(path);
    canvas.append(place(tag, x, y - 12, w));
  }
  for (const { key, type, step, x, y, state, deep } of map.nodes) {
    const node = stop(key, `flow-stop flow-${type}${state ? ` is-${state}` : ""}`);
    const disc = element("span", "flow-disc");
    disc.append(icon(state === "done" || state === "failed" ? state : type));
    node.append(disc);
    const [first, second] = name?.(step) ?? [stepKindLabel(type)];
    if (name && (named === "all" || !deep)) {
      node.append(element("span", "flow-name", first), element("span", "flow-who", second ?? ""));
      place(node, x - 52, y - 14, 104);
    } else {
      node.title = [first, second].filter(Boolean).join(" · ");
      if (onPick) node.setAttribute("aria-label", node.title);
      place(node, x - 14, y - 14, 28);
    }
    canvas.append(node);
  }
  root.append(canvas);
  return root;
}
