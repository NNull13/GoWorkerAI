"use strict";

function setTab(next) {
  activeTab = ["home", "team", "settings"].includes(next) ? next : "home";
  for (const name of ["home", "team", "settings"]) {
    $("tab-" + name).setAttribute("aria-selected", String(activeTab === name));
    $("panel-" + name).hidden = activeTab !== name;
  }
  if (activeTab === "team") loadTeam();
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

initTeamView();
$("tab-home").addEventListener("click", () => setTab("home"));
$("tab-settings").addEventListener("click", () => setTab("settings"));
$("new-task-button").onclick = () => $("new-task-dialog").showModal();
$("dialog-close").onclick = () => $("new-task-dialog").close();
$("tab-team").addEventListener("click", () => setTab("team"));

// Language changes redraw everything from the cached snapshot and events without a reload.
onLanguageChange(() => {
  shownApprovalKey = null;
  shownFailureKey = "";
  shownTaskId = null;
  catalogKey = "";
  queueKey = "";
  recoveryKey = "";
  setFeedback("");
  $("submit-feedback").textContent = "";
  renderConnection();
  renderUsageStrip(currentUsage);
  refreshTeamLanguage();
  if (currentSnapshot) renderSnapshot(currentSnapshot);
});

watchFeed();
