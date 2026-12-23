"use strict";

function connectionStatus(error) {
  connectionError = error;
  renderConnection();
}

// The header always says whether the window is connected. While it is not, the notice says why and
// offers the command that starts the daemon, and the actions that need the daemon are off.
function renderConnection() {
  const state = connectionError ? "offline" : currentSnapshot ? "live" : "connecting";
  const text = connectionError ? errorText(connectionError) : t("load.connecting");
  $("mode").dataset.state = state;
  $("mode-label").dataset.i18n = `header.${state}`;
  $("mode-label").textContent = t(`header.${state}`);
  $("settings-daemon").textContent = state === "live" ? t("header.live") : text;
  $("load-notice").hidden = state === "live";
  $("load-notice").classList.toggle("is-offline", state === "offline");
  // The window tries again every second: writing the same text would announce it each time.
  if ($("load-status").textContent !== text) $("load-status").textContent = text;
  const command = connectionError?.payload?.command ?? "";
  $("load-recovery").hidden = !command;
  $("load-command").textContent = command;
  $("load-copy").onclick = () => copyCommand(command);
  for (const id of ["hub-toggle-button", "new-task-button"]) $(id).disabled = state !== "live";
  for (const button of document.querySelectorAll("[data-needs-daemon]")) button.disabled = state !== "live" || button.dataset.invalid === "true";
}

const MAX_AUTONOMY_REASON_BYTES = 200;

// The settings drawer offers the autonomy switch: pause it with an optional reason, or resume it.
// Pausing stops what starts by itself; tasks already running go on.
function renderAutonomySettings(pause) {
  $("settings-autonomy-text").textContent = t(pause ? "autonomy.paused_text" : "autonomy.running_text");
  $("autonomy-reason-field").hidden = Boolean(pause);
  const toggle = $("autonomy-toggle-button");
  toggle.textContent = t(pause ? "autonomy.resume" : "autonomy.pause");
  toggle.classList.toggle("action-primary", Boolean(pause));
  const reason = $("autonomy-reason");
  const check = () => {
    const text = GoWorkerLogic.boundedText(reason.value, MAX_AUTONOMY_REASON_BYTES);
    $("autonomy-reason-hint").textContent = text.over ? t("form.too_long", { bytes: text.bytes, max: text.max }) : "";
    reason.setAttribute("aria-invalid", String(text.over));
    toggle.dataset.invalid = String(!pause && text.over);
    toggle.disabled = toggle.dataset.invalid === "true" || !daemonLive();
  };
  reason.oninput = check;
  check();
  toggle.onclick = async () => {
    if (pause) {
      await resumeAutonomy();
      return;
    }
    const text = GoWorkerLogic.boundedText(reason.value, MAX_AUTONOMY_REASON_BYTES);
    if (text.over) return;
    const query = text.value ? `?reason=${encodeURIComponent(text.value)}` : "";
    if (await sendAction(`./autonomy/pause${query}`, undefined, t("autonomy.pause_done"))) reason.value = "";
    void refreshState();
  };
}

async function resumeAutonomy() {
  await sendAction("./autonomy/resume", undefined, t("autonomy.resumed"));
  void refreshState();
}

function daemonLive() {
  return !connectionError && Boolean(currentSnapshot);
}

// The settings drawer holds what the pilot rarely needs: the connection, the configuration
// revision, the language and the way to resume a paused hub.
function renderHub(snapshot) {
  const paused = Boolean(snapshot.hub.paused);
  $("settings-paused").hidden = !paused;
  $("settings-button").classList.toggle("has-alert", paused);
  $("resume-button").onclick = () => sendAction("./resume", undefined, t("hub.resumed"));
  renderHubControls(snapshot.hub);
  renderAutonomySettings(snapshot.hub.autonomy_paused);
  const revision = snapshot.hub.revision || "";
  $("settings-revision").textContent = revision ? revision.slice(0, 12) : t("settings.none");
  $("settings-revision").title = revision;
  $("settings-copy-revision").hidden = !revision;
  $("settings-copy-revision").onclick = async () => {
    try {
      await navigator.clipboard.writeText(revision);
      setFeedback(t("settings.copied"), "green");
    } catch {
      setFeedback(t("settings.copy_failed"), "red");
    }
  };
  $("snapshot-time").replaceChildren(timestamp(snapshot.at));
}

