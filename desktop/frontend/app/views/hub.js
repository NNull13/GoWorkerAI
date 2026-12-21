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
  const tasks = snapshot.tasks ?? [];
  const count = (...statuses) => tasks.filter((task) => statuses.includes(task.status)).length;
  const summary = GoWorkerLogic.statusSummary({
    paused: snapshot.hub.paused,
    failed: count("failed"),
    interrupted: count("interrupted"),
    needsReview: count("awaiting_approval"),
    running: count("running", "cancelling"),
    waiting: count("queued", "ready", "paused_quota"),
  });
  $("status-bar").className = `status-bar tone-${summary.tone}`;
  $("status-text").textContent = summary.parts.map((part) => part.count === undefined ? t(part.key) : tn(part.key, {count: part.count})).join(" · ");
  const resume = $("resume-button");
  resume.hidden = !snapshot.hub.paused;
  resume.onclick = () => sendAction("./resume", undefined, t("hub.resumed"));
  $("settings-revision").textContent = snapshot.hub.revision || t("settings.none");
  $("snapshot-time").replaceChildren(timestamp(snapshot.at));
}

function taskStepLabel(step) {
  const suffix = ".check";
  return step.type === "check" && step.id?.endsWith(suffix)
    ? t("task.kind.agent_check", {id: step.id.slice(0, -suffix.length)})
    : t(`task.kind.${step.type}`);
}

function renderActiveTasks(slots) {
  const strip = $("active-strip");
  strip.hidden = slots.tasks.length === 0;
  const list = $("active-list");
  list.replaceChildren();
  if (strip.hidden) return;
  $("active-strip-heading").textContent = t("active.capacity", {used: slots.used, max: slots.max});
  for (const task of slots.tasks) {
    const item = element("li", "active-item");
    const button = element("button", "task-button");
    button.type = "button";
    button.dataset.task = task.id;
    const top = element("span", "queue-task-top");
    top.append(element("code", "", task.id), badge(task.status));
    const steps = currentSnapshot.workflows?.[task.workflow]?.steps;
    const progress = GoWorkerLogic.stepProgress(steps, task.step, task.status);
    const stepText = !progress.length ? t("task.progress_short", {n: task.step + 1})
      : task.step >= progress.length ? t("task.progress_done", {total: progress.length})
      : t("task.progress", {n: task.step + 1, total: progress.length, kind: taskStepLabel(progress[task.step])});
    button.append(top, element("strong", "queue-task-title", taskTitle(task)), element("span", "queue-project", `${task.project} · ${stepText}`));
    button.onclick = () => selectTask(task.id);
    item.append(button);
    if (cancellableStatuses.has(task.status)) {
      const cancel = element("button", "action-button action-danger", t("task.cancel"));
      cancel.type = "button";
      cancel.setAttribute("aria-label", t("active.cancel_aria", {id: task.id}));
      cancel.onclick = () => sendAction(`./tasks/${encodeURIComponent(task.id)}/cancel`, undefined, t("task.cancel_requested", {id: task.id}));
      item.append(cancel);
    }
    list.append(item);
  }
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
  const slots = GoWorkerLogic.activeSlots(snapshot.hub, tasks);
  renderActiveTasks(slots);
  renderHub(snapshot, undefined, tasks.filter((task) => task.status === "queued"), approvals);
  renderRecoveryBanner(snapshot);
  renderSubmitForm(snapshot);
  renderQueue(tasks, approvals);
  renderCockpit();
  loadCockpitSources(false);
  loadUsage(false);
  if (tasks.length) {
    if (submittedTaskId && tasks.some((task) => task.id === submittedTaskId)) {
      selectedTaskId = submittedTaskId;
      submittedTaskId = null;
    }
    const chosen = GoWorkerLogic.chooseTask(tasks, selectedTaskId, snapshot.hub, slots);
    selectTask(chosen.id, false);
    const chosenGroup = GoWorkerLogic.groupTasks([chosen]);
    if (chosenGroup.needsLook.length) {
      needsLookOpen = true;
      $("group-needs-look-details").open = true;
    }
    if (chosenGroup.done.length) {
      doneOpen = true;
      $("group-done-details").open = true;
    }
  }
  $("task-detail").hidden = tasks.length === 0;
  $("workspace").hidden = false;
}
