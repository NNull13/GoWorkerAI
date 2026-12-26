"use strict";

let flightFilter = "";
let flightAll = false;
const openFlights = new Set();

// heldOrder keeps the rows of a list where they are while a person points at it or has the focus in
// it, with the new ones last. What each row says goes on changing in place.
function heldOrder(list, rows, key) {
  if (!list.matches(":hover, :focus-within")) return rows;
  list.onpointerleave = list.onfocusout = cockpitSoon;
  const places = new Map([...list.children].map((item, i) => [item.dataset.key, i]));
  const place = (row) => places.get(key(row)) ?? places.size;
  return rows.toSorted((a, b) => place(a) - place(b));
}

function flightHelpers() {
  return { t, tn, span: ageText, clock: clockTime, provider: providerName, reason: reasonText };
}

function instrumentOption(key, label, selected, run) {
  const button = element("button", "instrument-option numeric", label);
  button.type = "button";
  button.dataset.key = key;
  button.setAttribute("aria-pressed", String(selected));
  button.onclick = run;
  return button;
}

function flightLink(task, label = taskTitle(task)) {
  const link = element("button", "text-button", label);
  link.type = "button";
  link.dataset.key = task.id;
  link.onclick = () => openTask(task.id);
  return link;
}

function actionWords({ kind, data = {} }) {
  const what = data.path || data.tool || (kind === "agent_tool_call" && data.text ? GoWorkerLogic.toolCallText(data.text) : "");
  return [t(`transcript.${kind.slice(6)}`), what].filter(Boolean).join(" · ");
}

function flightDetail(row, count) {
  const detail = element("div", "instrument-detail");
  const { lane, actions, step, waiting } = row;
  const time = lane && !lane.finishing && lane.elapsedMs !== null ? [ageText(lane.elapsedMs), lane.budgetMs && spanText(lane.budgetMs)].filter(Boolean).join(" / ") : "";
  if (step) detail.append(element("strong", "numeric", [GoWorkerLogic.inputLabel(step.id), time].filter(Boolean).join(" · ")));
  if (actions.length) {
    const list = element("ul");
    for (const action of actions.slice(-count)) list.append(element("li", "", actionWords(action)));
    detail.append(list);
  }
  if (waiting.length) {
    const links = element("div", "instrument-links", tn("flight.waits_tasks", { count: waiting.length }));
    for (const child of waiting) links.append(flightLink(child));
    detail.append(links);
  }
  return detail;
}

const flightLabels = {
  all: "flight.all", decide: "notices.decide", working: "outcome.working", finishing: "crew.finishing",
  coordinating: "crew.coordinates", paused: "outcome.paused", queued: "outcome.queued", failed: "outcome.failed",
};
const flightTone = { working: "blue", finishing: "blue", coordinating: "blue", paused: "amber", decide: "amber", failed: "red", waits: "amber" };
const flightIcon = { working: "start", finishing: "done", coordinating: "split", paused: "pause", queued: "schedule", decide: "alert", failed: "failed", waits: "alert" };

function flightItem(row) {
  const { task, state, runs } = row;
  const item = element("li", "flight-item tone-" + (flightTone[state] || "neutral"));
  item.dataset.key = task.id;
  const expanded = openFlights.has(task.id);
  const toggle = element("button", "icon-button");
  toggle.type = "button";
  toggle.setAttribute("aria-expanded", String(expanded));
  toggle.setAttribute("aria-label", t("flight.details", { title: taskTitle(task) }));
  toggle.append(icon("chevron"));
  toggle.onclick = () => {
    if (!openFlights.delete(task.id)) openFlights.add(task.id);
    renderCockpit();
  };
  const open = flightLink(task, "");
  open.className = "flight-row";
  const [status, next] = GoWorkerLogic.flightWords(row, flightHelpers());
  open.title = [taskTitle(task), status, next].filter(Boolean).join(" · ");
  open.append(icon(flightIcon[state]),
    element("strong", "instrument-title", taskTitle(task)), relay(runs, { mini: true }),
    element("span", "instrument-state numeric", status), element("span", "flight-next", next ? t("flight.next", { what: next }) : ""));
  item.append(toggle, open);
  if (expanded) {
    const detail = flightDetail(row, 3);
    const turns = element("div", "instrument-links");
    for (const round of new Set(runs.map((run) => run.round))) {
      const group = runs.filter((run) => run.round === round);
      turns.append(element("span", "", t("story.round", { n: round })), relay(group));
      for (const run of group.filter((entry) => entry.kind === "member")) {
        const info = [runProviders(run), run.model].filter(Boolean);
        if (info.length) turns.append(element("span", "", [run.who, ...info].join(" · ")));
      }
    }
    detail.prepend(turns);
    detail.append(...projectNote(task));
    if (row.matter || row.busy) detail.append(flightLink(task, status));
    item.append(detail);
  }
  return item;
}

function renderFlight(rows, tasks, force) {
  const filters = Object.keys(flightLabels).filter((key) => key === "all" || rows.some((row) => row.state === key));
  if (!filters.includes(flightFilter)) flightFilter = "all";
  const select = (key) => key === "all" ? rows : rows.filter((row) => row.state === key);
  patchChildren($("flight-filters"), rows.length ? filters.map((key) =>
    instrumentOption(key, t(flightLabels[key]) + " " + formatNumber(select(key).length), key === flightFilter, () => {
      flightFilter = key;
      flightAll = false;
      renderCockpit(true);
    })) : []);
  const shown = force ? select(flightFilter) : heldOrder($("flight-list"), select(flightFilter), ({ task }) => task.id);
  patchChildren($("flight-list"), (flightAll ? shown : shown.slice(0, 8)).map(flightItem));
  $("flight-empty").hidden = !!rows.length || !tasks.length;
  const create = $("flight-new");
  create.hidden = !!tasks.length;
  create.disabled = $("new-task-button").disabled;
  create.onclick = () => $("new-task-button").click();
  const more = $("flight-more");
  more.hidden = shown.length <= 8;
  more.textContent = more.hidden ? "" : flightAll ? t("cockpit.log.less") : tn("cockpit.log.more", { count: shown.length - 8 });
  more.setAttribute("aria-expanded", String(flightAll));
  more.onclick = () => {
    flightAll = !flightAll;
    renderCockpit();
  };
}
