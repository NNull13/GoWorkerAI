"use strict";

let openCrew = "";
let showFree = false;

function crewItem(entry) {
  const { member, row, state, queued, others } = entry;
  const expanded = openCrew === member.name;
  const item = element("li", "crew-item tone-" + (row?.lane?.overBudget ? "amber" : flightTone[state] || "neutral"));
  item.dataset.key = member.name;
  const button = element("button", "crew-row");
  button.type = "button";
  button.setAttribute("aria-expanded", String(expanded));
  button.onclick = () => {
    openCrew = expanded ? "" : member.name;
    renderCockpit();
  };
  const [status, fact] = GoWorkerLogic.crewWords(entry, flightHelpers());
  const turn = row?.turn?.who === member.name ? row.turn : null;
  const adapter = turn?.providers?.at(-1) || member.adapter;
  const model = turn?.model || GoWorkerLogic.memberProviders(member).find((entry) => entry.adapter === adapter)?.model;
  const identity = [providerName(adapter), model].filter(Boolean).join(" · ");
  const initial = element("span", "crew-initial", member.name.slice(0, 1).toUpperCase());
  initial.setAttribute("aria-hidden", "true");
  const stateNode = element("span", "instrument-state numeric", status);
  if (flightIcon[state]) stateNode.prepend(icon(flightIcon[state]));
  button.append(initial, element("strong", "instrument-title", member.name),
    stateNode,
    element("span", "crew-provider", identity), icon("chevron"));
  button.title = [member.name, status, identity].join(" · ");
  if (row && state !== "review") {
    const { position, actions, task } = row;
    const line = element("span", "crew-line");
    const live = fact || (state === "working" && actions.length ? actionWords(actions.at(-1)) : "");
    line.append(element("span", "instrument-title", taskTitle(task)));
    if (position.n && position.total && !["failed", "queued"].includes(state)) {
      line.append(element("span", "numeric", t("task.step_of", position)),
        laneTrack({ stepNumber: position.n, stepTotal: position.total, still: state !== "working" }));
    }
    if (live) line.append(element("span", "crew-fact", live));
    button.title += " · " + [taskTitle(task), live].filter(Boolean).join(" · ");
    button.append(line);
  }
  item.append(button);
  if (!expanded) return item;
  const detail = row ? flightDetail(row, 5) : element("div", "instrument-detail");
  detail.prepend(element("strong", "", [member.role, member.description].filter(Boolean).join(" · ")));
  for (const [label, entries] of [["outcome.queued", queued], ["outcome.working", others]]) {
    if (!entries.length) continue;
    const links = element("div", "instrument-links", t(label));
    for (const entry of entries) links.append(flightLink(entry.task));
    detail.append(links);
  }
  const configured = GoWorkerLogic.memberProviders(member).map(({ adapter, model }) => [providerName(adapter), model].filter(Boolean).join(" · "));
  detail.append(element("span", "", t("quota.configured", { model: configured.join(" → ") })));
  if (member.usage_7d) detail.append(element("span", "numeric", t("cockpit.kpi.tokens_week") + " · " + formatUsageTokens(member.usage_7d)));
  const links = element("div", "instrument-links");
  if (row) links.append(flightLink(row.task, t("decisions.open")));
  const edit = element("button", "action-button", t("crew.open"));
  edit.type = "button";
  edit.onclick = (event) => openTeamDrawer(member.name, event.currentTarget);
  links.append(edit);
  detail.append(links);
  item.append(detail);
  return item;
}

function renderCrew(entries) {
  const list = $("crew-list");
  $("crew-count").textContent = currentMembers ? tn("crew.members", { count: entries.length }) : "";
  const free = entries.filter(({ state }) => state === "free");
  const fold = entries.length > 6 && free.length;
  const items = entries.filter(({ state }) => !fold || showFree || state !== "free").map(crewItem);
  if (fold) {
    const last = element("li");
    last.dataset.key = "fold-free";
    const button = element("button", "text-button", showFree ? t("cockpit.log.less") :
      tn("crew.free_list", { count: free.length, members: free.map(({ member }) => member.name).join(", ") }));
    button.type = "button";
    button.setAttribute("aria-expanded", String(showFree));
    button.onclick = () => {
      showFree = !showFree;
      renderCockpit();
    };
    last.append(button);
    items.push(last);
  }
  patchChildren(list, items);
}
