"use strict";

function connectionStatus(error) {
  connectionError = error;
  renderConnection();
}

function renderConnection() {
  const status = $("load-status");
  status.textContent = connectionError ? errorText(connectionError) : t("load.connecting");
  status.hidden = !connectionError && Boolean(currentSnapshot);
}

function renderHub(snapshot, active, queued, approvals) {
  const state = $("hub-state");
  state.className = snapshot.hub.paused ? "tone-amber" : "tone-green";
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  state.replaceChildren(dot, snapshot.hub.paused ? t("hub.paused") : t("hub.unpaused"));
  const resume = $("resume-button");
  resume.hidden = !snapshot.hub.paused;
  resume.onclick = () => sendAction("./resume", undefined, t("hub.resumed"));

  const revision = $("hub-revision");
  revision.replaceChildren(snapshot.hub.revision
    ? element("code", "", snapshot.hub.revision.slice(0, 12)) : t("hub.no_config"));
  revision.title = snapshot.hub.revision ?? "";

  $("worker-slot").textContent = t("worker.occupied", { used: snapshot.hub.active_task ? 1 : 0 });
  $("worker-note").textContent = active ? `${active.id} · ${label(active.status)}` : snapshot.hub.active_task ?? t("worker.idle");
  $("queue-count").textContent = t("queue.waiting", { count: formatNumber(snapshot.hub.queued) });
  $("queue-note").textContent = queued.length ? t("queue.next", { id: queued[0].id }) : t("queue.empty_note");
  $("approval-count").textContent = tn("approvals.requests", { count: approvals.length });
  $("approval-note").textContent = approvals.length ? `${approvals[0].id} · ${approvals[0].task_id}` : t("approvals.no_decisions");
  $("snapshot-time").replaceChildren(t("overview.snapshot"), timestamp(snapshot.at), " UTC");
}

function renderUsageStrip(report) {
  const strip = $("usage-strip");
  const list = $("usage-daily-list");
  const empty = $("usage-daily-empty");
  if (!report) {
    strip.hidden = true;
    return;
  }
  strip.hidden = false;
  const rows = GoWorkerLogic.dailyTotals(report.totals, 7);
  empty.hidden = rows.length > 0;
  list.replaceChildren();
  for (const row of rows) {
    const item = element("li", "usage-daily-item");
    const tokens = GoWorkerLogic.formatTokenPair(row, formatNumber);
    const cost = GoWorkerLogic.formatCost(row.cost_micro_usd, formatDecimal);
    item.append(
      element("span", "usage-day mono", row.day),
      element("span", "usage-attempts", tn("usage.attempts", { count: row.attempts })),
      element("span", "usage-tokens numeric", `${t("usage.tokens_pair")} ${tokens}`),
      element("span", "usage-cost numeric", `${t("usage.cost")} ${cost}`),
    );
    list.append(item);
  }
}

function renderSnapshot(snapshot) {
  currentSnapshot = snapshot;
  const { tasks, approvals } = snapshot;
  const active = tasks.find((task) => task.id === snapshot.hub.active_task);
  renderHub(snapshot, active, tasks.filter((task) => task.status === "queued"), approvals);
  renderRecoveryBanner(snapshot);
  renderSubmitForm(snapshot);
  renderQueue(tasks, approvals);
  loadUsage(false);
  if (tasks.length) {
    if (submittedTaskId && tasks.some((task) => task.id === submittedTaskId)) {
      selectedTaskId = submittedTaskId;
      submittedTaskId = null;
    }
    const chosen = tasks.find((task) => task.id === selectedTaskId) ?? active ?? tasks[0];
    selectTask(chosen.id, false);
  }
  $("task-detail").hidden = tasks.length === 0;
  $("workspace").hidden = false;
}
