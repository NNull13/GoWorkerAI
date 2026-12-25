"use strict";

const decisionModes = {
  approve: { required: false, confirm: "decision.confirm_approve", label: "decision.label_approve", prompt: "decision.prompt_approve", tone: "action-primary" },
  changes: { required: true, confirm: "decision.confirm_changes", label: "decision.label_changes", prompt: "decision.prompt_changes", tone: "action-primary" },
  reject: { required: true, confirm: "decision.confirm_reject", label: "decision.label_reject", prompt: "decision.prompt_reject", tone: "action-danger" },
};
const maxFeedbackLength = 8192;
let decisionMode = null;
// The next approval opens by itself, so a key that was meant for the last one waits a moment.
const settleMs = 600;
let decisionsFrom = 0;

function renderApproval(approval) {
  const previous = activeApproval;
  activeApproval = approval ?? null;
  const key = approval ? `${approval.id}/${approval.hash}/${approval.state}/${approval.revisions ?? 0}/${approval.max_revisions ?? 0}` : "";
  if (key === shownApprovalKey) return;
  shownApprovalKey = key;
  // A change of language draws the panel again: the decision the person began and what they typed stay.
  const sameApproval = previous?.id === approval?.id && previous?.hash === approval?.hash && previous?.state === approval?.state;
  const draft = decisionMode && sameApproval ? { mode: decisionMode, text: $("decision-text")?.value ?? "" } : null;
  decisionMode = null;
  const detail = $("approval-detail");
  const panel = $("decision-panel");
  detail.replaceChildren();
  panel.replaceChildren();
  panel.hidden = true;
  $("decision-context").replaceChildren();
  $("decision-context").hidden = true;
  $("approval-subject").replaceChildren();
  $("task-diff-summary").textContent = "";
  $("approval-status").replaceChildren();
  $("approval-section").hidden = !approval;
  if (!approval) return;

  $("approval-status").append(badge(approval.state));
  const subject = approval.subject ?? {};
  const subjectDetails = element("details", "subject-details");
  const subjectFields = element("dl", "subject-fields");
  const expiry = element("span");
  expiry.append(timestamp(approval.expires_at));
  appendField(subjectFields, t("approvals.id"), approval.id, "mono");
  appendField(subjectFields, t("approvals.expires"), expiry);
  appendField(subjectFields, t("approvals.hash"), approval.hash, "mono");
  appendField(subjectFields, t("approvals.policy"), subject.policy_revision, "mono");
  appendField(subjectFields, t("approvals.snapshot"), subject.snapshot, "mono");
  appendField(subjectFields, t("approvals.attempt"), approval.attempt_id, "mono");
  subjectDetails.append(element("summary", "", t("approvals.subject")), subjectFields);
  $("approval-subject").append(subjectDetails);

  if (approval.state === "pending") {
    panel.hidden = false;
    buildDecisionPanel(panel, approval);
    if (draft) {
      openDecisionMode(draft.mode, false);
      $("decision-text").value = draft.text;
    }
  }
  const review = element("div", "review-detail");
  detail.append(review);
  void loadApprovalReview(approval.id, review);
}

