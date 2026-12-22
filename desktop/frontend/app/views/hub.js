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

// The settings drawer holds what the pilot rarely needs: the connection, the configuration
// revision, the language and the way to resume a paused hub.
function renderHub(snapshot) {
  const paused = Boolean(snapshot.hub.paused);
  $("settings-paused").hidden = !paused;
  $("settings-button").classList.toggle("has-alert", paused);
  $("resume-button").onclick = () => sendAction("./resume", undefined, t("hub.resumed"));
  renderHubControls(snapshot.hub);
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

// Pause all and Resume live in the header and the cockpit. The state is always spelled out in words,
// never only by colour; resuming a hub paused by an interruption still goes through recovery.
function renderHubControls(hub) {
  const paused = Boolean(hub.paused);
  const toggle = $("hub-toggle-button");
  toggle.setAttribute("aria-pressed", String(paused));
  toggle.classList.toggle("action-primary", paused);
  $("hub-toggle-icon").textContent = paused ? "▶" : "⏸";
  $("hub-toggle-label").textContent = t(paused ? "hub.resume_all" : "hub.pause_all");
  const why = hub.paused_why || "";
  const stateKey = !paused ? "hub.state_running"
    : hub.paused_by === "recovery" ? (why ? "hub.state_paused_recovery" : "hub.state_paused_recovery_plain")
    : (why ? "hub.state_paused_operator" : "hub.state_paused_operator_plain");
  $("cockpit-hub-state").textContent = t(stateKey, { why });
  $("cockpit-hub").classList.toggle("is-paused", paused);
  $("cockpit-hub-reason-label").hidden = paused;
  $("cockpit-hub-note").hidden = paused;
  const button = $("cockpit-hub-button");
  button.textContent = t(paused ? "hub.resume_all" : "hub.pause_all");
  button.classList.toggle("action-primary", paused);
  const act = () => {
    if (paused) return sendAction("./resume", undefined, t("hub.resumed"));
    const reason = $("cockpit-hub-reason").value.trim();
    $("cockpit-hub-reason").value = "";
    return sendAction(`./pause${reason ? `?reason=${encodeURIComponent(reason)}` : ""}`, undefined, t("hub.pause_done"));
  };
  button.onclick = act;
  toggle.onclick = () => {
    $("cockpit-hub-reason").value = "";
    return act();
  };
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
  void loadCockpitSources(false);
  void loadUsage(false);
  if (tasks.length) {
    if (submittedTaskId && tasks.some((task) => task.id === submittedTaskId)) {
      selectedTaskId = submittedTaskId;
      submittedTaskId = null;
    }
    // Without a choice yet, open the approval that has waited longest.
    const oldest = GoWorkerLogic.pendingApprovals({ tasks, approvals, eventsByTask: taskEvents, nowMs: Date.now() })[0]?.task;
    const chosen = tasks.find((task) => task.id === selectedTaskId) ?? oldest ?? GoWorkerLogic.chooseTask(tasks, selectedTaskId, snapshot.hub, slots);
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
