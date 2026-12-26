"use strict";

let offlineSince = null;
let nextNotice = "";
let refusedProviders = new Set();

function cockpitTime() {
  return offlineSince ?? Date.now();
}

function statusCell(name, value, detail, tone, run) {
  const cell = element("button", "cabin-cell" + (tone ? " tone-" + tone : ""));
  cell.type = "button";
  cell.dataset.key = name;
  cell.onclick = run;
  cell.append(element("span", "cockpit-label", t(`cabin.${name}`)), element("strong", "numeric", value), element("small", "", detail));
  cell.title = [value, detail].filter(Boolean).join(" · ");
  return cell;
}

function focusRegion(id) {
  const region = $(id);
  region.tabIndex = -1;
  region.focus();
  region.scrollIntoView({ block: "nearest" });
}

function renderStatus(matters, gauges, nowMs, force) {
  const { tasks = [], workflows, hub } = currentSnapshot;
  const status = GoWorkerLogic.cabinStatus({ tasks, workflows, members: currentMembers, eventsByTask: taskEvents, gauges, nowMs });
  const { working, paused, free, out, allOut, first, next } = status;
  const count = matters.decisions.length;
  const since = matters.decisions[0]?.since;
  const oldest = since ? t("cabin.you.oldest", { age: ageText(Math.max(0, nowMs - since)) }) : "";
  const { worst, known, available } = status;
  const quota = allOut ? t("cabin.quota.none")
    : out.length ? t("cabin.quota.out", { provider: providerName(out[0].id) })
    : worst?.level ? providerName(worst.id) + " · " + t(worst.level === 2 ? "quota.nearly" : "quota.low")
    : t(`cabin.quota.${known ? "ok" : status.reading}`);
  const newOut = out.find(({ id }) => !refusedProviders.has(id));
  if (newOut) $("notice-announcement").textContent = t("cabin.quota.out", { provider: providerName(newOut.id) });
  refusedProviders = new Set(out.map(({ id }) => id));
  const nextText = hub.paused && next && !next.at ? t("cabin.paused_queue")
    : next?.provider ? t("cabin.next.renews", { provider: providerName(next.provider), time: clockTime(next.at) })
    : next?.at ? t("cabin.next.resumes", { time: clockTime(next.at) })
    : next ? taskTitle(next.task) : t("cabin.next.none");
  nextNotice = next ? [nextText, next.at && next.task && taskTitle(next.task)].filter(Boolean).join(" · ") : "";
  if ($("notices").open) renderNotices(matters, force);
  if (activeTab !== "cockpit") return;
  $("disk-warning").hidden = !hub.disk;
  if (hub.disk) {
    const size = (bytes) => formatNumber(Math.round(bytes / 2 ** 30 * 10) / 10);
    $("disk-title").textContent = t(hub.disk.blocked ? "cabin.disk.full" : "cabin.disk.low");
    $("disk-detail").textContent = t(hub.disk.blocked ? "cabin.disk.blocked" : "cabin.disk.warning", { free: size(hub.disk.free_bytes), minimum: size(hub.disk.minimum_bytes) });
  }
  const pause = hub.autonomy_paused ?? currentInbox?.items?.find((item) => item.kind === "autonomy_paused");
  $("automatic-pause").hidden = !pause;
  if (pause) {
    const last = autonomyEvents.findLast(({ kind }) => ["autonomy_paused", "autonomy_resumed"].includes(kind));
    const time = last?.kind === "autonomy_paused" && last.at ? clockTime(last.at) : "";
    $("automatic-detail").textContent = [pause.by && actorText(pause.by), time, pause.why || pause.reason].filter(Boolean).join(" · ");
    $("automatic-resume").onclick = resumeAutonomy;
  }
  $("cabin").hidden = !tasks.length;
  const detail = hub.paused && working ? t("cabin.paused_step") : [
    paused && tn("cockpit.kpi.agents_paused", { count: paused }), tn("cabin.free", { count: free }),
  ].filter(Boolean).join(" · ");
  const cells = [
    statusCell("you", currentInbox ? count ? tn("cabin.you.count", { count }) : t("cabin.you.clear") : "—",
      oldest, count ? "amber" : "", () => focusRegion("attention")),
    statusCell("agents", currentMembers ? tn("cabin.agents.count", { count: working }) : "—", currentMembers ? detail : "",
      working ? "blue" : "", () => focusRegion("crew")),
    statusCell("quota", quota, first ? t(allOut ? "cabin.quota.first" : "cabin.quota.back", { time: clockTime(first.at) }) : available && !known ? tn("quota.available", { count: available }) : "",
      out.length ? "red" : worst?.level ? "amber" : "", () => focusRegion("cockpit-providers-card")),
    statusCell("next", nextText, next?.at && next.task ? taskTitle(next.task) : next?.member ?? "", "",
      () => next?.provider ? focusRegion("cockpit-providers-card") : focusRegion("flight")),
  ];
  if (next?.task) cells[3].dataset.task = next.task.id;
  patchChildren($("cabin-cells"), cells);
}