// The decision panel sits at the top of the task and stays in view: whether the checks passed
// and the three decisions the pilot can take. What the reviewer and the gate said follows it.
function buildDecisionPanel(panel, approval) {
  const head = element("div", "decision-head");
  const title = element("h3", "decision-title", t("decision.title"));
  title.id = "decision-title";
  head.append(title);
  const checks = element("span", "decision-checks", t("decision.checks_loading"));
  checks.id = "decision-checks";
  head.append(checks);
  const meta = element("span", "decision-meta");
  meta.append(t("approvals.expires"), " ", timestamp(approval.expires_at));
  if (approval.max_revisions > 0) {
    meta.append(" · ", t("approvals.revisions_used", { used: formatNumber(approval.revisions ?? 0), max: formatNumber(approval.max_revisions) }));
  }
  head.append(meta);

  const actions = element("div", "decision-actions");
  const make = (mode, labelKey, className, hotkey) => {
    const button = element("button", `action-button ${className}`);
    button.type = "button";
    button.dataset.mode = mode;
    button.append(t(labelKey), " ", element("kbd", "", hotkey));
    button.setAttribute("aria-keyshortcuts", hotkey.toLowerCase());
    button.onclick = () => openDecisionMode(mode);
    actions.append(button);
  };
  make("approve", "approvals.approve", "action-primary", "A");
  if (GoWorkerLogic.canRequestChanges(approval)) make("changes", "approvals.request_changes", "", "C");
  make("reject", "approvals.reject", "action-danger", "R");

  const form = element("div", "decision-form");
  form.id = "decision-form";
  form.hidden = true;
  const prompt = element("p", "decision-prompt");
  prompt.id = "decision-prompt";
  const label = element("label", "reason-label");
  label.htmlFor = "decision-text";
  label.id = "decision-label";
  const text = element("textarea", "reason-input");
  text.id = "decision-text";
  text.rows = 2;
  text.setAttribute("aria-describedby", "decision-error");
  const error = element("p", "field-error", "");
  error.id = "decision-error";
  error.setAttribute("role", "alert");
  error.hidden = true;
  const row = element("div", "approval-actions");
  const confirm = element("button", "action-button");
  confirm.type = "button";
  confirm.id = "decision-confirm";
  const cancel = element("button", "action-button", t("decision.cancel"));
  cancel.type = "button";
  row.append(confirm, cancel);
  form.append(prompt, label, text, error, row);

  confirm.onclick = () => submitDecision(approval);
  cancel.onclick = () => closeDecisionMode();
  text.addEventListener("input", () => clearDecisionError());
  // The whole form answers, because approving leaves the focus on its button and not on the text.
  form.addEventListener("keydown", (event) => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      closeDecisionMode();
    } else if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      void submitDecision(approval);
    }
  });
  head.append(actions);
  panel.append(head, form);
  const context = $("decision-context");
  if (approval.verdict) {
    // The reviewer's verdict leads, so a request for changes is visible without opening the logs.
    const review = element("div", "decision-review");
    review.append(element("p", `decision-verdict tone-${approval.verdict === "approve" ? "green" : "amber"}`, GoWorkerLogic.autonomyText(GoWorkerLogic.verdictFact(approval.verdict), t)));
    if (approval.findings) review.append(element("p", "decision-findings-label", t("decision.findings")), element("pre", "review-output", approval.findings));
    context.append(review);
  }
  const risk = approval.risk;
  if (risk?.reasons?.length) {
    // The gate's reasons say why a person decides instead of the hub.
    const why = element("div", "decision-review");
    why.append(element("p", "decision-findings-label", t("decision.risk_reasons")));
    const list = element("ul", "decision-risk");
    for (const entry of GoWorkerLogic.riskEntries(risk)) list.append(element("li", "", GoWorkerLogic.autonomyText(entry, t)));
    why.append(list);
    if (risk.blocked) why.append(element("p", "decision-verdict tone-red", t("decision.risk_blocked")));
    context.append(why);
  }
  const acceptance = currentSnapshot?.tasks.find((task) => task.id === approval.task_id)?.acceptance;
  if (acceptance) {
    // What the person asked for is next to the buttons that accept the work.
    const criteria = element("div", "decision-review");
    criteria.append(element("p", "decision-findings-label", t("acceptance.title")), acceptanceList(acceptance));
    context.append(criteria);
  }
  context.hidden = !context.hasChildNodes();
}

function showDecisionError(message) {
  const error = $("decision-error");
  const text = $("decision-text");
  if (!error || !text) return;
  error.textContent = message;
  error.hidden = false;
  text.setAttribute("aria-invalid", "true");
}

function clearDecisionError() {
  const error = $("decision-error");
  if (error) {
    error.hidden = true;
    error.textContent = "";
  }
  $("decision-text")?.removeAttribute("aria-invalid");
}

function closeDecisionMode() {
  decisionMode = null;
  const form = $("decision-form");
  if (!form) return;
  form.hidden = true;
  clearDecisionError();
  for (const button of document.querySelectorAll("#decision-panel .decision-actions button")) button.setAttribute("aria-pressed", "false");
}

// openDecisionMode is the one entry for the buttons and the a / c / r shortcuts. Every decision,
// approving included, asks for a second click, and reject and request changes need a written reason.
function openDecisionMode(mode, focus = true) {
  const config = decisionModes[mode];
  const form = $("decision-form");
  if (!config || !form || activeApproval?.state !== "pending" || Date.now() < decisionsFrom) return;
  if (mode === "changes" && !GoWorkerLogic.canRequestChanges(activeApproval)) return;
  decisionMode = mode;
  clearDecisionError();
  form.hidden = false;
  $("decision-prompt").textContent = t(config.prompt);
  $("decision-label").textContent = t(config.label);
  const confirm = $("decision-confirm");
  confirm.className = `action-button ${config.tone}`;
  confirm.textContent = t(config.confirm);
  for (const button of document.querySelectorAll("#decision-panel .decision-actions button")) {
    button.setAttribute("aria-pressed", String(button.dataset.mode === mode));
  }
  if (!focus) return;
  if (config.required) $("decision-text").focus();
  else confirm.focus();
}

