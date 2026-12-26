"use strict";

// The Cockpit combines the snapshot and feed with the inbox, roster, providers and usage.

const cockpitWindows = [1, 6, 24];
const cockpitRefreshMs = 30000;
const cockpitTickMs = 10000;

async function loadCockpitSources(force = false) {
  const now = Date.now();
  if (!force && now - cockpitLoadedAt < cockpitRefreshMs) return;
  cockpitLoadedAt = now;
  void loadInbox();
  void loadLimits();
  try {
    currentProviders = await request("./providers");
    cockpitSoon();
  } catch {
    // Keep the last reading while the provider report is unavailable.
  }
}

// needs is what waits for the person now. Before the daemon has said it, that is null.
function needs() {
  if (!currentInbox) return null;
  // Local choices never move or remove board cards.
  const { decisions, notices } = currentAttention({});
  const rows = [...decisions, ...notices];
  return { items: rows.map((row) => row.item), ids: new Set(rows.map((row) => row.taskId).filter(Boolean)), decisions };
}

// waitingMembers gives each task that waits for the person to the member who worked on it.
function waitingMembers() {
  return GoWorkerLogic.waitingByMember({ ids: needs()?.ids, tasks: currentSnapshot?.tasks, eventsByTask: taskEvents, members: currentMembers });
}

let inboxRequest = 0;

// Only the latest request can close a matter. An older response may still be in flight.
async function loadInbox() {
  const sequence = ++inboxRequest;
  try {
    const inbox = await request("./inbox");
    if (sequence !== inboxRequest) return;
    currentInbox = inbox;
    cockpitSoon();
    renderBoard();
    refreshTeamActivity();
  } catch {
    // Keep the last inbox while disconnected.
  }
}

// formatUsageTokens is the compact "1 M in · 16 k out" text of the Team cards and the agent lanes.
function formatUsageTokens(usage) {
  if (usage?.tokens_in == null && usage?.tokens_out == null) return "—";
  const count = (value) => (value == null ? "—" : compactNumber(value));
  return t("team.card.tokens_value", { in: count(usage.tokens_in), out: count(usage.tokens_out) });
}

function compactNumber(value) {
  // Not the regional format: British English writes a million as "m".
  return new Intl.NumberFormat(language, { notation: "compact", maximumFractionDigits: 1 }).format(value);
}

function clockTime(ms) {
  return dateFormatter({ hour: "2-digit", minute: "2-digit" }).format(new Date(ms));
}

function spanText(ms) {
  return GoWorkerLogic.formatStepDuration(ms, formatNumber, formatDecimal);
}

// ageText is how long ago something happened, or how long it has lasted so far: whole seconds under a
// minute, and whole minutes after it.
function ageText(ms) {
  return ms < 60000 ? `${formatNumber(Math.floor(ms / 1000))}s` : spanText(Math.floor(ms / 60000) * 60000);
}

async function copyCommand(command) {
  try {
    await navigator.clipboard.writeText(command);
    setFeedback(t("cockpit.alert.copied", { command }), "green");
  } catch {
    setFeedback(command, "amber");
  }
}

// laneTrack draws the steps of a task as short lines: done, the one at work, and the ones to come.
function laneTrack({ stepNumber, stepTotal, finishing, still = false }) {
  const track = element("span", `lane-track${still ? " is-still" : ""}`);
  track.setAttribute("aria-hidden", "true");
  for (let n = 1; n <= (stepTotal ?? 0); n++) {
    track.append(element("span", finishing || n < stepNumber ? "is-done" : n === stepNumber ? "is-current" : ""));
  }
  return track;
}

// cockpitSoon redraws the Cockpit once for all the news of a moment.
let cockpitPending = 0;

function cockpitSoon() {
  cockpitPending ||= setTimeout(() => {
    cockpitPending = 0;
    renderCockpit();
  }, 100);
}

const firstStepsKey = "goworker.first_steps";
let firstStepsHidden = storedChoice(firstStepsKey) === "hidden";

// renderFirstSteps leads a new person through one whole turn. It goes away by itself when they did it.
function renderFirstSteps(tasks, approvals) {
  const waiting = tasks.find(({ status }) => status === "awaiting_approval");
  const steps = GoWorkerLogic.firstSteps({ projects: currentConfig ? currentConfig.projects ?? {} : undefined, workflows: currentSnapshot.workflows, tasks, approvals });
  const card = $("first-steps");
  card.hidden = firstStepsHidden || steps.every(({ done }) => done);
  if (card.hidden) return;
  $("first-steps-hide").onclick = () => {
    firstStepsHidden = true;
    storeChoice(firstStepsKey, "hidden");
    card.hidden = true;
  };
  const next = steps.find(({ done }) => !done);
  $("first-steps-heading").textContent = t("cabin.step", { n: steps.indexOf(next) + 1, total: steps.length });
  $("first-step").textContent = t(`first.${next.id}`);
  const open = $("first-open");
  open.hidden = next.id === "approve" && !waiting;
  open.disabled = next.id === "task" && !daemonLive();
  open.onclick = () => {
    if (next.id === "project") $("cockpit").querySelector("[data-connect-project]").click();
    else if (next.id === "workflow") {
      setTab("workflows");
      $("tab-workflows").focus();
    } else if (next.id === "task") $("new-task-button").click();
    else if (waiting) openTask(waiting.id);
  };
}

function renderCockpit(force = false) {
  const section = $("cockpit");
  if (!currentSnapshot) {
    section.hidden = true;
    return;
  }
  section.hidden = false;
  const now = cockpitTime();
  const matters = refreshAttention();
  const tasks = currentSnapshot.tasks ?? [];
  const approvals = currentSnapshot.approvals ?? [];
  const workflows = currentSnapshot.workflows ?? {};
  const gauges = GoWorkerLogic.providerGauges({ report: currentProviders, limits: currentLimits, members: currentMembers, eventsByTask: taskEvents, nowMs: Date.now() });
  renderStatus(matters, gauges, now, force);
  if (activeTab !== "cockpit") return;
  const input = { tasks, eventsByTask: taskEvents, workflows, members: currentMembers, nowMs: now, hub: currentSnapshot.hub, matters };
  const rows = GoWorkerLogic.flightRows(input);
  renderAttention(matters, force);
  renderFirstSteps(tasks, approvals);
  renderCrew(GoWorkerLogic.crewRows(input, rows));
  renderQuota(gauges);
  renderFlight(rows, tasks, force);
  renderFlightLog(input, force);
}

// Relative times and countdowns move without new events, so redraw on a slow tick while the Cockpit or Work tab is visible.
function startCockpitTimer() {
  if (cockpitTimer) return;
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && daemonLive()) {
      void loadCockpitSources(false);
      renderCockpit();
    }
  });
  cockpitTimer = setInterval(() => {
    if (document.hidden) {
      if (currentInbox) refreshAttention();
      return;
    }
    if (!daemonLive()) {
      if (currentSnapshot && activeTab === "cockpit") renderCockpit();
      return;
    }
    void loadCockpitSources(false);
    if (activeTab !== "cockpit") renderCockpit();
    if (activeTab === "work" && currentSnapshot) {
      // Waiting ages move without new events.
      renderBoard();
      if (shownTaskId) updateSummaryTimes(taskEvents.get(shownTaskId) ?? []);
      return;
    }
    if (activeTab === "team") {
      // Elapsed step times on the Team cards move without new events.
      refreshTeamActivity();
      return;
    }
    if (activeTab !== "cockpit") return;
    if (!currentMembers) void loadRoster();
    renderCockpit();
  }, cockpitTickMs);
}
