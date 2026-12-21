"use strict";

const tabNames = ["home", "team", "workflows", "settings"];

function setTab(next) {
  activeTab = tabNames.includes(next) ? next : "home";
  for (const name of tabNames) {
    $("tab-" + name).setAttribute("aria-selected", String(activeTab === name));
    $("panel-" + name).hidden = activeTab !== name;
  }
  if (activeTab === "team") loadTeam();
  if (activeTab === "workflows") loadWorkflows();
  if (activeTab === "settings") loadUsage(true);
}

document.addEventListener("keydown", (event) => {
  if (event.metaKey || event.ctrlKey || event.altKey) return;
  if (activeTab !== "home" || document.querySelector("dialog[open]")) return;
  const tag = event.target?.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || event.target?.isContentEditable) return;
  if ((event.key === "c" || event.key === "C") && GoWorkerLogic.canRequestChanges(activeApproval)) {
    const form = $("request-changes-form");
    const input = $("approval-changes-feedback");
    if (!form || !input) return;
    event.preventDefault();
    changesFormOpen = true;
    form.hidden = false;
    input.focus();
  }
});

initOnboardingView();
initTeamView();
initWorkflowsView();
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

let newTaskOpener = null;
$("new-task-button").onclick = () => {
  newTaskOpener = $("new-task-button");
  $("new-task-dialog").showModal();
};
$("dialog-close").onclick = () => $("new-task-dialog").close();
$("new-task-dialog").addEventListener("close", () => {
  if (newTaskOpener?.isConnected) newTaskOpener.focus();
  newTaskOpener = null;
});

// Language changes redraw everything from the cached snapshot and events without a reload.
onLanguageChange(() => {
  shownApprovalKey = null;
  shownFailureKey = "";
  shownStepsKey = "";
  shownTaskId = null;
  catalogKey = "";
  queueKey = "";
  recoveryKey = "";
  setFeedback("");
  $("submit-feedback").textContent = "";
  renderConnection();
  renderUsageStrip(currentUsage);
  renderCockpit();
  refreshOnboardingLanguage();
  refreshTeamLanguage();
  refreshWorkflowsLanguage();
  if (currentSnapshot) renderSnapshot(currentSnapshot);
});

startCockpitTimer();
watchFeed();
