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

async function sendAction(url, body, successMessage) {
  setFeedback("");
  try {
    await request(url, post(body === undefined ? undefined : JSON.stringify(body)));
    setFeedback(successMessage, "green");
  } catch (error) {
    setFeedback(errorText(error), "red");
  }
}

async function loadUsage(force = false) {
  const now = Date.now();
  if (!force && now - usageLoadedAt < 3000) return;
  usageLoadedAt = now;
  try {
    const report = await request("./usage?days=7");
    currentUsage = report;
    usageByTask = GoWorkerLogic.taskUsageMap(report);
    renderCockpit();
    if ($("usage-dialog").open) renderUsageDialog();
    if (currentSnapshot) {
      queueKey = "";
      renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
    }
  } catch {
    // Keep the last rendered usage if the endpoint is unavailable.
  }
}

async function loadTeam() {
  const errNode = $("team-error");
  try {
    const [teamData, configData] = await Promise.all([
      request("./team"),
      request("./config"),
    ]);
    currentTeam = teamData;
    currentConfigRevision = configData?.revision ?? "";
    currentConfig = configData?.config ?? null;
    teamConfigLoaded = true;
    workflowsConfigLoaded = true;
    homeConfigChecked = true;
    errNode.hidden = true;
    errNode.textContent = "";
    renderTeam();
    renderOnboarding();
  } catch (error) {
    errNode.hidden = false;
    errNode.textContent = errorText(error, "team.load_failed");
  }
}

async function loadWorkflows() {
  const errNode = $("workflows-error");
  try {
    const configData = await request("./config");
    currentConfigRevision = configData?.revision ?? "";
    currentConfig = configData?.config ?? null;
    workflowsConfigLoaded = true;
    homeConfigChecked = true;
    errNode.hidden = true;
    errNode.textContent = "";
    renderWorkflows();
    renderOnboarding();
    loadTriggers();
  } catch (error) {
    errNode.hidden = false;
    errNode.textContent = errorText(error, "workflows.load_failed");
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
      currentConfigRevision = configData?.revision ?? "";
      currentConfig = configData?.config ?? null;
      homeConfigChecked = true;
      renderOnboarding();
    } catch {
      // Daemon connection status is already handled by watchFeed.
    } finally {
      homeConfigRequest = null;
    }
  })();
  return homeConfigRequest;
}

async function watchFeed() {
  let after = 0;
  let refresh = true;
  while (true) {
    try {
      if (refresh) {
        renderSnapshot(await request("./snapshot.json"));
        refresh = false;
        connectionStatus(null);
      }
      const page = await request(`./api/feed?after=${after}`);
      connectionStatus(null);
      const selected = [];
      let configPublished = false;
      for (const event of page.events ?? []) {
        if (event.seq <= after) continue;
        after = event.seq;
        if (stateKinds.has(event.kind)) refresh = true;
        if (event.kind === "config_published") configPublished = true;
        if (!event.task_id) continue;
        if (!taskEvents.has(event.task_id)) taskEvents.set(event.task_id, []);
        taskEvents.get(event.task_id).push(event);
        if (event.task_id === shownTaskId) selected.push(event);
      }
      if (selected.length) appendEvents(selected);
      if (page.events?.length) {
        renderCockpit();
        refreshTeamActivity();
        if (page.events.some((event) => event.kind === "member_assigned" || event.kind === "member_queued")) refreshTeamLoad();
        if (activeTab === "workflows" && page.events.some((event) => event.kind.startsWith("trigger_"))) loadTriggers();
      }
      if (configPublished) {
        void checkHomeConfig(true);
        if (activeTab === "team" && !$("team-drawer")?.open) void loadTeam();
        if (activeTab === "workflows" && !$("workflow-drawer")?.open) void loadWorkflows();
      }
    } catch (error) {
      connectionStatus(error);
      await new Promise((resolve) => setTimeout(resolve, 1000));
    }
  }
}
