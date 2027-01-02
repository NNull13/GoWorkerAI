"use strict";

class RequestError extends Error {
  constructor(payload, status) {
    super(payload?.message ?? `HTTP ${status}`);
    this.payload = payload;
    this.status = status;
  }
}

async function request(url, options) {
  const response = await fetch(url, options);
  const payload = await response.json().catch(() => null);
  if (!response.ok) throw new RequestError(payload, response.status);
  return payload;
}

function post(body) {
  if (body === undefined) return { method: "POST" };
  return { method: "POST", headers: { "Content-Type": "application/json" }, body };
}

// The actions sent and not answered yet. The same button pressed again, with the mouse and the
// keyboard, must not send its action twice: the second one would answer with a conflict and hide
// the success of the first.
const actionsSending = new Set();

// sendAction runs an action, says how it went, and answers whether it worked. The message can be a
// function of the answer.
async function sendAction(url, body, successMessage) {
  if (actionsSending.has(url)) return false;
  actionsSending.add(url);
  setFeedback("");
  try {
    const answer = await request(url, post(body === undefined ? undefined : JSON.stringify(body)));
    setFeedback(typeof successMessage === "function" ? successMessage(answer) : successMessage, "green");
    return true;
  } catch (error) {
    setFeedback(errorText(error), "red");
    return false;
  } finally {
    actionsSending.delete(url);
  }
}

// refreshState reads the snapshot and the inbox again after an action, without waiting for the feed.
async function refreshState() {
  try {
    renderSnapshot(await loadSnapshot());
    void loadInbox();
  } catch (error) {
    setFeedback(errorText(error), "red");
  }
}

// loadSnapshot reads the current state, reading again the older finished tasks a person loaded.
async function loadSnapshot() {
  const snapshot = await request("./snapshot.json");
  if (!olderLoaded) return snapshot;
  return GoWorkerLogic.reloadOlderTasks(snapshot, currentSnapshot, (before) => request(`./tasks?before=${encodeURIComponent(before)}`));
}

// loadOlderTasks adds the next page of finished tasks to the list.
async function loadOlderTasks() {
  const button = $("load-older");
  button.disabled = true;
  try {
    const page = await request(`./tasks?before=${encodeURIComponent(currentSnapshot.next)}`);
    olderLoaded = true;
    renderSnapshot(GoWorkerLogic.withOlderTasks(currentSnapshot, { tasks: page.tasks, next: page.next }));
  } catch (error) {
    setFeedback(errorText(error), "red");
  } finally {
    button.disabled = false;
  }
}

const usageReports = new Map();
const usageRequests = new Set();

function usageReading(days) {
  return usageReports.get(days) ?? [...usageReports]
    .filter(([period]) => period >= days)
    .sort(([a], [b]) => a - b)[0]?.[1];
}

async function loadUsage(days, force = false) {
  const now = Date.now();
  if (usageRequests.has(days) || (!force && now - (usageReports.get(days)?.at ?? 0) < 3000)) return;
  usageRequests.add(days);
  try {
    const report = await request(`./usage?days=${days}`);
    usageReports.set(days, { report, at: Date.now() });
  } catch {
    // Keep the last rendered usage if the endpoint is unavailable.
  } finally {
    usageRequests.delete(days);
    cockpitSoon();
    if (days === 7 && $("usage-dialog").open) renderUsageDialog();
  }
}

// loadTaskHistory reads a task's full recorded history when it is selected, so a
// transcript the in-memory feed already pruned still shows in full.
async function loadTaskHistory(id) {
  try {
    const history = await request(`./tasks/${encodeURIComponent(id)}/events`);
    taskEvents.set(id, GoWorkerLogic.mergeEvents(taskEvents.get(id), history));
    if (shownTaskId === id) {
      appendEvents(taskEvents.get(id), true);
      updateSummaryTimes(taskEvents.get(id));
      const task = currentSnapshot?.tasks.find((task) => task.id === id);
      if (task?.status === "failed") renderStopBanner(task);
    }
  } catch {
    // The live feed still shows what it has; the next selection tries again.
  }
}

// loadRoster reads who runs and waits for each member. Every view that names members uses it, so it
// loads with the first snapshot and again when the hub assigns or queues a member, on any tab.
let rosterRequest = null;

function loadRoster() {
  if (rosterRequest) return rosterRequest;
  rosterRequest = request("./team").then((data) => {
    currentMembers = data?.members ?? [];
    if (currentTeam) currentTeam = { ...currentTeam, members: currentMembers };
    cockpitSoon();
    refreshTeamActivity();
  }).catch(() => {
    // Keep the last roster; the next snapshot or assignment tries again.
  }).finally(() => {
    rosterRequest = null;
  });
  return rosterRequest;
}

