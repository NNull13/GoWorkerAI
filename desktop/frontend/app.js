"use strict";

const $ = (id) => document.getElementById(id);
const cancellableStatuses = new Set(["queued", "running", "awaiting_approval", "ready", "paused_quota"]);
const statusTones = {
  queued: "blue",
  running: "blue",
  cancelling: "amber",
  awaiting_approval: "amber",
  paused_quota: "amber",
  ready: "blue",
  succeeded: "green",
  approved: "green",
  failed: "red",
  rejected: "red",
  expired: "red",
  interrupted: "red",
  pending: "amber",
  superseded: "neutral",
  changes_requested: "amber",
};

let currentSnapshot = null;
let currentUsage = null;
let currentTeam = null;
let activeTab = "work";
let usageByTask = {};
let filterProject = "";
let filterStatus = "";
let activeApproval = null;
let changesFormOpen = false;
let pendingRecoveryConfirm = null;
let pendingForceConfirm = false;
let selectedTaskId = null;
let submittedTaskId = null;
let shownTaskId = null;
let shownApprovalKey = null;
let shownFailureKey = "";
let catalogKey = "";
let queueKey = "";
let recoveryKey = "";
let usageLoadedAt = 0;
const taskEvents = new Map();
const transcriptKinds = new Set([
  "agent_message", "agent_tool_call", "agent_tool_result", "agent_file_change", "agent_usage", "agent_error",
]);
const stateKinds = new Set([
  "queued", "running", "cancelling", "awaiting_approval", "ready", "succeeded", "failed",
  "cancelled", "interrupted", "step_completed", "approval_approved", "approval_rejected",
  "approval_expired", "approval_cancelled", "approval_superseded", "approval_changes_requested", "config_published", "hub_paused", "hub_resumed",
]);

function element(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = content;
  return node;
}

function label(status) {
  if (has(`status.${status}`)) return t(`status.${status}`);
  if (has(`events.${status}`)) return t(`events.${status}`);
  return status.replaceAll("_", " ");
}

function badge(status) {
  const node = element("span", `badge tone-${statusTones[status] ?? "neutral"}`);
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  node.append(dot, label(status));
  return node;
}

