"use strict";

const $ = (id) => document.getElementById(id);
const activeStatuses = new Set(["running", "cancelling", "awaiting_approval", "ready"]);
const cancellableStatuses = new Set(["queued", "running", "awaiting_approval", "ready"]);
const statusLabels = {
  queued: "Queued",
  running: "Running",
  cancelling: "Cancelling",
  awaiting_approval: "Awaiting approval",
  ready: "Ready",
  succeeded: "Succeeded",
  failed: "Failed",
  cancelled: "Cancelled",
  interrupted: "Interrupted",
  pending: "Pending",
  approved: "Approved",
  rejected: "Rejected",
  expired: "Expired",
  superseded: "Superseded",
};
const statusTones = {
  queued: "blue",
  running: "blue",
  cancelling: "amber",
  awaiting_approval: "amber",
  ready: "blue",
  succeeded: "green",
  approved: "green",
  failed: "red",
  rejected: "red",
  expired: "red",
  interrupted: "red",
  pending: "amber",
  superseded: "neutral",
};
const apiErrorMessages = {
  EVIDENCE_CHANGED: "The workspace evidence or subject hash changed. Refresh and review before deciding again.",
  POLICY_CHANGED: "Execution authority changed, so this approval was superseded.",
  REASON_REQUIRED: "Enter a reason before rejecting an approval.",
  NOT_FOUND: "The requested task or approval could not be found.",
  CONFLICT: "This action conflicts with the current task or approval state.",
  REVISION_CONFLICT: "The active configuration revision changed. Refresh and try again.",
  AUTHORITY_CONFIRMATION: "The new configuration changes execution authority and requires confirmation.",
  IDEMPOTENCY_CONFLICT: "The idempotency key already belongs to a different request.",
  INVALID_REQUEST: "The request payload was rejected as invalid.",
  NO_ACTIVE_CONFIG: "No active configuration is published on the hub.",
  CONFIG_INVALID: "The configuration failed validation.",
  INPUT_INVALID: "The task inputs failed validation.",
  EXPECT_REQUIRED: "Provide the expected revision before publishing.",
  INTERNAL: "The hub reported an internal error.",
  DAEMON_UNAVAILABLE: "The daemon is not reachable.",
};
const dateFormat = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC", year: "numeric", month: "short", day: "numeric",
  hour: "2-digit", minute: "2-digit", hourCycle: "h23",
});
const timeFormat = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
});

let currentSnapshot = null;
let selectedTaskId = null;

function element(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = content;
  return node;
}

function label(status) {
  return statusLabels[status] ?? status.replaceAll("_", " ");
}

function badge(status) {
  const node = element("span", `badge tone-${statusTones[status] ?? "neutral"}`);
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  node.append(dot, label(status));
  return node;
}

function timestamp(value, format = dateFormat) {
  const node = element("time", "numeric", format.format(new Date(value)));
  node.dateTime = value;
  return node;
}

function appendField(list, key, value, className) {
  const row = element("div");
  const detail = element("dd", className);
  detail.append(value);
  row.append(element("dt", "", key), detail);
  list.append(row);
}

function taskTitle(task) {
  const summary = task.inputs?.summary;
  return typeof summary === "string" && summary.trim() ? summary : task.workflow;
}

function formatAPIError(payload, status) {
  const known = payload?.code ? apiErrorMessages[payload.code] : "";
  if (known) return `${known} (${payload.code})`;
  if (payload?.message) return payload.message;
  return `Action failed (HTTP ${status}).`;
}

function setFeedback(text, tone = "info") {
  const node = $("action-feedback");
  if (!text) {
    node.hidden = true;
    node.textContent = "";
    node.className = "action-feedback";
    return;
  }
  node.hidden = false;
  node.textContent = text;
  node.className = `action-feedback tone-${tone}`;
}

async function sendAction(url, body, successMessage) {
  setFeedback("");
  try {
    const options = { method: "POST" };
    if (body !== undefined) {
      options.headers = { "Content-Type": "application/json" };
      options.body = JSON.stringify(body);
    }
    const response = await fetch(url, options);
    const payload = await response.json().catch(() => null);
    if (!response.ok) {
      setFeedback(formatAPIError(payload, response.status), "red");
      return false;
    }
    await load(true);
    setFeedback(successMessage, "green");
    return true;
  } catch (error) {
    console.error(error);
    setFeedback("Could not reach the desktop backend.", "red");
    return false;
  }
}

