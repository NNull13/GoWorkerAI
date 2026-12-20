"use strict";

function setTab(next) {
  activeTab = next === "team" ? "team" : "work";
  const isTeam = activeTab === "team";
  $("tab-work").setAttribute("aria-selected", String(!isTeam));
  $("tab-team").setAttribute("aria-selected", String(isTeam));
  $("panel-work").hidden = isTeam;
  $("panel-team").hidden = !isTeam;
  if (isTeam) loadTeam();
}

document.addEventListener("keydown", (event) => {
  if (event.metaKey || event.ctrlKey || event.altKey) return;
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

$("tab-work").addEventListener("click", () => setTab("work"));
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
  if (currentTeam) renderTeam(currentTeam);
  if (currentSnapshot) renderSnapshot(currentSnapshot);
});

watchFeed();
