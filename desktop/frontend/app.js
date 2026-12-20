"use strict";

const $ = (id) => document.getElementById(id);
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
let submittedTaskId = null;
let shownTaskId = null;
let shownApprovalKey = null;
let shownFailureKey = "";
let catalogKey = "";
let queueKey = "";
const taskEvents = new Map();
const transcriptKinds = new Set([
  "agent_message", "agent_tool_call", "agent_tool_result", "agent_file_change", "agent_usage", "agent_error",
]);
const stateKinds = new Set([
  "queued", "running", "cancelling", "awaiting_approval", "ready", "succeeded", "failed",
  "cancelled", "interrupted", "step_completed", "approval_approved", "approval_rejected",
  "approval_expired", "approval_cancelled", "approval_superseded", "config_published", "hub_paused", "hub_resumed",
]);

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
  detail.append(value ?? "—");
  row.append(element("dt", "", key), detail);
  list.append(row);
}

function taskTitle(task) {
  const summary = task.inputs?.summary;
  return typeof summary === "string" && summary.trim() ? summary : task.workflow;
}

function formatAPIError(payload, status) {
  if (payload?.code === "DAEMON_UNAVAILABLE" && payload.message) return payload.message;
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

class RequestError extends Error {
  constructor(payload, status) {
    super(formatAPIError(payload, status));
    this.payload = payload;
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
    setFeedback(error instanceof RequestError ? error.message : "Could not reach the desktop backend.", "red");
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
  revision.replaceChildren(snapshot.hub.revision
    ? element("code", "", snapshot.hub.revision.slice(0, 12)) : "No active configuration");
  revision.title = snapshot.hub.revision ?? "";

  $("worker-slot").textContent = snapshot.hub.active_task ? "1 / 1 occupied" : "0 / 1 occupied";
  $("worker-note").textContent = active ? `${active.id} · ${label(active.status)}` : snapshot.hub.active_task ?? "Worker idle";
  $("queue-count").textContent = `${snapshot.hub.queued} waiting`;
  $("queue-note").textContent = queued.length ? `${queued[0].id} is next` : "Queue empty";
  $("approval-count").textContent = `${approvals.length} ${approvals.length === 1 ? "request" : "requests"}`;
  $("approval-note").textContent = approvals.length ? `${approvals[0].id} · ${approvals[0].task_id}` : "No pending decisions";
  $("snapshot-time").replaceChildren("Snapshot · ", timestamp(snapshot.at), " UTC");
}

function renderApproval(approval) {
  const key = approval ? `${approval.id}/${approval.hash}` : "";
  if (key === shownApprovalKey) return;
  shownApprovalKey = key;
  const detail = $("approval-detail");
  const status = $("approval-status");
  detail.replaceChildren();
  status.replaceChildren();
  if (!approval) {
    detail.append(element("p", "empty", "No pending approval for this task."));
    return;
  }

  status.append(badge(approval.state));
  const subject = approval.subject ?? {};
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

  detail.append(header);
  const review = element("div", "review-detail");
  detail.append(review);
  loadApprovalReview(approval.id, review);
}

function showUsage(value) {
  if (!value || value.known === false) return "Usage unavailable";
  return [
    ["Input", value.tokens_in], ["Output", value.tokens_out],
    ["Cached", value.cached], ["Reasoning", value.reasoning],
  ].filter(([, count]) => count !== undefined && count !== null)
    .map(([name, count]) => `${name} ${count.toLocaleString()}`).join(" · ") || "Usage unavailable";
}

function renderDiff(review, files) {
  const contents = element("ol", "diff-contents");
  const tree = element("ul", "diff-tree");
  const folders = new Map([["", tree]]);
  for (const file of files) {
    const parts = file.path.split("/");
    let path = "";
    for (const part of parts.slice(0, -1)) {
      const parent = path;
      path += `${part}/`;
      if (folders.has(path)) continue;
      const item = element("li", "diff-folder", part);
      const children = element("ul");
      item.append(children);
      folders.get(parent).append(item);
      folders.set(path, children);
    }
    const section = element("li", "diff-file");
    section.tabIndex = -1;
    section.append(element("h5", "", file.path), element("pre", "", file.patch));
    contents.append(section);
    const button = element("button", "action-button", parts.at(-1));
    button.type = "button";
    button.title = file.path;
    button.onclick = () => {
      section.focus({ preventScroll: true });
      section.scrollIntoView({ block: "nearest" });
    };
    const link = element("li");
    link.append(button);
    folders.get(path).append(link);
  }
  const nav = element("nav");
  nav.setAttribute("aria-label", "Changed files");
  nav.append(tree);
  review.append(nav, contents);
}

async function loadApprovalReview(id, review) {
  review.textContent = "Loading review…";
  try {
    const detail = await request(`./approvals/${encodeURIComponent(id)}`);
    review.replaceChildren();
    review.append(element("h4", "evidence-heading", "Workspace diff"));
    if (detail.files?.length) renderDiff(review, detail.files);
    else review.append(element("p", "empty", detail.diff_unavailable ? "Diff artifact unavailable." : "No file changes."));
    review.append(element("h4", "evidence-heading", "Checks"));
    for (const check of detail.checks ?? []) renderCheck(review, check);
    if (!detail.checks?.length) review.append(element("p", "empty", "No check result available."));
    review.append(element("h4", "evidence-heading", "Agent summary"),
      element("pre", "review-output", detail.summary || "No agent message recorded."),
      element("p", "usage", showUsage(detail.usage)));

    for (const item of detail.approval.subject?.evidence ?? []) {
      const card = element("details", "evidence-card");
      const body = element("div", "evidence-body");
      const fields = element("dl", "evidence-files");
      appendField(fields, "Report", item.report, "mono");
      appendField(fields, "Log", item.log, "mono");
      appendField(fields, "Snapshot", item.snapshot, "mono");
      if (item.output) body.append(element("pre", "", item.output));
      body.append(fields);
      card.append(element("summary", "", item.step), body);
      review.append(card);
    }
  } catch (error) {
    review.replaceChildren(element("p", "empty", error instanceof RequestError ? error.message : "Could not load the review."),
      retryButton(() => loadApprovalReview(id, review)));
  }
}

function retryButton(retry) {
  const button = element("button", "action-button", "Retry");
  button.type = "button";
  button.onclick = retry;
  return button;
}

function renderCheck(parent, check) {
  parent.append(element("p", check.status === "Failed" ? "task-reason" : "", `${check.step} · ${check.status}`));
  if (check.output) parent.append(element("pre", "review-output", check.output));
}

async function loadFailedStep(id, detail) {
  try {
    const check = await request(`./tasks/${encodeURIComponent(id)}/check`);
    if (check.status) renderCheck(detail, check);
  } catch (error) {
    detail.append(element("p", "empty", error instanceof RequestError ? error.message : "Could not load the failed step."));
  }
}

function appendEvents(events, reset = false) {
  const audit = $("event-list");
  const transcript = $("transcript-list");
  const follow = reset || transcript.scrollHeight - transcript.clientHeight - transcript.scrollTop < 24;
  if (reset) {
    audit.replaceChildren();
    transcript.replaceChildren();
  }
  for (const event of events) {
    if (transcriptKinds.has(event.kind)) {
      appendTranscript(transcript, event);
    } else if (event.kind !== "agent_session") {
      appendAuditEvent(audit, event);
    }
  }
  $("events-empty").hidden = audit.childElementCount > 0;
  $("transcript-empty").hidden = transcript.childElementCount > 0;
  $("event-count").textContent = `${audit.childElementCount} events`;
  if (follow) transcript.scrollTop = transcript.scrollHeight;
}

function appendTranscript(list, event) {
  const data = event.data ?? {};
  const row = element("li", "transcript-entry");
  const header = element("div", "event-header");
  const titles = {
    agent_message: "Message", agent_tool_call: "Tool call", agent_tool_result: "Tool result",
    agent_file_change: "File change", agent_usage: "Usage", agent_error: "Error",
  };
  const names = [titles[event.kind], data.step_id, data.tool, data.call_id].filter(Boolean);
  header.append(element("strong", "", names.join(" · ")), timestamp(event.at, timeFormat));
  row.append(header);
  const text = data.usage ? showUsage(data.usage) : data.path ? `${data.change ?? ""} ${data.path}` : data.text;
  if (text) row.append(element("pre", "", text));
  if (data.truncated) row.append(element("span", "empty", "Output truncated"));
  list.append(row);
}

function appendAuditEvent(list, event) {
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

function renderTask(task, approval) {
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
  const delivery = $("task-delivery");
  delivery.hidden = !task.delivery;
  if (task.delivery) {
    $("delivery-branch").textContent = task.delivery.branch;
    $("delivery-branch").title = task.delivery.commit;
    $("copy-checkout").onclick = () => sendAction(
      `./tasks/${encodeURIComponent(task.id)}/copy-checkout`, undefined, "Checkout command copied."
    );
  }

  const failedKey = task.status === "failed" ? `${task.id}/${task.step}` : "";
  if (failedKey !== shownFailureKey) {
    shownFailureKey = failedKey;
    const detail = $("failed-step");
    detail.replaceChildren();
    if (failedKey) {
      const output = element("div");
      detail.append(output);
      loadFailedStep(task.id, output);
    }
  }
  if (shownTaskId !== task.id) {
    shownTaskId = task.id;
    appendEvents(taskEvents.get(task.id) ?? [], true);
    $("selection-announcement").textContent = `Selected ${task.id}: ${taskTitle(task)}`;
  }
  renderApproval(approval);
}

function selectTask(id, clearFeedback = true) {
  const task = currentSnapshot.tasks.find((item) => item.id === id);
  if (!task) return;
  if (clearFeedback) setFeedback("");
  renderTask(task, currentSnapshot.approvals.find((item) => item.task_id === id));
  for (const button of document.querySelectorAll("#task-list button, #approval-inbox button")) {
    if (button.dataset.task === id) button.setAttribute("aria-current", "true");
    else button.removeAttribute("aria-current");
  }
}

function renderSnapshot(snapshot) {
  currentSnapshot = snapshot;
  const { tasks, approvals } = snapshot;
  const active = tasks.find((task) => task.id === snapshot.hub.active_task);
  renderHub(snapshot, active, tasks.filter((task) => task.status === "queued"), approvals);
  renderSubmitForm(snapshot);
  $("queue-empty").hidden = tasks.length > 0;
  $("task-count").textContent = `${tasks.length} ${tasks.length === 1 ? "task" : "tasks"} · FIFO order`;

  const key = JSON.stringify([tasks, approvals.map((item) => item.id)]);
  if (key !== queueKey) {
    queueKey = key;
    renderTaskList(tasks);
    const inbox = $("approval-inbox");
    $("inbox-empty").hidden = approvals.length > 0;
    inbox.replaceChildren();
    for (const approval of approvals) {
      const row = element("li");
      const button = element("button", "task-button");
      button.type = "button";
      button.dataset.task = approval.task_id;
      button.append(element("strong", "", `${approval.id} · ${approval.task_id}`),
        element("span", "inbox-expiry", "Expires "), timestamp(approval.expires), " UTC");
      button.onclick = () => selectTask(approval.task_id);
      row.append(button);
      inbox.append(row);
    }
  }
  if (tasks.length) {
    if (submittedTaskId && tasks.some((task) => task.id === submittedTaskId)) {
      selectedTaskId = submittedTaskId;
      submittedTaskId = null;
    }
    const chosen = tasks.find((task) => task.id === selectedTaskId) ?? active ?? tasks[0];
    selectTask(chosen.id, false);
  }
  $("task-detail").hidden = tasks.length === 0;
  $("workspace").hidden = false;
}

function renderTaskList(tasks) {
  const list = $("task-list");
  const focused = list.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  list.replaceChildren();
  const buttons = tasks.map((task) => {
    const item = element("li");
    const button = element("button", "task-button");
    button.type = "button";
    button.dataset.task = task.id;
    const top = element("span", "queue-task-top");
    top.append(element("code", "", task.id), badge(task.status));
    button.append(top, element("strong", "queue-task-title", taskTitle(task)),
      element("span", "queue-project", task.project));
    item.append(button);
    list.append(item);
    return button;
  });
  buttons.forEach((button, index) => {
    button.onclick = () => selectTask(tasks[index].id);
    button.onkeydown = (event) => {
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
      selectTask(tasks[destination].id);
    };
    if (button.dataset.task === focused) button.focus({ preventScroll: true });
  });
}

function option(value, name = value) {
  const node = element("option", "", name);
  node.value = value;
  return node;
}

function randomKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

function renderSubmitForm(snapshot) {
  const workflows = snapshot.workflows ?? {};
  const key = JSON.stringify(workflows);
  if (catalogKey === key) return;
  catalogKey = key;
  const form = $("submit-form");
  const workflow = $("submit-workflow");
  const project = $("submit-project");
  const idempotency = $("submit-key");
  const ids = Object.keys(workflows).sort();
  const previous = workflow.value;
  workflow.replaceChildren(...ids.map((id) => option(id)));
  if (ids.includes(previous)) workflow.value = previous;
  form.hidden = !ids.length;
  $("submit-empty").hidden = ids.length > 0;
  if (!ids.length) return;
  if (!idempotency.value) idempotency.value = randomKey();

  let fields = [];
  function renderFields() {
    const selected = workflows[workflow.value];
    const previousProject = project.value;
    project.replaceChildren(...selected.projects.map((id) => option(id)));
    if (selected.projects.includes(previousProject)) project.value = previousProject;
    const inputs = $("submit-inputs");
    inputs.replaceChildren();
    fields = Object.entries(selected.inputs ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([name, schema]) => {
      const choices = schema.enum ?? (schema.type === "boolean" ? ["true", "false"] : []);
      const control = element(choices.length ? "select" : schema.type === "string" ? "textarea" : "input");
      if (choices.length) {
        control.append(option("", schema.required ? "Choose a value" : "Leave unset"),
          ...choices.map((value) => option(value)));
      } else if (schema.type === "integer") {
        control.inputMode = "numeric";
      } else {
        control.rows = 2;
      }
      control.required = schema.required;
      const labelText = element("span", "", name + (schema.required ? " (required)" : ""));
      const label = element("label", "form-field");
      label.append(labelText, control);
      if (schema.max_bytes) label.append(element("small", "", `Up to ${schema.max_bytes} UTF-8 bytes`));
      inputs.append(label);
      return { name, schema, control };
    });
  }
  workflow.onchange = renderFields;
  renderFields();

  form.onsubmit = async (event) => {
    event.preventDefault();
    const feedback = $("submit-feedback");
    const button = $("submit-button");
    feedback.textContent = "";
    const entries = [];
    for (const { name, schema, control } of fields) {
      const value = control.value;
      if (!value && !schema.required) continue;
      try {
        entries.push(`${JSON.stringify(name)}:${inputJSON(schema, value)}`);
      } catch (error) {
        feedback.textContent = `INPUT_INVALID at inputs.${name}: ${error.message}`;
        control.focus();
        return;
      }
    }
    // Keep integer values exact, including values larger than Number can hold.
    const requestBody = JSON.stringify({ workflow: workflow.value, project: project.value, key: idempotency.value });
    const body = `${requestBody.slice(0, -1)},"inputs":{${entries.join(",")}}}`;
    button.disabled = true;
    try {
      const task = await request("./tasks", post(body));
      feedback.textContent = task.deduplicated ? `Existing task ${task.id}.` : `Submitted ${task.id}.`;
      idempotency.value = randomKey();
      if (currentSnapshot.tasks.some((item) => item.id === task.id)) selectTask(task.id);
      else submittedTaskId = task.id;
    } catch (error) {
      const problem = error.payload;
      feedback.textContent = problem
        ? [problem.code, problem.path && `at ${problem.path}`, problem.message && `— ${problem.message}`].filter(Boolean).join(" ")
        : "Could not reach the desktop backend.";
      const field = fields.find(({ name }) => `inputs.${name}` === problem?.path);
      if (field) field.control.focus();
    } finally {
      button.disabled = false;
    }
  };
}

function inputJSON(schema, value) {
  switch (schema.type) {
    case "string":
      if (new TextEncoder().encode(value).byteLength > schema.max_bytes) {
        throw new Error(`Use at most ${schema.max_bytes} UTF-8 bytes.`);
      }
      return JSON.stringify(value);
    case "boolean":
      return value === "true" ? "true" : "false";
    case "integer": {
      if (!/^-?\d+$/.test(value) || value.length > 20) throw new Error("Enter a signed 64-bit integer.");
      const n = BigInt(value);
      if (n < -9223372036854775808n || n > 9223372036854775807n) {
        throw new Error("Enter a signed 64-bit integer.");
      }
      return n.toString();
    }
    default:
      throw new Error("Unsupported workflow field.");
  }
}

function connectionStatus(message) {
  const status = $("load-status");
  status.textContent = message;
  status.hidden = !message;
}

async function watchFeed() {
  let after = 0;
  let refresh = true;
  while (true) {
    try {
      if (refresh) {
        renderSnapshot(await request("./snapshot.json"));
        refresh = false;
        connectionStatus("");
      }
      const page = await request(`./api/feed?after=${after}`);
      connectionStatus("");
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
      connectionStatus(error instanceof RequestError ? error.message : "Could not reach the desktop backend.");
      await new Promise((resolve) => setTimeout(resolve, 1000));
    }
  }
}

watchFeed();
