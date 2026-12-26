"use strict";

// The automatic decisions: what was decided without the person, one row for each task.

const decisionLooks = {
  approved: ["green", "done"], back: ["amber", "back"], started: ["blue", "start"], not_started: ["neutral", "stop"],
  trigger_failed: ["red", "failed"], held: ["amber", "pause"],
};
const decisionRows = 5;
const openDecisions = new Set();
let decisionsAll = false;
let decisionType = "";

function decisionDisc(type) {
  const [tone, name] = decisionLooks[type];
  const disc = element("span", `decision-disc tone-${tone}`);
  disc.append(icon(name));
  return disc;
}

function decisionRow(group) {
  const item = element("li", "decision");
  item.dataset.key = group.key;
  const open = openDecisions.has(group.key);
  const row = element("button", "decision-row");
  row.type = "button";
  row.setAttribute("aria-expanded", String(open));
  row.onclick = () => {
    if (!openDecisions.delete(group.key)) openDecisions.add(group.key);
    renderCockpit();
  };
  const count = group.entries.length;
  const line = element("span", "decision-line");
  line.append(element("strong", "", count > 1 ? t("decisions.times", { verb: t(`decisions.verb.${group.type}`), n: formatNumber(count) }) : t(`decisions.verb.${group.type}`)));
  if (group.title) line.append(` · ${group.title}`);
  const text = element("span", "decision-text");
  text.append(line, element("span", "decision-why", group.why.map((why) => GoWorkerLogic.autonomyText(why, t, formatDate)).join(" · ")));
  row.append(decisionDisc(group.type), text, timestamp(group.at, (at) => t("decisions.ago", { time: spanText(Math.max(0, Date.now() - Date.parse(at))) })), icon("chevron"));
  item.append(row);
  if (!open) return item;
  const detail = element("div", "decision-detail");
  const list = element("ol");
  for (const entry of group.entries) {
    const each = element("li");
    each.append(element("strong", "", GoWorkerLogic.autonomyText(entry, t)), timestamp(entry.at),
      element("p", "", entry.facts.map((fact) => GoWorkerLogic.autonomyText(fact, t, formatDate)).join(" · ")));
    list.append(each);
  }
  detail.append(list);
  if (group.taskId) {
    const task = element("button", "text-button", t("decisions.open"));
    task.type = "button";
    task.onclick = () => openTask(group.taskId);
    detail.append(task);
  }
  item.append(detail);
  return item;
}

function renderDecisions(tasks) {
  const groups = GoWorkerLogic.groupDecisions(autonomyEvents, tasks);
  const types = Object.keys(decisionLooks).filter((type) => groups.some((group) => group.type === type));
  if (types.length < 2 || !types.includes(decisionType)) decisionType = "";
  $("cockpit-log-empty").hidden = groups.length > 0;
  $("cockpit-log-types").hidden = types.length < 2;
  patchChildren($("cockpit-log-types"), types.length < 2 ? [] : types.map((type) => {
    const count = groups.filter((group) => group.type === type).length;
    const [tone, name] = decisionLooks[type];
    const chip = element("button", `decision-type tone-${tone}`);
    chip.type = "button";
    chip.dataset.key = type;
    chip.setAttribute("aria-pressed", String(type === decisionType));
    chip.append(icon(name), element("strong", "numeric", formatNumber(count)), tn(`decisions.count.${type}`, { count }));
    chip.onclick = () => {
      decisionType = type === decisionType ? "" : type;
      renderCockpit();
    };
    return chip;
  }));
  const shown = groups.filter(({ type }) => !decisionType || type === decisionType);
  patchChildren($("cockpit-log"), (decisionsAll ? shown : shown.slice(0, decisionRows)).map(decisionRow));
  const more = $("cockpit-log-more");
  more.hidden = shown.length <= decisionRows;
  more.setAttribute("aria-expanded", String(decisionsAll));
  more.textContent = decisionsAll ? t("cockpit.log.less") : tn("cockpit.log.more", { count: shown.length - decisionRows });
  more.onclick = () => {
    decisionsAll = !decisionsAll;
    renderCockpit();
  };
}
