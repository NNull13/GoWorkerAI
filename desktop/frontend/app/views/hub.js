"use strict";

function connectionStatus(error) {
  connectionError = error;
  renderConnection();
}

function renderConnection() {
  const status = $("load-status");
  status.textContent = connectionError ? errorText(connectionError) : t("load.connecting");
  $("settings-daemon").textContent = connectionError ? errorText(connectionError) : currentSnapshot ? t("header.live") : t("load.connecting");
  status.hidden = !connectionError && Boolean(currentSnapshot);
}

function renderHub(snapshot, active, queued, approvals) {
  const tasks = snapshot.tasks;
  const count = (...statuses) => tasks.filter((task) => statuses.includes(task.status)).length;
  const summary = GoWorkerLogic.statusSummary({paused: snapshot.hub.paused, interrupted: count("interrupted"), needsReview: count("awaiting_approval", "interrupted"), running: count("running", "cancelling"), waiting: count("queued", "ready", "paused_quota")});
  $("status-bar").className = `status-bar tone-${summary.tone}`;
  $("status-text").textContent = summary.parts.map((part) => part.count === undefined ? t(part.key) : tn(part.key, {count: part.count})).join(" · ");
  const resume = $("resume-button");
  resume.hidden = !snapshot.hub.paused;
  resume.onclick = () => sendAction("./resume", undefined, t("hub.resumed"));
  $("settings-revision").textContent = snapshot.hub.revision || t("settings.none");
  $("snapshot-time").replaceChildren(timestamp(snapshot.at));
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
  renderConnection();
  const hasSnapshotConfig = Boolean(snapshot.hub?.revision);
  const configMismatch = homeConfigChecked && (hasSnapshotConfig !== (currentConfig !== null));
  checkHomeConfig(configMismatch);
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
    if (GoWorkerLogic.groupTasks([chosen]).done.length) $("group-done-details").open = true;
  }
  $("task-detail").hidden = tasks.length === 0;
  $("workspace").hidden = false;
}
