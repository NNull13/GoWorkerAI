"use strict";

const crewLimit = 6;
let freeExpanded = false;

function crewMemberButton(member, className) {
  const button = element("button", className);
  button.type = "button";
  button.dataset.focus = "member/" + member.name;
  button.title = member.name;
  button.setAttribute("aria-label", t("crew.open", { name: member.name }));
  button.onclick = () => openTeamMember(member.name);
  return button;
}

function crewAge(ms) {
  return GoWorkerLogic.formatStepDuration(ms, t, formatNumber);
}

function crewRow(member, activity, lane, taskRecord) {
  const { state, title, taskId, elapsedMs, resumeAt } = activity;
  const time = Date.parse(resumeAt);
  const record = taskRecord ?? { status: { paused: "paused", coordinating: "waiting" }[state] ?? "running" };
  const presentation = GoWorkerLogic.boardRowPresentation("working", record);
  const tone = lane?.overBudget ? "amber" : presentation.tone;
  const detail = state === "paused" ? (Number.isFinite(time) ? t("crew.resume_at", { time: clockTime(time) }) : taskStateWords(presentation).split(": ").slice(1).join(": "))
    : crewAge(elapsedMs ?? 0) + (lane?.overBudget ? " · " + t("crew.over_short") : "");
  const li = element("li", "crew-row tone-" + tone);
  li.dataset.key = taskId;
  const name = crewMemberButton(member, "text-button crew-member");
  name.textContent = member.name;
  const task = element("button", "text-button crew-task", title);
  task.type = "button";
  task.title = title;
  task.dataset.key = taskId;
  task.dataset.focus = "crew-task/" + member.name + "/" + taskId;
  task.onclick = () => openTask(taskId);
  const stateText = element("span", "crew-state board-row-state");
  const stateNode = element("span", "outcome tone-" + tone);
  const words = state === "paused" ? t("crew.paused") : state === "working" ? t("crew.working") : taskStateWords(presentation, lane?.member);
  stateNode.append(icon(presentation.icon), element("span", "", words));
  stateText.append(stateNode, element("small", "numeric", detail));
  stateText.id = "crew-state-" + encodeURIComponent(taskId);
  task.setAttribute("aria-describedby", stateText.id);
  li.append(name, task, stateText);
  return li;
}

function freeChip(member) {
  const item = element("li");
  item.dataset.key = member.name;
  const button = crewMemberButton(member, "chip");
  const initial = element("span", "chip-initial", member.name.slice(0, 1).toUpperCase());
  initial.setAttribute("aria-hidden", "true");
  button.append(initial, element("span", "chip-name", member.name));
  item.append(button);
  return item;
}

function fitChips(list) {
  const items = [...list.children];
  const last = items.pop();
  if (!last) return;
  const button = last.firstChild;
  const active = items.findIndex((item) => item.contains(document.activeElement));
  last.hidden = true;
  const wraps = () => [...items, last].some((item) => !item.hidden && item.offsetTop !== items[0].offsetTop);
  if (!wraps()) return;
  last.hidden = false;
  if (freeExpanded) return;
  let shown = items.length;
  while (shown && wraps()) {
    // Keep a focused chip visible when the window gets narrower.
    if (shown - 1 === active) {
      freeExpanded = true;
      button.textContent = t("cockpit.log.less");
      button.setAttribute("aria-expanded", "true");
      for (const item of items) item.hidden = false;
      return;
    }
    items[--shown].hidden = true;
    button.textContent = "+" + formatNumber(items.length - shown);
    button.setAttribute("aria-label", tn("crew.more", { count: items.length - shown }));
  }
}

function renderFree(free, force) {
  const block = $("crew-free");
  block.hidden = !free.length;
  if (block.hidden) return;
  const open = renderCockpitSection("free", "free-toggle", "free-list", true);
  $("crew-free-count").textContent = formatNumber(free.length);
  $("crew-free-count").hidden = open;
  if (!open) return;
  const list = $("free-list");
  const chips = (force ? free : heldOrder(list, free, ({ name }) => name)).map(freeChip);
  if (chips.length) {
    const last = element("li");
    last.dataset.key = "more free";
    const button = element("button", "chip is-more numeric", freeExpanded ? t("cockpit.log.less") : "+0");
    button.type = "button";
    button.dataset.focus = "free-more";
    button.setAttribute("aria-expanded", String(freeExpanded));
    button.onclick = () => {
      freeExpanded = !freeExpanded;
      renderCockpit(true);
    };
    last.append(button);
    chips.push(last);
  }
  patchChildren(list, chips);
  fitChips(list);
}

function renderCrew(input, force) {
  const lanes = new Map(GoWorkerLogic.cockpitLanes(input).map((lane) => [lane.taskId, lane]));
  const members = input.members ?? [];
  const active = [];
  for (const task of input.tasks) {
    const activity = GoWorkerLogic.memberActivity({ ...input, tasks: [task] });
    const member = members.find(({ name }) => activity.get(name)?.taskId === task.id);
    if (!member) continue;
    const work = activity.get(member.name);
    if (work.elapsedMs == null) {
      const events = input.eventsByTask?.get(task.id) ?? [];
      const at = Date.parse(events.findLast(({ at }) => at)?.at ?? task.updated_at ?? task.created_at);
      if (Number.isFinite(at)) work.elapsedMs = Math.max(0, input.nowMs - at);
    }
    active.push({ member, work, task });
  }
  const pending = input.tasks.filter(({ status }) => ["queued", "ready"].includes(status)).length;
  const link = $("crew-pending");
  link.hidden = !pending;
  link.textContent = pending ? tn("crew.pending", { count: pending }) : "";
  link.onclick = () => openBoardGroup("queued");
  const all = $("crew-all");
  all.hidden = active.length <= crewLimit;
  all.textContent = all.hidden ? "" : tn("crew.more", { count: active.length });
  all.onclick = () => openBoardGroup("working", active.map(({ work }) => work.taskId));
  const list = $("crew-list");
  const shown = force ? active : heldOrder(list, active, ({ work }) => work.taskId);
  patchChildren(list, shown.slice(0, crewLimit).map(({ member, work, task }) => crewRow(member, work, lanes.get(work.taskId), task)));
  renderFree(members.filter(({ name }) => !active.some(({ member }) => member.name === name)), force);
  $("crew-empty").hidden = active.length > 0;
  $("crew").hidden = false;
}