// Pause all and Resume live in the header. While the hub runs, that button is enough; the cockpit
// panel shows only while it is paused, with who paused it and why, and Resume. The state is always
// spelled out in words, never only by colour; resuming a hub paused by an interruption still goes
// through recovery.
function renderHubControls(hub) {
  const paused = Boolean(hub.paused);
  const toggle = $("hub-toggle-button");
  toggle.setAttribute("aria-pressed", String(paused));
  toggle.classList.toggle("action-primary", paused);
  toggle.classList.toggle("action-danger", !paused);
  $("hub-toggle-icon").textContent = paused ? "▶" : "⏸";
  $("hub-toggle-label").textContent = t(paused ? "hub.resume_all" : "hub.pause_all");
  // The daemon refuses to resume while an interrupted task waits for a decision; the banner asks for it.
  const undecided = paused && heldTasks(hub).size > 0;
  toggle.disabled = undecided;
  toggle.title = undecided ? t("hub.resume_blocked") : "";
  const act = () => (paused
    ? sendAction("./resume", undefined, t("hub.resumed"))
    : sendAction("./pause", undefined, t("hub.pause_done")));
  toggle.onclick = act;
  $("cockpit-hub").hidden = !paused || undecided;
  if (!paused) return;
  const why = hub.paused_why || "";
  const stateKey = hub.paused_by === "recovery" ? "hub.state_paused_recovery"
    : (why ? "hub.state_paused_operator" : "hub.state_paused_operator_plain");
  $("cockpit-hub-state").textContent = t(stateKey, { why });
  const button = $("cockpit-hub-button");
  button.textContent = t("hub.resume_all");
  button.classList.add("action-primary");
  button.onclick = act;
}

function openSettings() {
  const dialog = $("settings-drawer");
  if (!dialog.open) dialog.showModal();
}

// The usage panel opens from the Tokens cards: per day, per member and per workflow over the loaded 7 days.
function renderUsageDialog() {
  const body = $("usage-body");
  body.replaceChildren();
  if (!currentUsage) {
    body.append(element("p", "empty", t("cockpit.kpi.tokens_unavailable")));
    return;
  }
  const totals = GoWorkerLogic.usageWindows(currentUsage);
  const split = element("dl", "usage-totals");
  for (const [key, window] of [["cockpit.kpi.tokens_today", totals.today], ["cockpit.kpi.tokens_week", totals.week]]) {
    const parts = [t("cockpit.kpi.tokens_split", { fresh: compactNumber(window.fresh), cached: compactNumber(window.cached), out: compactNumber(window.out) })];
    if (window.costKnown) parts.push(t("cockpit.kpi.cost", { cost: GoWorkerLogic.formatCost(window.cost, formatDecimal) }));
    appendField(split, t(key), parts.join(" · "));
  }
  body.append(split);
  const breakdown = GoWorkerLogic.usageBreakdown(currentUsage, currentSnapshot?.tasks, currentMembers);
  const table = (headingKey, rows, name) => {
    const section = element("section", "usage-section");
    section.append(element("h3", "cockpit-label", t(headingKey)));
    if (!rows.length) {
      section.append(element("p", "empty", t("usage.daily_empty")));
      body.append(section);
      return;
    }
    const list = element("table", "usage-table");
    const head = element("tr");
    head.append(element("th", "", name), element("th", "num", t("usage.attempts_col")), element("th", "num", t("usage.tokens_pair")));
    list.append(head);
    for (const row of rows) {
      const tr = element("tr");
      tr.append(
        element("td", "mono", row.key ?? row.day),
        element("td", "num numeric", formatNumber(row.attempts)),
        element("td", "num numeric", GoWorkerLogic.formatTokenPair(row, formatNumber)),
      );
      list.append(tr);
    }
    section.append(list);
    body.append(section);
  };
  table("usage.by_day", breakdown.days, t("usage.col_day"));
  table("usage.by_member", breakdown.members, t("usage.col_member"));
  table("usage.by_workflow", breakdown.workflows, t("usage.col_workflow"));
}

function openUsageDialog() {
  void loadUsage(true);
  renderUsageDialog();
  const dialog = $("usage-dialog");
  if (!dialog.open) dialog.showModal();
}

function renderSnapshot(snapshot) {
  currentSnapshot = snapshot;
  renderConnection();
  const hasSnapshotConfig = Boolean(snapshot.hub?.revision);
  const configMismatch = homeConfigChecked && (hasSnapshotConfig !== (currentConfig !== null));
  void checkHomeConfig(configMismatch);
  const { tasks, approvals } = snapshot;
  const slots = GoWorkerLogic.activeSlots(snapshot.hub, tasks);
  renderHub(snapshot);
  renderRecoveryBanner(snapshot);
  renderSubmitForm(snapshot);
  renderQueue(tasks, approvals);
  renderCockpit();
  refreshTeamActivity();
  void loadRoster();
  void loadCockpitSources(false);
  void loadUsage(false);
  if (tasks.length) {
    if (submittedTaskId && tasks.some((task) => task.id === submittedTaskId)) {
      selectedTaskId = submittedTaskId;
      submittedTaskId = null;
    }
    // Without a choice yet, open the approval that has waited longest.
    const oldest = GoWorkerLogic.pendingApprovals({ tasks, approvals, eventsByTask: taskEvents, nowMs: Date.now() })[0]?.task;
    const chosen = tasks.find((task) => task.id === selectedTaskId) ?? oldest ?? GoWorkerLogic.chooseTask(tasks, selectedTaskId, slots);
    selectTask(chosen.id, false);
    const chosenGroup = GoWorkerLogic.groupTasks([chosen]);
    if (chosenGroup.needsLook.length) {
      needsLookOpen = true;
      $("group-needs-look-details").open = true;
    }
  }
  $("task-detail").hidden = tasks.length === 0;
  $("workspace").hidden = false;
}