function timestamp(value, format = formatDate) {
  const node = element("time", "numeric", format(value));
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

// The daemon's message is a technical detail in English; known codes are shown in the selected language.
function formatAPIError(payload, status) {
  if (payload?.code === "DAEMON_UNAVAILABLE") {
    const detail = (payload.message ?? "").replace(/^cannot reach the daemon\.?\s*/, "");
    return [t("errors.DAEMON_UNAVAILABLE"), detail].filter(Boolean).join(" ");
  }
  if (payload?.code && has(`errors.${payload.code}`)) return `${t(`errors.${payload.code}`)} (${payload.code})`;
  if (payload?.message) return payload.message;
  return t("errors.action_failed", { status });
}

// errorText formats at display time so a language switch applies to errors already stored.
function errorText(error, fallbackKey = "errors.backend_unreachable") {
  return error instanceof RequestError ? formatAPIError(error.payload, error.status) : t(fallbackKey);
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

function renderHub(snapshot, active, queued, approvals) {
  const state = $("hub-state");
  state.className = snapshot.hub.paused ? "tone-amber" : "tone-green";
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  state.replaceChildren(dot, snapshot.hub.paused ? t("hub.paused") : t("hub.unpaused"));
  const resume = $("resume-button");
  resume.hidden = !snapshot.hub.paused;
  resume.onclick = () => sendAction("./resume", undefined, t("hub.resumed"));

  const revision = $("hub-revision");
  revision.replaceChildren(snapshot.hub.revision
    ? element("code", "", snapshot.hub.revision.slice(0, 12)) : t("hub.no_config"));
  revision.title = snapshot.hub.revision ?? "";

  $("worker-slot").textContent = t("worker.occupied", { used: snapshot.hub.active_task ? 1 : 0 });
  $("worker-note").textContent = active ? `${active.id} · ${label(active.status)}` : snapshot.hub.active_task ?? t("worker.idle");
  $("queue-count").textContent = t("queue.waiting", { count: formatNumber(snapshot.hub.queued) });
  $("queue-note").textContent = queued.length ? t("queue.next", { id: queued[0].id }) : t("queue.empty_note");
  $("approval-count").textContent = tn("approvals.requests", { count: approvals.length });
  $("approval-note").textContent = approvals.length ? `${approvals[0].id} · ${approvals[0].task_id}` : t("approvals.no_decisions");
  $("snapshot-time").replaceChildren(t("overview.snapshot"), timestamp(snapshot.at), " UTC");
}

function formatDecimal(value, digits) {
  return new Intl.NumberFormat(languages[language], {
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(value);
}

function renderUsageStrip(report) {
  const strip = $("usage-strip");
  const list = $("usage-daily-list");
  const empty = $("usage-daily-empty");
  if (!report) {
    strip.hidden = true;
    return;
  }
  strip.hidden = false;
  const rows = GoWorkerLogic.dailyTotals(report.totals, 7);
  empty.hidden = rows.length > 0;
  list.replaceChildren();
  for (const row of rows) {
    const item = element("li", "usage-daily-item");
    const tokens = GoWorkerLogic.formatTokenPair(row, formatNumber);
    const cost = GoWorkerLogic.formatCost(row.cost_micro_usd, formatDecimal);
    item.append(
      element("span", "usage-day mono", row.day),
      element("span", "usage-attempts", tn("usage.attempts", { count: row.attempts })),
      element("span", "usage-tokens numeric", `${t("usage.tokens_pair")} ${tokens}`),
      element("span", "usage-cost numeric", `${t("usage.cost")} ${cost}`),
    );
    list.append(item);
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

function renderRecoveryBanner(snapshot) {
  const banner = $("recovery-banner");
  const interrupted = snapshot.tasks.filter((item) => item.status === "interrupted");
  const show = Boolean(snapshot.hub.paused && interrupted.length > 0);
  banner.hidden = !show;
  if (!show) {
    pendingRecoveryConfirm = null;
    pendingForceConfirm = false;
    recoveryKey = "";
    return;
  }
  const key = JSON.stringify([
    interrupted.map((item) => item.id),
    pendingRecoveryConfirm,
    pendingForceConfirm,
    language,
  ]);
  if (key === recoveryKey) return;
  recoveryKey = key;

  $("recovery-resume-button").onclick = () => sendAction("./resume", undefined, t("hub.resumed"));
  $("recovery-force-button").onclick = () => {
    pendingForceConfirm = true;
    renderRecoveryBanner(snapshot);
  };

  const forceBox = $("recovery-confirm-force");
  forceBox.hidden = !pendingForceConfirm;
  forceBox.replaceChildren();
  if (pendingForceConfirm) {
    const confirmForce = element("button", "action-button action-danger", t("recovery.confirm"));
    confirmForce.type = "button";
    confirmForce.onclick = async () => {
      pendingForceConfirm = false;
      await sendAction("./resume?force=true", undefined, t("recovery.forced"));
      renderRecoveryBanner(snapshot);
    };
    const cancelForce = element("button", "action-button", t("recovery.cancel"));
    cancelForce.type = "button";
    cancelForce.onclick = () => {
      pendingForceConfirm = false;
      renderRecoveryBanner(snapshot);
    };
    forceBox.append(element("span", "", t("recovery.confirm_force")), confirmForce, cancelForce);
  }

  const list = $("recovery-list");
  list.replaceChildren();
  for (const item of interrupted) {
    const row = element("li", "recovery-item");
    const info = element("div", "recovery-item-info");
    info.append(element("code", "", item.id), element("span", "", taskTitle(item)));
    if (item.reason) info.append(element("span", "recovery-reason", item.reason));
    const actions = element("div", "recovery-item-actions");
    const discardBtn = element("button", "action-button action-danger", t("recovery.discard"));
    discardBtn.type = "button";
    discardBtn.onclick = () => {
      pendingRecoveryConfirm = { id: item.id, action: "discard" };
      renderRecoveryBanner(snapshot);
    };
    const keepBtn = element("button", "action-button", t("recovery.keep"));
    keepBtn.type = "button";
    keepBtn.onclick = () => {
      pendingRecoveryConfirm = { id: item.id, action: "keep" };
      renderRecoveryBanner(snapshot);
    };
    const retryBtn = element("button", "action-button action-primary", t("recovery.retry"));
    retryBtn.type = "button";
    retryBtn.onclick = () => sendAction(
      `./tasks/${encodeURIComponent(item.id)}/recovery/retry`,
      undefined,
      t("recovery.done_retry", { id: item.id })
    );
    actions.append(discardBtn, keepBtn, retryBtn);
    row.append(info, actions);

    if (pendingRecoveryConfirm?.id === item.id) {
      const action = pendingRecoveryConfirm.action;
      const confirmBar = element("div", "recovery-confirm");
      const msgKey = action === "discard" ? "recovery.confirm_discard" : "recovery.confirm_keep";
      const okBtn = element("button", "action-button action-danger", t("recovery.confirm"));
      okBtn.type = "button";
      okBtn.onclick = async () => {
        pendingRecoveryConfirm = null;
        await sendAction(
          `./tasks/${encodeURIComponent(item.id)}/recovery/${action}`,
          undefined,
          t(`recovery.done_${action}`, { id: item.id })
        );
        renderRecoveryBanner(snapshot);
      };
      const cancelBtn = element("button", "action-button", t("recovery.cancel"));
      cancelBtn.type = "button";
      cancelBtn.onclick = () => {
        pendingRecoveryConfirm = null;
        renderRecoveryBanner(snapshot);
      };
      confirmBar.append(element("span", "", t(msgKey, { id: item.id })), okBtn, cancelBtn);
      row.append(confirmBar);
    }
    list.append(row);
  }
}

function renderApproval(approval) {
  activeApproval = approval ?? null;
  const key = approval ? `${approval.id}/${approval.hash}/${approval.revisions ?? 0}/${approval.max_revisions ?? 0}` : "";
  if (key === shownApprovalKey) return;
  shownApprovalKey = key;
  changesFormOpen = false;
  const detail = $("approval-detail");
  const status = $("approval-status");
  detail.replaceChildren();
  status.replaceChildren();
  if (!approval) {
    detail.append(element("p", "empty", t("approvals.none")));
    return;
  }

  status.append(badge(approval.state));
  const subject = approval.subject ?? {};
  const header = element("div", "approval-card");
  const fields = element("dl", "approval-fields");
  const expiry = element("span");
  expiry.append(timestamp(approval.expires), " UTC");
  appendField(fields, t("approvals.expires"), expiry);
  appendField(fields, t("approvals.step"), String(approval.step), "mono");
  if (approval.max_revisions > 0) {
    appendField(
      fields,
      t("approvals.request_changes"),
      t("approvals.revisions_used", { used: formatNumber(approval.revisions ?? 0), max: formatNumber(approval.max_revisions) }),
    );
  }

  const subjectDetails = element("details", "subject-details");
  subjectDetails.open = true;
  const subjectFields = element("dl", "subject-fields");
  appendField(subjectFields, t("approvals.hash"), approval.hash, "mono");
  appendField(subjectFields, t("approvals.policy"), subject.policy_revision, "mono");
  appendField(subjectFields, t("approvals.snapshot"), subject.snapshot, "mono");
  appendField(subjectFields, t("approvals.attempt"), approval.attempt_id, "mono");
  subjectDetails.append(element("summary", "", t("approvals.subject")), subjectFields);
  header.append(element("code", "approval-id", approval.id), fields, subjectDetails);

  if (approval.state === "pending") {
    const controls = element("div", "approval-controls");
    const reasonLabel = element("label", "reason-label", t("approvals.reason_label"));
    reasonLabel.htmlFor = "approval-reason";
    const reasonInput = element("textarea", "reason-input");
    reasonInput.id = "approval-reason";
    reasonInput.rows = 2;
    reasonInput.placeholder = t("approvals.reason_placeholder");

    const actions = element("div", "approval-actions");
    const approveButton = element("button", "action-button action-primary", t("approvals.approve"));
    approveButton.type = "button";
    approveButton.addEventListener("click", () => {
      sendAction(
        `./approvals/${encodeURIComponent(approval.id)}`,
        { approve: true, hash: approval.hash, reason: reasonInput.value.trim() },
        t("approvals.approved", { id: approval.id })
      );
    });

    const rejectButton = element("button", "action-button action-danger", t("approvals.reject"));
    rejectButton.type = "button";
    rejectButton.addEventListener("click", () => {
      const reason = reasonInput.value.trim();
      if (!reason) {
        setFeedback(`${t("errors.REASON_REQUIRED")} (REASON_REQUIRED)`, "red");
        reasonInput.focus();
        return;
      }
      sendAction(
        `./approvals/${encodeURIComponent(approval.id)}`,
        { approve: false, hash: approval.hash, reason },
        t("approvals.rejected", { id: approval.id })
      );
    });
    actions.append(approveButton, rejectButton);

    const allowChanges = GoWorkerLogic.canRequestChanges(approval);
    let changesForm = null;
    if (allowChanges) {
      const changesButton = element("button", "action-button", t("approvals.request_changes"));
      changesButton.type = "button";
      changesButton.id = "request-changes-toggle";

      changesForm = element("div", "changes-form");
      changesForm.id = "request-changes-form";
      changesForm.hidden = true;
      const fbLabel = element("label", "reason-label", t("approvals.changes_label"));
      fbLabel.htmlFor = "approval-changes-feedback";
      const fbInput = element("textarea", "reason-input");
      fbInput.id = "approval-changes-feedback";
      fbInput.rows = 3;
      fbInput.placeholder = t("approvals.changes_placeholder");
      const fbHint = element("p", "changes-hint", t("approvals.changes_hint"));
      const fbActions = element("div", "approval-actions");
      const sendBtn = element("button", "action-button action-primary", t("approvals.changes_send"));
      sendBtn.type = "button";
      const cancelBtn = element("button", "action-button", t("approvals.changes_cancel"));
      cancelBtn.type = "button";

      const closeChanges = () => {
        changesFormOpen = false;
        changesForm.hidden = true;
      };
      const sendChanges = async () => {
        const feedback = fbInput.value.trim();
        if (!feedback || feedback.length > 8192) {
          setFeedback(`${t("errors.FEEDBACK_REQUIRED")} (FEEDBACK_REQUIRED)`, "red");
          fbInput.focus();
          return;
        }
        await sendAction(
          `./approvals/${encodeURIComponent(approval.id)}/request-changes`,
          { hash: approval.hash, feedback },
          t("approvals.changes_sent", { id: approval.id })
        );
        closeChanges();
      };
      changesButton.addEventListener("click", () => {
        changesFormOpen = !changesFormOpen;
        changesForm.hidden = !changesFormOpen;
        if (changesFormOpen) fbInput.focus();
      });
      sendBtn.addEventListener("click", sendChanges);
      cancelBtn.addEventListener("click", closeChanges);
      fbInput.addEventListener("keydown", (event) => {
        if (event.key === "Escape") {
          event.preventDefault();
          closeChanges();
        } else if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
          event.preventDefault();
          sendChanges();
        }
      });
      fbActions.append(sendBtn, cancelBtn);
      changesForm.append(fbLabel, fbInput, fbHint, fbActions);
      actions.append(changesButton);
    }

    controls.append(reasonLabel, reasonInput, actions);
    if (changesForm) controls.append(changesForm);
    header.append(controls);
  }

  detail.append(header);
  const review = element("div", "review-detail");
  detail.append(review);
  loadApprovalReview(approval.id, review);
}

function showUsage(value) {
  if (!value || value.known === false) return t("usage.unavailable");
  return [
    ["usage.input", value.tokens_in], ["usage.output", value.tokens_out],
    ["usage.cached", value.cached], ["usage.reasoning", value.reasoning],
  ].filter(([, count]) => count !== undefined && count !== null)
    .map(([name, count]) => `${t(name)} ${formatNumber(count)}`).join(" · ") || t("usage.unavailable");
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
  nav.setAttribute("aria-label", t("review.changed_files"));
  nav.append(tree);
  review.append(nav, contents);
}

async function loadApprovalReview(id, review) {
  review.textContent = t("review.loading");
  try {
    const detail = await request(`./approvals/${encodeURIComponent(id)}`);
    review.replaceChildren();
    review.append(element("h4", "evidence-heading", t("review.diff")));
    if (detail.files?.length) renderDiff(review, detail.files);
    else review.append(element("p", "empty", detail.diff_unavailable ? t("review.diff_unavailable") : t("review.no_changes")));
    review.append(element("h4", "evidence-heading", t("review.checks")));
    for (const check of detail.checks ?? []) renderCheck(review, check);
    if (!detail.checks?.length) review.append(element("p", "empty", t("review.no_checks")));
    review.append(element("h4", "evidence-heading", t("review.summary")),
      element("pre", "review-output", detail.summary || t("review.no_summary")),
      element("p", "usage", showUsage(detail.usage)));

    for (const item of detail.approval.subject?.evidence ?? []) {
      const card = element("details", "evidence-card");
      const body = element("div", "evidence-body");
      const fields = element("dl", "evidence-files");
      appendField(fields, t("review.report"), item.report, "mono");
      appendField(fields, t("review.log"), item.log, "mono");
      appendField(fields, t("review.snapshot"), item.snapshot, "mono");
      if (item.output) body.append(element("pre", "", item.output));
      body.append(fields);
      card.append(element("summary", "", item.step), body);
      review.append(card);
    }
  } catch (error) {
    review.replaceChildren(element("p", "empty", errorText(error, "errors.review_failed")),
      retryButton(() => loadApprovalReview(id, review)));
  }
}

function retryButton(retry) {
  const button = element("button", "action-button", t("action.retry"));
  button.type = "button";
  button.onclick = retry;
  return button;
}

// Check status arrives as a stable code ("passed" or "failed").
function renderCheck(parent, check) {
  const failed = check.status === "failed";
  const status = failed ? t("check.failed") : check.status === "passed" ? t("check.passed") : check.status;
  parent.append(element("p", failed ? "task-reason" : "", `${check.step} · ${status}`));
  if (check.unavailable) parent.append(element("p", "empty", t("check.output_unavailable")));
  if (check.truncated) parent.append(element("p", "empty", t("check.output_truncated")));
  if (check.output) parent.append(element("pre", "review-output", check.output));
}

async function loadFailedStep(id, detail) {
  try {
    const check = await request(`./tasks/${encodeURIComponent(id)}/check`);
    if (check.status) renderCheck(detail, check);
  } catch (error) {
    detail.append(element("p", "empty", errorText(error, "errors.failed_step")));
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
  $("event-count").textContent = tn("events.count", { count: audit.childElementCount });
  if (follow) transcript.scrollTop = transcript.scrollHeight;
}

function appendTranscript(list, event) {
  const data = event.data ?? {};
  const row = element("li", "transcript-entry");
  const header = element("div", "event-header");
  const names = [t(`transcript.${event.kind.replace("agent_", "")}`), data.step_id, data.tool, data.call_id].filter(Boolean);
  header.append(element("strong", "", names.join(" · ")), timestamp(event.at, formatTime));
  row.append(header);
  const text = data.usage ? showUsage(data.usage) : data.path ? `${data.change ?? ""} ${data.path}` : data.text;
  if (text) row.append(element("pre", "", text));
  if (data.truncated) row.append(element("span", "empty", t("transcript.truncated")));
  list.append(row);
}

function appendAuditEvent(list, event) {
  const tone = statusTones[event.kind] ?? (event.kind === "step_completed" ? "green" : "neutral");
  const row = element("li", `event tone-${tone}`);
  const header = element("div", "event-header");
  const title = label(event.kind);
  const time = timestamp(event.at, formatTime);
  time.title = `${formatDate(event.at)} UTC`;
  time.setAttribute("aria-label", `${time.textContent} UTC`);
  header.append(element("strong", "", title), time);
  row.append(header);
  const subject = event.data?.step ?? event.data?.approval_id ?? event.data?.reason;
  if (subject) row.append(element("code", "event-subject", subject));
  if (event.data && Object.keys(event.data).length > 0) {
    const payload = element("details", "event-payload");
    payload.append(element("summary", "", t("events.index", { seq: event.seq, step: event.step })),
      element("pre", "", JSON.stringify(event.data, null, 2)));
    row.append(payload);
  } else {
    row.append(element("p", "event-index", t("events.index", { seq: event.seq, step: event.step })));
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
    t("task.cancel_requested", { id: task.id })
  );

  const meta = $("task-meta");
  meta.replaceChildren();
  appendField(meta, t("task.workflow"), task.workflow, "mono");
  appendField(meta, t("task.step_index"), String(task.step), "mono");
  const revision = element("code", "", task.revision.slice(0, 12));
  revision.title = task.revision;
  appendField(meta, t("task.config_revision"), revision);
  const reason = $("task-reason");
  reason.hidden = !task.reason;
  reason.textContent = task.reason ? t("task.reason", { reason: task.reason }) : "";
  const delivery = $("task-delivery");
  delivery.hidden = !task.delivery;
  if (task.delivery) {
    $("delivery-branch").textContent = task.delivery.branch;
    $("delivery-branch").title = task.delivery.commit;
    $("copy-checkout").onclick = () => sendAction(
      `./tasks/${encodeURIComponent(task.id)}/copy-checkout`, undefined, t("task.checkout_copied")
    );
    $("open-editor").onclick = () => sendAction(
      `./tasks/${encodeURIComponent(task.id)}/copy-checkout`, undefined, t("task.editor_copied")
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
    $("selection-announcement").textContent = t("task.selected", { id: task.id, title: taskTitle(task) });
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

function renderFilters(tasks) {
  const options = GoWorkerLogic.taskFilterOptions(tasks);
  const projectSelect = $("filter-project");
  const statusSelect = $("filter-status");
  projectSelect.replaceChildren(
    option("", t("filters.all_projects")),
    ...options.projects.map((p) => option(p, p)),
  );
  if (options.projects.includes(filterProject)) projectSelect.value = filterProject;
  else {
    filterProject = "";
    projectSelect.value = "";
  }
  statusSelect.replaceChildren(
    option("", t("filters.all_statuses")),
    ...options.statuses.map((s) => option(s, label(s))),
  );
  if (options.statuses.includes(filterStatus)) statusSelect.value = filterStatus;
  else {
    filterStatus = "";
    statusSelect.value = "";
  }
  projectSelect.onchange = () => {
    filterProject = projectSelect.value;
    queueKey = "";
    renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
  };
  statusSelect.onchange = () => {
    filterStatus = statusSelect.value;
    queueKey = "";
    renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
  };
}

function renderQueue(tasks, approvals) {
  renderFilters(tasks);
  const filtered = GoWorkerLogic.filterTasks(tasks, filterProject, filterStatus);
  $("queue-empty").hidden = tasks.length > 0;
  $("queue-filtered-empty").hidden = tasks.length === 0 || filtered.length > 0;
  $("task-count").textContent = tn("queue.count", { count: filtered.length });
  const key = JSON.stringify([filtered, approvals.map((item) => item.id), filterProject, filterStatus, usageByTask, language]);
  if (key !== queueKey) {
    queueKey = key;
    renderTaskList(filtered);
    const inbox = $("approval-inbox");
    $("inbox-empty").hidden = approvals.length > 0;
    inbox.replaceChildren();
    for (const approval of approvals) {
      const row = element("li");
      const button = element("button", "task-button");
      button.type = "button";
      button.dataset.task = approval.task_id;
      button.append(element("strong", "", `${approval.id} · ${approval.task_id}`),
        element("span", "inbox-expiry", t("inbox.expires")), timestamp(approval.expires), " UTC");
      button.onclick = () => selectTask(approval.task_id);
      row.append(button);
      inbox.append(row);
    }
  }
}

function renderSnapshot(snapshot) {
  currentSnapshot = snapshot;
  const { tasks, approvals } = snapshot;
  const active = tasks.find((task) => task.id === snapshot.hub.active_task);
  renderHub(snapshot, active, tasks.filter((task) => task.status === "queued"), approvals);
  renderRecoveryBanner(snapshot);
  renderSubmitForm(snapshot);
  renderQueue(tasks, approvals);
  loadUsage(false);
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
    const taskUsage = usageByTask[task.id];
    const tokenText = GoWorkerLogic.formatTokenPair(taskUsage, formatNumber);
    const costText = GoWorkerLogic.formatCost(taskUsage?.cost_micro_usd, formatDecimal);
    const usageRow = element("span", "queue-usage numeric", `${t("usage.task_label")}: ${tokenText} · ${costText}`);
    button.append(top, element("strong", "queue-task-title", taskTitle(task)),
      element("span", "queue-project", task.project), usageRow);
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
        control.append(option("", schema.required ? t("submit.choose") : t("submit.unset")),
          ...choices.map((value) => option(value)));
      } else if (schema.type === "integer") {
        control.inputMode = "numeric";
      } else {
        control.rows = 2;
      }
      control.required = schema.required;
      const labelText = element("span", "", schema.required ? t("submit.field_required", { name }) : name);
      const label = element("label", "form-field");
      label.append(labelText, control);
      if (schema.max_bytes) label.append(element("small", "", t("submit.max_bytes", { count: formatNumber(schema.max_bytes) })));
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
        feedback.textContent = `INPUT_INVALID ${t("submit.at", { path: `inputs.${name}` })}: ${error.message}`;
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
      feedback.textContent = task.deduplicated ? t("submit.deduplicated", { id: task.id }) : t("submit.submitted", { id: task.id });
      idempotency.value = randomKey();
      if (currentSnapshot.tasks.some((item) => item.id === task.id)) selectTask(task.id);
      else submittedTaskId = task.id;
    } catch (error) {
      const problem = error.payload;
      const detail = has(`errors.${problem?.code}`) ? t(`errors.${problem.code}`) : problem?.message;
      feedback.textContent = problem
        ? [problem.code, problem.path && t("submit.at", { path: problem.path }), detail && `— ${detail}`].filter(Boolean).join(" ")
        : t("errors.backend_unreachable");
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
        throw new Error(t("input.too_long", { count: formatNumber(schema.max_bytes) }));
      }
      return JSON.stringify(value);
    case "boolean":
      return value === "true" ? "true" : "false";
    case "integer": {
      if (!/^-?\d+$/.test(value) || value.length > 20) throw new Error(t("input.integer"));
      const n = BigInt(value);
      if (n < -9223372036854775808n || n > 9223372036854775807n) {
        throw new Error(t("input.integer"));
      }
      return n.toString();
    }
    default:
      throw new Error(t("input.unsupported"));
  }
}

let connectionError = null;

function connectionStatus(error) {
  connectionError = error;
  renderConnection();
}

function renderConnection() {
  const status = $("load-status");
  status.textContent = connectionError ? errorText(connectionError) : t("load.connecting");
  status.hidden = !connectionError && Boolean(currentSnapshot);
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

function renderTeam(data) {
  const wrap = $("team-table-wrap");
  const body = $("team-body");
  const empty = $("team-empty");
  const count = $("team-count");
  const errNode = $("team-error");
  errNode.hidden = true;
  errNode.textContent = "";
  const members = data?.members ?? [];
  count.textContent = tn("team.count", { count: members.length });
  empty.hidden = members.length > 0;
  wrap.hidden = members.length === 0;
  body.replaceChildren();
  for (const m of members) {
    const row = element("tr");
    const nameCell = element("td", "mono");
    nameCell.textContent = m.name;
    if (m.description) nameCell.title = m.description;
    row.append(
      nameCell,
      element("td", "", m.role || "-"),
      element("td", "mono", m.adapter || "-"),
      element("td", "mono", m.model || "-"),
      element("td", "mono", m.access || "-"),
      element("td", "mono", m.tools?.length ? m.tools.join(", ") : "-"),
      element("td", "mono", m.mcp?.length ? m.mcp.join(", ") : "-"),
      element("td", "mono", m.skills?.length ? m.skills.join(", ") : "-"),
      element("td", "mono numeric", m.tokens_7d || "-"),
    );
    body.append(row);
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

function setTab(next) {
  activeTab = next === "team" ? "team" : "work";
  const isTeam = activeTab === "team";
  $("tab-work").setAttribute("aria-selected", String(!isTeam));
  $("tab-team").setAttribute("aria-selected", String(isTeam));
  $("panel-work").hidden = isTeam;
  $("panel-team").hidden = !isTeam;
  if (isTeam) loadTeam();
}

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