function approvalTitle(approval) {
  const task = currentSnapshot?.tasks.find((item) => item.id === approval.task_id);
  return task ? GoWorkerLogic.taskTitle(task) : approval.id;
}

async function submitDecision(approval) {
  const config = decisionModes[decisionMode];
  const text = $("decision-text");
  const confirm = $("decision-confirm");
  // The keyboard shortcut reaches here while the button is disabled, so it must not send a second decision.
  if (!config || !text || !confirm || confirm.disabled) return;
  const value = text.value.trim();
  if ((config.required || (decisionMode === "approve" && approval.risk?.blocked)) && !value) {
    showDecisionError(decisionMode === "changes" ? t("errors.FEEDBACK_REQUIRED") : t("errors.REASON_REQUIRED"));
    text.focus();
    return;
  }
  if (decisionMode === "changes" && value.length > maxFeedbackLength) {
    showDecisionError(t("errors.FEEDBACK_REQUIRED"));
    text.focus();
    return;
  }
  const base = `./approvals/${encodeURIComponent(approval.id)}`;
  const [url, body, done] = {
    approve: [base, { approve: true, hash: approval.hash, reason: value }, t("approvals.approved", { id: approvalTitle(approval) })],
    reject: [base, { approve: false, hash: approval.hash, reason: value }, t("approvals.rejected", { id: approvalTitle(approval) })],
    changes: [`${base}/request-changes`, { hash: approval.hash, feedback: value }, t("approvals.changes_sent", { id: approvalTitle(approval) })],
  }[decisionMode];
  confirm.disabled = true;
  try {
    await request(url, post(JSON.stringify(body)));
    // Someone who has gone to another task or tab while it was sent stays where they are.
    const next = activeTab === "work" && selectedTaskId === approval.task_id ? jumpToNextApproval(approval) : null;
    setFeedback([done, next && t("approvals.next", { task: taskTitle(next) })].filter(Boolean).join(" "), "green");
  } catch (error) {
    showDecisionError(errorText(error));
  } finally {
    confirm.disabled = false;
  }
}

// After a decision the pilot lands on the approval that has waited longest, which it returns.
function jumpToNextApproval(decided) {
  const next = GoWorkerLogic.pendingApprovals({
    tasks: currentSnapshot?.tasks, approvals: currentSnapshot?.approvals, eventsByTask: taskEvents, nowMs: Date.now(),
  }).find((row) => row.approval.id !== decided.id);
  if (!next) return null;
  selectTask(next.task.id, false);
  decisionsFrom = Date.now() + settleMs;
  return next.task;
}

function setDecisionChecks(checks) {
  const node = $("decision-checks");
  if (!node) return;
  const failed = checks.some((check) => check.status === "failed");
  node.className = `decision-checks tone-${failed ? "red" : checks.length ? "green" : "neutral"}`;
  node.textContent = failed ? t("decision.checks_failed") : checks.length ? t("decision.checks_passed") : t("decision.checks_none");
}

function diffLineText(line) {
  if (line.kind === "binary") return t("review.binary");
  return line.change ? `${line.text} · ${t(`review.${line.change}`, { from: line.from })}` : line.text;
}

function renderDiff(review, files) {
  const parsed = GoWorkerLogic.parseDiff(files.map((file) => file.patch).join("\n"));
  const summary = tn("review.files", { count: parsed.files, added: parsed.added, removed: parsed.removed });
  review.append(element("p", "diff-summary", summary));
  $("task-diff-summary").textContent = summary;
  const pre = element("pre", "diff");
  for (const line of parsed.lines) pre.append(element("span", `diff-line diff-${line.kind}`, diffLineText(line) + "\n"));
  review.append(pre);
}