// readHomeConfig adopts a completed configuration response.
function readHomeConfig(data) {
  if (!data || !Object.hasOwn(data, "config")) return;
  const reset = data.config === null && data.revision === "" && (!homeConfigChecked || currentConfig !== null);
  if (reset) {
    firstStepsHidden = false;
    boardDoneOpen = false;
    boardDoneLimit = boardDonePage;
    try {
      localStorage.removeItem(firstStepsKey);
      localStorage.removeItem(boardDoneKey);
    } catch {
      // The views still reset when browser storage is unavailable.
    }
  }
  currentConfigRevision = data.revision ?? "";
  currentConfig = data.config;
  homeConfigChecked = true;
  renderOnboarding();
  if (reset && currentSnapshot) {
    renderBoard();
    renderCockpit();
  }
}

async function loadTeam() {
  const errNode = $("team-error");
  void loadTeamWork();
  try {
    const [teamData, configData] = await Promise.all([
      request("./team"),
      request("./config"),
    ]);
    currentTeam = teamData;
    currentMembers = teamData?.members ?? currentMembers;
    readHomeConfig(configData);
    teamConfigLoaded = true;
    workflowsConfigLoaded = true;
    errNode.hidden = true;
    errNode.textContent = "";
    renderTeam();
  } catch (error) {
    errNode.hidden = false;
    errNode.textContent = errorText(error, "team.load_failed");
    $("team-loading").hidden = true;
  }
}

async function loadWorkflows() {
  const errNode = $("workflows-error");
  try {
    // Without the functions, a step can still use a mail.
    const [configData, list] = await Promise.all([request("./config"), request("./functions").catch(() => toolbox)]);
    toolbox = list;
    readHomeConfig(configData);
    workflowsConfigLoaded = true;
    errNode.hidden = true;
    errNode.textContent = "";
    renderWorkflows();
    loadTriggers();
  } catch (error) {
    errNode.hidden = false;
    errNode.textContent = errorText(error, "workflows.load_failed");
    $("workflows-loading").hidden = true;
  }
}

let homeConfigRequest = null;

async function checkHomeConfig(force = false) {
  if (homeConfigChecked && !force) {
    renderOnboarding();
    return;
  }
  if (homeConfigRequest && !force) return homeConfigRequest;
  homeConfigRequest = (async () => {
    try {
      const configData = await request("./config");
      readHomeConfig(configData);
    } catch {
      // Daemon connection status is already handled by watchFeed.
    } finally {
      homeConfigRequest = null;
    }
  })();
  return homeConfigRequest;
}

// watchFeed follows the events. While a page says that more wait, as when the window opens on a
// long history, it only keeps them, and reads and draws the state again once, after the last one.
async function watchFeed() {
  let after = 0;
  let refresh = true;
  let more = false;
  // What the pages read since the last drawing ask to read again.
  let news = new Set();
  while (true) {
    try {
      if (refresh && !more) {
        renderSnapshot(await loadSnapshot());
        refresh = false;
        void loadInbox();
        connectionStatus(null);
      }
      const page = await request(`./api/feed?after=${after}`);
      connectionStatus(null);
      more = page.more === true;
      const selected = [];
      for (const event of page.events ?? []) {
        if (event.seq <= after) continue;
        after = event.seq;
        if (stateKinds.has(event.kind)) refresh = true;
        if (event.kind === "hub_paused") hubPausedAt = event.at;
        if (event.kind === "hub_resumed") hubPausedAt = null;
        news.add(event.kind);
        if (event.kind === "autonomy_paused" || event.kind === "autonomy_resumed") lastAutonomyEvent = event;
        if (!event.task_id) continue;
        if (!taskEvents.has(event.task_id)) taskEvents.set(event.task_id, []);
        const kept = taskEvents.get(event.task_id);
        kept.push(event);
        if (kept.length > maxTaskEvents) taskEvents.set(event.task_id, GoWorkerLogic.pruneEvents(kept, maxTaskEvents, transcriptKinds));
        if (event.task_id === shownTaskId) selected.push(event);
      }
      if (selected.length) appendEvents(selected);
      if (more || news.size === 0) continue;
      const kinds = news;
      news = new Set();
      cockpitSoon();
      refreshTeamActivity();
      if (kinds.has("member_assigned") || kinds.has("member_queued")) void loadRoster();
      if (activeTab === "workflows" && [...kinds].some((kind) => kind.startsWith("trigger_"))) loadTriggers();
      if (kinds.has("config_published")) {
        void checkHomeConfig(true);
        if (activeTab === "team" && !$("team-drawer")?.open) void loadTeam();
        if (activeTab === "workflows" && !$("workflow-drawer")?.open) void loadWorkflows();
      }
    } catch (error) {
      connectionStatus(error);
      // A snapshot tells at once when the daemon is back; the feed answers only with news.
      refresh = true;
      more = false;
      await new Promise((resolve) => setTimeout(resolve, 1000));
    }
  }
}
