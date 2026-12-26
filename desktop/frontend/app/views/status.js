"use strict";

let offlineSince = null;
let nextNotice = "";
let refusedProviders = new Set();

function cockpitTime() {
  return offlineSince ?? Date.now();
}

// nextWords says what happens next by itself, or "" when nothing is known to.
function nextWords(next, paused) {
  if (next?.provider) return t("cabin.next.renews", { provider: providerName(next.provider), time: clockTime(next.at) });
  if (next?.at) return t("cabin.next.resumes", { time: clockTime(next.at) });
  return next && paused ? t("cabin.paused_queue") : "";
}

// renderStatus draws the conditions that stop work, announces a provider that ran out, and returns
// who is out and what comes next.
function renderStatus(matters, gauges, nowMs, force) {
  const { tasks = [], hub } = currentSnapshot;
  const status = GoWorkerLogic.cabinStatus({ tasks, members: currentMembers, gauges, nowMs });
  const { out, next } = status;
  const newOut = out.find(({ id }) => !refusedProviders.has(id));
  if (newOut) $("notice-announcement").textContent = t("cabin.quota.out", { provider: providerName(newOut.id) });
  refusedProviders = new Set(out.map(({ id }) => id));
  const nextText = nextWords(next, hub.paused) || (next ? taskTitle(next.task) : "");
  nextNotice = next ? [nextText, next.at && next.task && taskTitle(next.task)].filter(Boolean).join(" · ") : "";
  if ($("notices").open) renderNotices(matters, force);
  if (activeTab !== "cockpit") return status;
  $("disk-warning").hidden = !hub.disk;
  if (hub.disk) {
    const size = (bytes) => formatNumber(Math.round(bytes / 2 ** 30 * 10) / 10);
    $("disk-title").textContent = t(hub.disk.blocked ? "cabin.disk.full" : "cabin.disk.low");
    $("disk-detail").textContent = t(hub.disk.blocked ? "cabin.disk.blocked" : "cabin.disk.warning", { free: size(hub.disk.free_bytes), minimum: size(hub.disk.minimum_bytes) });
  }
  const pause = hub.autonomy_paused ?? currentInbox?.items?.find((item) => item.kind === "autonomy_paused");
  $("automatic-pause").hidden = !pause;
  if (pause) {
    const last = lastAutonomyEvent;
    const time = last?.kind === "autonomy_paused" && last.at ? clockTime(last.at) : "";
    $("automatic-detail").textContent = [pause.by && actorText(pause.by), time, pause.why || pause.reason].filter(Boolean).join(" · ");
    $("automatic-resume").onclick = resumeAutonomy;
  }
  return status;
}
