"use strict";

const $ = (id) => document.getElementById(id);
const activeStatuses = new Set(["running", "cancelling", "awaiting_approval", "ready"]);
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
};
const statusTones = {
  queued: "blue",
  running: "blue",
  cancelling: "amber",
  awaiting_approval: "amber",
  ready: "blue",
  succeeded: "green",
  failed: "red",
  interrupted: "red",
  pending: "amber",
};
const dateFormat = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC", year: "numeric", month: "short", day: "numeric",
  hour: "2-digit", minute: "2-digit", hourCycle: "h23",
});
const timeFormat = new Intl.DateTimeFormat("en-GB", {
  timeZone: "UTC", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
});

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

function renderHub(snapshot, active, queued, approvals) {
  const state = $("hub-state");
  state.className = snapshot.hub.paused ? "tone-amber" : "tone-green";
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  state.replaceChildren(dot, snapshot.hub.paused ? "Paused" : "Unpaused");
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
  const subjectFields = element("dl", "subject-fields");
  appendField(subjectFields, "Subject hash", approval.hash, "mono");
  appendField(subjectFields, "Policy revision", subject.policy_revision, "mono");
  appendField(subjectFields, "Workspace snapshot", subject.snapshot, "mono");
  appendField(subjectFields, "Attempt", approval.attempt_id, "mono");
  subjectDetails.append(element("summary", "", "Subject details"), subjectFields);
  header.append(element("code", "approval-id", approval.id), fields, subjectDetails);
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
  $("task-detail").hidden = false;
  $("task-id").textContent = task.id;
  $("task-project").textContent = task.project;
  $("task-title").textContent = taskTitle(task);
  $("task-status").replaceChildren(badge(task.status));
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

function renderSnapshot(snapshot) {
  const tasks = snapshot.tasks;
  const active = tasks.find((task) => activeStatuses.has(task.status));
  const approvals = snapshot.approvals.filter((approval) => approval.state === "pending");
  renderHub(snapshot, active, tasks.filter((task) => task.status === "queued"), approvals);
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

  function select(index) {
    const task = tasks[index];
    buttons.forEach((button, i) => {
      if (i === index) button.setAttribute("aria-current", "true");
      else button.removeAttribute("aria-current");
    });
    renderTask(task, snapshot.events[task.id] ?? [], approvals.find((approval) => approval.task_id === task.id));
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

  if (tasks.length) select(active ? tasks.indexOf(active) : 0);
  $("workspace").hidden = false;
}

async function load() {
  const status = $("load-status");
  try {
    const response = await fetch("./snapshot.json");
    if (!response.ok) throw new Error(`Snapshot response: ${response.status}`);
    const snapshot = await response.json();
    renderSnapshot(snapshot);
    status.hidden = true;
  } catch (error) {
    status.textContent = "Could not load the fixture snapshot.";
    console.error(error);
  }
}

load();