function renderHub(snapshot, active, queued, approvals) {
  const state = $("hub-state");
  state.className = snapshot.hub.paused ? "tone-amber" : "tone-green";
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  state.replaceChildren(dot, snapshot.hub.paused ? "Paused" : "Unpaused");
  const resume = $("resume-button");
  resume.hidden = !snapshot.hub.paused;
  resume.onclick = () => sendAction("./resume", undefined, "Hub resumed.");

  const revision = $("hub-revision");
  revision.replaceChildren("Config ", element("code", "", snapshot.hub.revision.slice(0, 12)));
  revision.title = snapshot.hub.revision;

  $("worker-slot").textContent = active ? "1 / 1 occupied" : "0 / 1 occupied";
  $("worker-note").textContent = active ? `${active.id} · ${label(active.status)}` : "Worker idle";
  $("queue-count").textContent = `${queued.length} waiting`;
  $("queue-note").textContent = queued.length ? `${queued[0].id} is next` : "Queue empty";
  $("approval-count").textContent = `${approvals.length} ${approvals.length === 1 ? "request" : "requests"}`;
  $("approval-note").textContent = approvals.length ? `${approvals[0].id} · ${approvals[0].task_id}` : "No pending decisions";
  $("snapshot-time").replaceChildren("Snapshot · ", timestamp(snapshot.at), " UTC");
}

function renderApproval(approval) {
  const detail = $("approval-detail");
  const status = $("approval-status");
  detail.replaceChildren();
  status.replaceChildren();
  if (!approval) {
    detail.append(element("p", "empty", "No pending approval for this task."));
    return;
  }

  status.append(badge(approval.state));
  const { subject } = approval;
  const header = element("div", "approval-card");
  const fields = element("dl", "approval-fields");
  const expiry = element("span");
  expiry.append(timestamp(approval.expires), " UTC");
  appendField(fields, "Expires", expiry);
  appendField(fields, "Step", String(approval.step), "mono");

  const subjectDetails = element("details", "subject-details");
  subjectDetails.open = true;
  const subjectFields = element("dl", "subject-fields");
  appendField(subjectFields, "Subject hash", approval.hash, "mono");
  appendField(subjectFields, "Policy revision", subject.policy_revision, "mono");
  appendField(subjectFields, "Workspace snapshot", subject.snapshot, "mono");
  appendField(subjectFields, "Attempt", approval.attempt_id, "mono");
  subjectDetails.append(element("summary", "", "Subject details (bound to decision)"), subjectFields);
  header.append(element("code", "approval-id", approval.id), fields, subjectDetails);

  if (approval.state === "pending") {
    const controls = element("div", "approval-controls");
    const reasonLabel = element("label", "reason-label", "Decision reason (required to reject)");
    reasonLabel.htmlFor = "approval-reason";
    const reasonInput = element("textarea", "reason-input");
    reasonInput.id = "approval-reason";
    reasonInput.rows = 2;
    reasonInput.placeholder = "Optional for approve, required for reject";

    const actions = element("div", "approval-actions");
    const approveButton = element("button", "action-button action-primary", "Approve");
    approveButton.type = "button";
    approveButton.addEventListener("click", () => {
      sendAction(
        `./approvals/${encodeURIComponent(approval.id)}`,
        { approve: true, hash: approval.hash, reason: reasonInput.value.trim() },
        `Approved ${approval.id}.`
      );
    });

    const rejectButton = element("button", "action-button action-danger", "Reject");
    rejectButton.type = "button";
    rejectButton.addEventListener("click", () => {
      const reason = reasonInput.value.trim();
      if (!reason) {
        setFeedback(apiErrorMessages.REASON_REQUIRED + " (REASON_REQUIRED)", "red");
        reasonInput.focus();
        return;
      }
      sendAction(
        `./approvals/${encodeURIComponent(approval.id)}`,
        { approve: false, hash: approval.hash, reason },
        `Rejected ${approval.id}.`
      );
    });
    actions.append(approveButton, rejectButton);
    controls.append(reasonLabel, reasonInput, actions);
    header.append(controls);
  }

  detail.append(header, element("h4", "evidence-heading", "Step evidence"));

  const evidence = subject.evidence ?? [];
  if (!evidence.length) detail.append(element("p", "empty", "No evidence attached."));
  for (const item of evidence) {
    const card = element("details", "evidence-card");
    const body = element("div", "evidence-body");
    const files = element("dl", "evidence-files");
    appendField(files, "Report", item.report, "mono");
    appendField(files, "Log", item.log, "mono");
    appendField(files, "Snapshot", item.snapshot, "mono");
    if (item.output) body.append(element("pre", "", item.output));
    body.append(files);
    card.append(element("summary", "", item.step), body);
    detail.append(card);
  }
}

function renderTimeline(events) {
  const list = $("event-list");
  list.replaceChildren();
  $("events-empty").hidden = events.length > 0;
  $("event-count").textContent = `${events.length} ${events.length === 1 ? "event" : "events"}`;
  for (const event of events) {
    const tone = statusTones[event.kind] ?? (event.kind === "step_completed" ? "green" : "neutral");
    const row = element("li", `event tone-${tone}`);
    const header = element("div", "event-header");
    const title = event.kind === "step_completed" ? "Step completed" : label(event.kind);
    const time = timestamp(event.at, timeFormat);
    time.title = `${dateFormat.format(new Date(event.at))} UTC`;
    time.setAttribute("aria-label", `${time.textContent} UTC`);
    header.append(element("strong", "", title), time);
    row.append(header);
    const subject = event.data?.step ?? event.data?.approval_id ?? event.data?.reason;
    if (subject) row.append(element("code", "event-subject", subject));
    if (event.data && Object.keys(event.data).length > 0) {
      const payload = element("details", "event-payload");
      payload.append(element("summary", "", `Event #${event.seq} · step ${event.step}`),
        element("pre", "", JSON.stringify(event.data, null, 2)));
      row.append(payload);
    } else {
      row.append(element("p", "event-index", `Event #${event.seq} · step ${event.step}`));
    }
    list.append(row);
  }
}

