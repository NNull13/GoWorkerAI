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
    renderUsageStrip(report);
    if (currentSnapshot) {
      queueKey = "";
      renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
    }
  } catch {
    // Keep the last rendered usage if the endpoint is unavailable.
  }
}

async function loadTeam() {
  try {
    const data = await request("./team");
    currentTeam = data;
    renderTeam(data);
  } catch (error) {
    const errNode = $("team-error");
    errNode.hidden = false;
    errNode.textContent = errorText(error, "team.load_failed");
  }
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
      for (const event of page.events ?? []) {
        if (event.seq <= after) continue;
        after = event.seq;
        if (stateKinds.has(event.kind)) refresh = true;
        if (!event.task_id) continue;
        if (!taskEvents.has(event.task_id)) taskEvents.set(event.task_id, []);
        taskEvents.get(event.task_id).push(event);
        if (event.task_id === shownTaskId) selected.push(event);
      }
      if (selected.length) appendEvents(selected);
    } catch (error) {
      connectionStatus(error);
      await new Promise((resolve) => setTimeout(resolve, 1000));
    }
  }
}
