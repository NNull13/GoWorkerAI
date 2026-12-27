"use strict";

const tabNames = ["cockpit", "work", "team", "providers", "workflows", "tools"];

// setTab opens a tab at its start: Work opens the board, and openTask a task over it.
function setTab(next) {
  activeTab = tabNames.includes(next) ? next : "cockpit";
  for (const name of tabNames) {
    $("tab-" + name).tabIndex = activeTab === name ? 0 : -1;
    $("tab-" + name).setAttribute("aria-selected", String(activeTab === name));
    $("panel-" + name).hidden = activeTab !== name;
  }
  $("tab-" + activeTab).scrollIntoView?.({ inline: "nearest", block: "nearest" });
  const teamLoad = activeTab === "team" ? loadTeam() : null;
  if (activeTab === "workflows") void loadWorkflows();
  if (activeTab === "tools") void loadTools();
  if (activeTab === "cockpit") renderCockpit();
  if (activeTab === "providers") {
    if (daemonLive()) void loadUsage(providerPeriod);
    renderProvidersTab();
  }
  selectedTaskId = null;
  taskTrail = [];
  if (activeTab === "work") {
    renderWorkPage();
    renderBoard();
  }
  storeDrafts(placeKey, { tab: activeTab });
  return teamLoad;
}

// a / c / r start a decision on the open approval; each one still asks for confirmation. Escape goes back.
const decisionShortcuts = { a: "approve", c: "changes", r: "reject" };

document.addEventListener("keydown", (event) => {
  if (event.metaKey || event.ctrlKey || event.altKey || event.defaultPrevented || document.querySelector("dialog[open]")) return;
  const tag = event.target?.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || event.target?.isContentEditable) return;
  const anywhere = { "?": openShortcuts, i: openNotices, n: () => $("new-task-button").click() }[event.key.toLowerCase()];
  if (anywhere) {
    event.preventDefault();
    anywhere();
    return;
  }
  if (activeTab !== "work" || selectedTaskId === null) return;
  if (event.key === "Escape") {
    event.preventDefault();
    closeTask();
    return;
  }
  const mode = decisionShortcuts[event.key.toLowerCase()];
  if (!mode || activeApproval?.state !== "pending") return;
  event.preventDefault();
  openDecisionMode(mode);
});

// A menu closes when the person goes on with something else, or picks from it.
for (const type of ["pointerdown", "click"]) {
  document.addEventListener(type, (event) => {
    for (const menu of document.querySelectorAll(".card-menu[open]")) {
      const inside = menu.contains(event.target);
      if (type === "pointerdown" ? !inside : event.target.closest?.(".card-menu-item") && inside) menu.open = false;
    }
  });
}
menuKeys($("task-menu"));

initNotices();
initFieldHints();
for (const kind of ["pointerover", "focusin"]) $("path-panel").addEventListener(kind, tryPath);
for (const kind of ["pointerleave", "focusout"]) $("path-panel").addEventListener(kind, () => drawTaskMap());
initTranscript();
initOnboardingView();
initTeamView();
initTools();
initSetup();
initWorkflowsView();
initTriggerForm();
initWebhookSettings();
initCommandSettings();
initPalette();
initNotificationSettings();
for (const [idx, name] of tabNames.entries()) {
  const tabBtn = $("tab-" + name);
  tabBtn.addEventListener("click", () => setTab(name));
  tabBtn.addEventListener("keydown", (event) => {
    let nextIdx = -1;
    if (event.key === "ArrowRight") nextIdx = (idx + 1) % tabNames.length;
    else if (event.key === "ArrowLeft") nextIdx = (idx - 1 + tabNames.length) % tabNames.length;
    else if (event.key === "Home") nextIdx = 0;
    else if (event.key === "End") nextIdx = tabNames.length - 1;
    if (nextIdx >= 0) {
      event.preventDefault();
      const targetName = tabNames[nextIdx];
      setTab(targetName);
      $("tab-" + targetName).focus();
    }
  });
}

$("new-task-button").onclick = () => {
  void openNewTask();
};
$("dialog-close").onclick = () => $("new-task-dialog").close();
$("new-task-dialog").addEventListener("close", () => {
  if (newTaskOpener?.isConnected) newTaskOpener.focus();
  newTaskOpener = null;
});

$("board-new-task").onclick = () => $("new-task-button").click();
$("usage-open").onclick = openUsageDialog;
window.addEventListener("hashchange", () => {
  const id = providerTarget(window.location.hash);
  if (id !== undefined) openProviders(id);
});
$("shortcuts-close").onclick = () => $("shortcuts-dialog").close();
$("settings-button").onclick = openSettings;
$("settings-close").onclick = () => $("settings-drawer").close();
$("usage-close").onclick = () => $("usage-dialog").close();
for (const id of ["settings-drawer", "usage-dialog", "shortcuts-dialog"]) {
  // A click on the backdrop closes the panel.
  $(id).addEventListener("click", (event) => {
    if (event.target === $(id)) $(id).close();
  });
}

// Language changes redraw everything from the cached snapshot and events without a reload.
onLanguageChange(() => {
  shownApprovalKey = null;
  shownFailureKey = null;
  shownWorkKey = null;
  shownStepsKey = "";
  shownTaskId = null;
  catalogKey = "";
  recoveryKey = "";
  setFeedback("");
  $("submit-feedback").textContent = "";
  renderConnection();
  if ($("usage-dialog").open) renderUsageDialog();
  renderCockpit();
  refreshOnboardingLanguage();
  refreshTeamLanguage();
  refreshWorkflowsLanguage();
  refreshToolsLanguage();
  if (currentSnapshot) renderSnapshot(currentSnapshot);
});

startCockpitTimer();
void watchFeed();
