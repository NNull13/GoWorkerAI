"use strict";

// The Cockpit combines the snapshot and feed with the inbox, roster, providers and usage.

const cockpitRefreshMs = 30000;
const cockpitTickMs = 10000;

async function loadCockpitSources(force = false) {
  const now = Date.now();
  if (!force && now - cockpitLoadedAt < cockpitRefreshMs) return;
  cockpitLoadedAt = now;
  void loadInbox();
  void loadLimits();
  void loadUsage(1);
  if (activeTab === "providers" && providerPeriod !== 1) void loadUsage(providerPeriod);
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

function compactNumber(value) {
  // Not the regional format: British English writes a million as "m".
  return new Intl.NumberFormat(language, { notation: "compact", maximumFractionDigits: 1 }).format(value);
}

function clockTime(ms) {
  return dateFormatter({ hour: "2-digit", minute: "2-digit" }).format(new Date(ms));
}

function spanText(ms) {
  return GoWorkerLogic.formatStepDuration(ms, formatNumber, formatDecimal).replace(/(\d)m\b/g, "$1 min");
}

// ageText is how long ago something happened, or how long it has lasted so far: whole seconds under a
// minute, and whole minutes after it.
function ageText(ms) {
  return ms < 60000 ? `${formatNumber(Math.floor(ms / 1000))}s` : crewAge(Math.floor(ms / 60000) * 60000);
}

const cockpitSectionChoices = new Map();

function renderCockpitSection(key, toggleID, contentID, defaultOpen) {
  const storageKey = "goworker.cockpit." + key;
  const toggle = $(toggleID);
  const content = $(contentID);
  const open = GoWorkerLogic.cockpitSectionOpen(cockpitSectionChoices.get(key) ?? storedChoice(storageKey), defaultOpen);
  toggle.setAttribute("aria-expanded", String(open));
  content.hidden = !open;
  toggle.onclick = () => {
    const choice = open ? "closed" : "open";
    cockpitSectionChoices.set(key, choice);
    storeChoice(storageKey, choice);
    renderCockpit(true);
  };
  return open;
}

async function copyCommand(command) {
  try {
    await navigator.clipboard.writeText(command);
    setFeedback(t("cockpit.alert.copied", { command }), "green");
  } catch {
    setFeedback(command, "amber");
  }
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
    $("attention-heading").focus({ preventScroll: true });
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

// A changed row can be replaced even when its action still exists elsewhere in the cockpit.
function rememberCockpitFocus(section) {
  const node = document.activeElement;
  if (!section.contains(node)) return null;
  const menu = node.closest(".card-menu");
  const action = node.dataset.focus ?? menu?.firstChild.dataset.focus;
  const fallback = node.closest("#attention") ? "attention-heading"
    : node.closest("#crew") ? "crew-heading"
    : node.closest("#cockpit-providers-card") ? "cockpit-provider-toggle"
    : node.closest("#flight-log") ? "log-toggle" : "attention-heading";
  return { node, action, fallback };
}

function restoreCockpitFocus(section, focus) {
  if (!focus) return;
  const usable = (node) => {
    if (!node?.isConnected || node.disabled || node.closest("[hidden]")) return false;
    const fold = node.closest("details:not([open])");
    return !fold || fold.firstElementChild.contains(node);
  };
  if (document.activeElement === focus.node && usable(focus.node)) return;
  const action = focus.action && [...section.querySelectorAll("[data-focus]")]
    .find((node) => node.dataset.focus === focus.action && usable(node));
  const target = usable(focus.node) ? focus.node : action || $(focus.fallback);
  (usable(target) ? target : $("attention-heading")).focus({ preventScroll: true });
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
  const gauges = currentGauges();
  const status = renderStatus(matters, gauges, now, force);
  if (activeTab === "providers") renderProvidersTab(gauges);
  if (activeTab !== "cockpit") return;
  const input = { tasks, eventsByTask: taskEvents, workflows, members: currentMembers, nowMs: now };
  const focus = rememberCockpitFocus(section);
  renderAttention(matters, status, force);
  renderFirstSteps(tasks, approvals);
  renderCrew(input, force);
  renderCockpitProviders(gauges);
  renderFlightLog(input);
  restoreCockpitFocus(section, focus);
}

// Relative times and countdowns move without new events, so redraw on a slow tick while the Cockpit or Work tab is visible.
function startCockpitTimer() {
  if (cockpitTimer) return;
  // The row of free members is measured, so a new width needs a new drawing.
  window.addEventListener("resize", cockpitSoon);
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
      if (currentSnapshot && ["cockpit", "providers"].includes(activeTab)) renderCockpit();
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