function renderTask(task, events, approval) {
  selectedTaskId = task.id;
  $("task-detail").hidden = false;
  $("task-id").textContent = task.id;
  $("task-project").textContent = task.project;
  $("task-title").textContent = taskTitle(task);
  $("task-status").replaceChildren(badge(task.status));

  const cancelButton = $("cancel-task-button");
  cancelButton.hidden = !cancellableStatuses.has(task.status);
  cancelButton.onclick = () => sendAction(
    `./tasks/${encodeURIComponent(task.id)}/cancel`,
    undefined,
    `Cancellation requested for ${task.id}.`
  );

  const meta = $("task-meta");
  meta.replaceChildren();
  appendField(meta, "Workflow", task.workflow, "mono");
  appendField(meta, "Step index", String(task.step), "mono");
  const revision = element("code", "", task.revision.slice(0, 12));
  revision.title = task.revision;
  appendField(meta, "Config revision", revision);
  const reason = $("task-reason");
  reason.hidden = !task.reason;
  reason.textContent = task.reason ? `Reason: ${task.reason}` : "";
  renderTimeline(events);
  renderApproval(approval);
}

function renderSnapshot(snapshot, preserveSelection = false) {
  currentSnapshot = snapshot;
  const tasks = snapshot.tasks;
  const active = tasks.find((task) => activeStatuses.has(task.status));
  const pendingApprovals = snapshot.approvals.filter((approval) => approval.state === "pending");
  renderHub(snapshot, active, tasks.filter((task) => task.status === "queued"), pendingApprovals);
  $("queue-empty").hidden = tasks.length > 0;
  $("task-count").textContent = `${tasks.length} ${tasks.length === 1 ? "task" : "tasks"} · FIFO order`;

  const list = $("task-list");
  list.replaceChildren();
  const buttons = tasks.map((task) => {
    const item = element("li");
    const button = element("button", "task-button");
    button.type = "button";
    const top = element("span", "queue-task-top");
    top.append(element("code", "", task.id), badge(task.status));
    button.append(top, element("strong", "queue-task-title", taskTitle(task)),
      element("span", "queue-project", task.project));
    item.append(button);
    list.append(item);
    return button;
  });

  function select(index, clearFeedback = true) {
    const task = tasks[index];
    buttons.forEach((button, i) => {
      if (i === index) button.setAttribute("aria-current", "true");
      else button.removeAttribute("aria-current");
    });
    if (clearFeedback) setFeedback("");
    const approval = pendingApprovals.find((item) => item.task_id === task.id)
      ?? snapshot.approvals.find((item) => item.task_id === task.id);
    renderTask(task, snapshot.events[task.id] ?? [], approval);
    $("selection-announcement").textContent = `Selected ${task.id}: ${taskTitle(task)}`;
  }

  buttons.forEach((button, index) => {
    button.addEventListener("click", () => select(index));
    button.addEventListener("keydown", (event) => {
      let destination;
      switch (event.key) {
        case "ArrowUp": destination = Math.max(0, index - 1); break;
        case "ArrowDown": destination = Math.min(buttons.length - 1, index + 1); break;
        case "Home": destination = 0; break;
        case "End": destination = buttons.length - 1; break;
        default: return;
      }
      event.preventDefault();
      buttons[destination].focus();
      select(destination);
    });
  });

  if (tasks.length) {
    let targetIndex = active ? tasks.indexOf(active) : 0;
    if (preserveSelection && selectedTaskId) {
      const existing = tasks.findIndex((task) => task.id === selectedTaskId);
      if (existing >= 0) targetIndex = existing;
    }
    select(targetIndex, !preserveSelection);
  }
  $("workspace").hidden = false;
}

let loading = false;
let lastKey = "";

async function load(preserveSelection = false, poll = false) {
  if (loading) return;
  loading = true;
  const status = $("load-status");
  try {
    const response = await fetch("./snapshot.json");
    const snapshot = await response.json().catch(() => null);
    if (!response.ok) {
      status.textContent = formatAPIError(snapshot, response.status);
      status.hidden = false;
      return;
    }
    const { at, ...rest } = snapshot;
    const key = JSON.stringify(rest);
    // Skip a poll that changes nothing, or one that would wipe a reason being typed.
    const typing = document.activeElement?.matches("textarea, input");
    if (poll && (key === lastKey || typing)) return;
    lastKey = key;
    renderSnapshot(snapshot, preserveSelection);
    status.hidden = true;
  } catch (error) {
    status.textContent = "Could not reach the desktop backend.";
    status.hidden = false;
    console.error(error);
  } finally {
    loading = false;
  }
}

load();
setInterval(() => load(true, true), 2000);