// renderWork shows what a task did: the words of whoever did it, then the change, open unless it is long.
function renderWork(parent, work) {
  const words = [element("h4", "evidence-heading", t("review.summary")), ...answerNodes(work.summary || t("review.no_summary"))];
  if (!work.files?.length && !work.diff_unavailable) {
    parent.append(...words, element("p", "empty", t("review.no_changes")));
    return;
  }
  const changes = element("details");
  changes.open = (work.files ?? []).reduce((n, file) => n + file.patch.split("\n").length, 0) < 400;
  changes.append(element("summary", "", t("review.changes")));
  if (work.files?.length) renderDiff(changes, work.files);
  else changes.append(element("p", "empty", t("review.diff_unavailable")));
  parent.append(...words, changes);
}

// A task that ended shows its work, so that nobody has to deliver a change without seeing it.
// While an approval is open, its review shows the same.
function renderTaskWork(task, approval) {
  const ended = !approval && ["succeeded", "failed", "rejected", "cancelled"].includes(task.status);
  const key = ended ? `${task.id}/${task.status}` : "";
  if (key === shownWorkKey) return;
  shownWorkKey = key;
  $("work-section").hidden = true;
  $("task-work").replaceChildren();
  if (ended) void loadTaskWork(task, key);
}

async function loadTaskWork(task, key) {
  const section = $("work-section");
  const detail = $("task-work");
  try {
    const work = await request(`./tasks/${encodeURIComponent(task.id)}/work`);
    if (shownWorkKey !== key) return;
    // The words of a task that failed say what it meant to do, not what it did.
    if (task.status === "failed" && !work.files?.length) return;
    // Without a branch, a missing change means that the task only had something to say.
    if (!task.delivery) work.diff_unavailable = false;
    if (!work.files?.length && !work.summary && !task.delivery) return;
    detail.replaceChildren();
    renderWork(detail, work);
  } catch (error) {
    if (shownWorkKey !== key) return;
    detail.replaceChildren(element("p", "empty", errorText(error, "errors.work_failed")), retryButton(() => loadTaskWork(task, key)));
  }
  section.hidden = false;
}

async function loadApprovalReview(id, review) {
  review.textContent = t("review.loading");
  try {
    const detail = await request(`./approvals/${encodeURIComponent(id)}`);
    if (!review.isConnected || activeApproval?.id !== id) return;
    review.replaceChildren();
    setDecisionChecks(detail.checks ?? []);
    const checks = element("details");
    checks.append(element("summary", "", t("review.output")));
    for (const check of detail.checks ?? []) renderCheck(checks, check);
    renderWork(review, detail);
    // Without checks, the decision box already says so.
    if (detail.checks?.length) review.append(checks);
    // What the agent handed over is what the person decides on, so it stands with the decision.
    if (detail.approval.state === "pending") showDecided(review);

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
    if (activeApproval?.id === id && $("decision-checks")) $("decision-checks").textContent = "";
    review.replaceChildren(element("p", "empty", errorText(error, "errors.review_failed")),
      retryButton(() => loadApprovalReview(id, review)));
  }
}

// showDecided puts what the person decides on next to the buttons: the values, or the size of the change.
function showDecided(review) {
  const values = review.querySelector(".answer-values");
  const size = review.querySelector(".diff-summary");
  const context = $("decision-context");
  const shown = [];
  if (values) {
    values.classList.add("decision-values");
    shown.push(values);
  }
  if (size) {
    const open = element("button", "text-button", `${size.textContent} ↓`);
    open.type = "button";
    open.onclick = () => {
      size.closest("details").open = true;
      size.scrollIntoView({ block: "center", behavior: calmMotion() ? "auto" : "smooth" });
    };
    shown.push(open);
  }
  context.prepend(...shown);
  context.hidden = !context.hasChildNodes();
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

// A failure shows the last lines of the failing check; the whole output stays behind "Show log".
// The log of an agent is a stream of events, so it starts closed.
async function loadFailedStep(id, detail, agent) {
  try {
    const check = await request(`./tasks/${encodeURIComponent(id)}/check`);
    if (!check.status) return;
    if (check.unavailable && !agent) detail.append(element("p", "empty", t("check.output_unavailable")));
    if (!check.output) return;
    const tail = agent ? { cut: true } : GoWorkerLogic.tailLines(check.output, 20);
    if (!agent) detail.append(element("p", "failure-lines", tn("failure.last_lines", { count: Math.min(tail.total, 20) })), element("pre", "review-output", tail.text));
    if (tail.cut || check.truncated) {
      const full = element("details", "failure-log");
      full.append(element("summary", "", t("failure.show_log")), element("pre", "review-output", check.output));
      detail.append(full);
    }
  } catch (error) {
    detail.append(element("p", "empty", errorText(error, "errors.failed_step")));
  }
}
