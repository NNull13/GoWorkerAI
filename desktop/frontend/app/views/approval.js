"use strict";

const decisionModes = {
  approve: { required: false, confirm: "decision.confirm_approve", label: "decision.label_approve", prompt: "decision.prompt_approve", tone: "action-primary" },
  changes: { required: true, confirm: "decision.confirm_changes", label: "decision.label_changes", prompt: "decision.prompt_changes", tone: "action-primary" },
  skip: { required: false, confirm: "action.skip", label: "decision.label_approve", prompt: "action.skip_prompt", tone: "action-primary" },
  done: { required: false, confirm: "action.happened", label: "decision.label_approve", prompt: "action.happened_prompt", tone: "action-primary" },
  reject: { required: true, confirm: "decision.confirm_reject", label: "decision.label_reject", prompt: "decision.prompt_reject", tone: "action-danger" },
};
const maxFeedbackLength = 8192;
let decisionMode = null;
// The corrections to the data of the action on screen, by the name of the field.
let actionEdits = {};
// The next approval opens by itself, so a key that was meant for the last one waits a moment.
const settleMs = 600;
let decisionsFrom = 0;

// The words of a decision that a person began and did not send stay with their approval, so reading
// another task or reloading does not lose them.
const decisionDraftsKey = "goworker.decisions";

function decisionKey({ id, hash }) {
  return `${id}/${hash}`;
}

function keepDecision(approval) {
  const text = $("decision-text")?.value ?? "";
  const words = decisionMode && text.trim() ? { mode: decisionMode, text } : undefined;
  const draft = Object.keys(actionEdits).length ? { ...words, edits: actionEdits } : words;
  storeDrafts(decisionDraftsKey, { ...storedDrafts(decisionDraftsKey), [decisionKey(approval)]: draft });
}

function renderApproval(approval) {
  const previous = activeApproval;
  activeApproval = approval ?? null;
  const key = approval ? `${approval.id}/${approval.hash}/${approval.state}/${approval.revisions ?? 0}/${approval.max_revisions ?? 0}` : "";
  if (key === shownApprovalKey) return;
  shownApprovalKey = key;
  // A change of language draws the panel again: the decision the person began and what they typed stay.
  const sameApproval = previous?.id === approval?.id && previous?.hash === approval?.hash && previous?.state === approval?.state;
  const draft = decisionMode && sameApproval ? { mode: decisionMode, text: $("decision-text")?.value ?? "" }
    : approval && storedDrafts(decisionDraftsKey)[decisionKey(approval)];
  if (!sameApproval) actionEdits = (approval && storedDrafts(decisionDraftsKey)[decisionKey(approval)]?.edits) || {};
  decisionMode = null;
  const detail = $("approval-detail");
  const panel = $("decision-panel");
  detail.replaceChildren();
  panel.replaceChildren();
  panel.hidden = true;
  $("decision-context").replaceChildren();
  $("decision-context").hidden = true;
  $("approval-subject").replaceChildren();
  $("approval-evidence").replaceChildren();
  $("task-diff-summary").textContent = "";
  $("approval-status").replaceChildren();
  for (const id of ["decision-signals", "signal-evidence"]) {
    $(id).replaceChildren();
    $(id).hidden = true;
  }
  $("approval-section").hidden = !approval;
  if (!approval) return;

  // The decision above already says that it waits.
  if (approval.state !== "pending") $("approval-status").append(badge(approval.state));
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
    if (draft?.mode) {
      $("decision-text").value = draft.text;
      openDecisionMode(draft.mode, false);
    }
  }
  const review = element("div", "review-detail");
  detail.append(review);
  void loadApprovalReview(approval.id, review);
}

// The decision panel sits at the top of the task and stays in view: whether the checks passed
// and the three decisions the pilot can take. What the reviewer and the gate said follows it.
function buildDecisionPanel(panel, approval) {
  const task = currentSnapshot?.tasks.find((item) => item.id === approval.task_id);
  const canRequestChanges = GoWorkerLogic.canRequestChanges(approval);
  const head = element("div", "decision-head");
  const copy = element("div", "decision-head-copy");
  const { action } = approval;
  const title = element("h3", "decision-title", action ? actionName(action.name) : t("decision.title"));
  title.id = "decision-title";
  const meta = element("span", "decision-meta");
  meta.append(t("approvals.expires"), " ", timestamp(approval.expires_at));
  if (approval.max_revisions > 0) {
    meta.append(" · ", t("approvals.revisions_used", { used: formatNumber(approval.revisions ?? 0), max: formatNumber(approval.max_revisions) }));
  }
  copy.append(title, meta);
  head.append(copy);

  const actions = element("div", "decision-actions");
  const make = (mode, label, className, hotkey) => {
    const button = element("button", `action-button ${className}`);
    button.type = "button";
    button.dataset.mode = mode;
    button.append(label);
    if (hotkey) {
      button.append(" ", element("kbd", "", hotkey));
      button.setAttribute("aria-keyshortcuts", hotkey.toLowerCase());
    }
    button.onclick = () => openDecisionMode(mode);
    actions.append(button);
  };
  make("approve", action ? actionVerb(action) : t("approvals.approve"), "action-primary", "A");
  if (action?.why === "uncertain") make("done", t("action.happened"), "");
  if (action) make("skip", t("action.skip"), "");
  if (canRequestChanges) make("changes", t("approvals.request_changes"), "", "C");
  make("reject", t("approvals.reject"), "action-danger", "R");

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
  form.append(prompt, ...(action?.target?.protected ? [protectedField(action.target.protected)] : []), label, text, error, row);

  confirm.onclick = () => submitDecision(approval);
  cancel.onclick = () => closeDecisionMode();
  text.addEventListener("input", () => {
    clearDecisionError();
    keepDecision(approval);
  });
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
  panel.append(head);
  if (action) {
    panel.append(actionPanel(action, () => {
      clearDecisionError();
      keepDecision(approval);
    }));
  }
  if (approval.max_revisions > 0 && !canRequestChanges) {
    const canStartOver = task && GoWorkerLogic.canRetry({ ...task, status: "rejected" });
    const message = canStartOver ? t("approvals.revisions_retry", { retry: t("task.retry") }) : t("errors.REVISION_LIMIT");
    panel.append(element("p", "decision-why-person", message));
  }
  if (approval.risk?.blocked) panel.append(element("p", "decision-why-person", t("decision.risk_blocked")));
  panel.append(form);
  $("decision-signals").replaceChildren(checksSignal(null), reviewerSignal(approval), rulesSignal(approval));
  $("decision-signals").hidden = false;
  const context = $("decision-context");
  const acceptance = task?.acceptance;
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
  if (activeApproval) keepDecision(activeApproval);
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
  const { action } = activeApproval;
  if ((mode === "skip" && !action) || (mode === "done" && action?.why !== "uncertain")) return;
  decisionMode = mode;
  keepDecision(activeApproval);
  clearDecisionError();
  form.hidden = false;
  const acts = action && mode === "approve";
  $("decision-prompt").textContent = t(acts ? "action.prompt" : config.prompt);
  if (action?.target?.protected) document.querySelector("#decision-form .action-protected").hidden = !acts;
  $("decision-label").textContent = t(config.label);
  const confirm = $("decision-confirm");
  confirm.className = `action-button ${config.tone}`;
  confirm.textContent = acts ? actionVerb(action) : t(config.confirm);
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
  const { action } = approval;
  let act = {};
  if (action && decisionMode === "approve") {
    const missing = missingData(action), branch = action.target?.protected;
    const typed = branch ? $("action-protected").value.trim() : "";
    if (missing) return showDecisionError(t("action.missing", { name: missing }));
    if (branch && typed !== branch) return showDecisionError(t("action.protected", { branch }));
    act = { data: actionData(action), ...(branch && { confirm_protected: typed }) };
  }
  const base = `./approvals/${encodeURIComponent(approval.id)}`;
  const approved = (more) => [base, { approve: true, hash: approval.hash, reason: value, ...more }, t("approvals.approved", { id: approvalTitle(approval) })];
  const [url, body, done] = {
    approve: approved(act),
    skip: approved({ answer: "skip" }),
    done: approved({ answer: "done" }),
    reject: [base, { approve: false, hash: approval.hash, reason: value }, t("approvals.rejected", { id: approvalTitle(approval) })],
    changes: [`${base}/request-changes`, { hash: approval.hash, feedback: value }, t("approvals.changes_sent", { id: approvalTitle(approval) })],
  }[decisionMode];
  confirm.disabled = true;
  try {
    await request(url, post(JSON.stringify(body)));
    storeDrafts(decisionDraftsKey, { ...storedDrafts(decisionDraftsKey), [decisionKey(approval)]: undefined });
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
  document.querySelector('#decision-signals [data-signal="checks"]')?.replaceWith(checksSignal(checks));
}

function diffLineText(line) {
  if (line.kind === "binary") return t("review.binary");
  return line.change ? `${line.text} · ${t(`review.${line.change}`, { from: line.from })}` : line.text;
}

// renderWork shows what a task did: the change, file by file, and then the words of whoever did it.
// A task that sent work to other workflows may change nothing itself. It reports whether there is a
// change to speak of: without one, the section has nothing to say.
function renderWork(parent, work, task, summary = "task-diff-summary") {
  $(summary).textContent = "";
  if (work.files?.length) renderChanges(parent, work.files, summary);
  else if (work.diff_unavailable) parent.append(element("p", "empty", t("review.diff_unavailable")));
  else if (sentChanges(task)) parent.append(element("p", "empty", t("review.changes_in_sent")));
  renderWords(work.summary);
  return parent.hasChildNodes();
}

// A task that ended shows its work, so that nobody has to deliver a change without seeing it.
// While an approval is open, its review shows the same.
// sentChanges reports whether a task that this one sent has changes of its own to deliver.
function sentChanges(task) {
  return Boolean(task) && sentBatchesOf(task).some(({ branches, tasks }) => !branches && tasks.some(({ delivery }) => delivery));
}

function renderTaskWork(task, approval) {
  const ended = !approval && ["succeeded", "failed", "rejected", "cancelled"].includes(task.status);
  const key = ended ? `${task.id}/${task.status}` : "";
  if (key === shownWorkKey) return;
  shownWorkKey = key;
  $("work-section").hidden = true;
  $("words-section").hidden = true;
  $("task-work").replaceChildren();
  if (ended) void loadTaskWork(task, key);
}

async function loadTaskWork(task, key) {
  const section = $("work-section");
  const detail = $("task-work");
  try {
    const work = await request(`./tasks/${encodeURIComponent(task.id)}/work`);
    if (shownWorkKey !== key) return;
    detail.replaceChildren();
    section.hidden = true;
    // The words of a task that failed say what it meant to do, not what it did.
    if (task.status === "failed" && !work.files?.length) return;
    // Without a branch, a missing change means that the task only had something to say.
    if (!task.delivery) work.diff_unavailable = false;
    if (!work.files?.length && !work.summary && !task.delivery) return;
    section.hidden = !renderWork(detail, work, task, "work-diff-summary");
  } catch (error) {
    if (shownWorkKey !== key) return;
    detail.replaceChildren(element("p", "empty", errorText(error, "errors.work_failed")), retryButton(() => loadTaskWork(task, key)));
    section.hidden = false;
  }
}

async function loadApprovalReview(id, review) {
  const key = shownApprovalKey;
  review.textContent = t("review.loading");
  try {
    const detail = await request(`./approvals/${encodeURIComponent(id)}`);
    if (!review.isConnected || activeApproval?.id !== id || shownApprovalKey !== key) return;
    review.replaceChildren();
    rememberApprovalChanges(detail);
    setDecisionChecks(detail.checks ?? []);
    $("approval-section").hidden = !renderWork(review, detail, currentSnapshot.tasks.find(({ id: known }) => known === detail.approval.task_id));
    // What the agent handed over is what the person decides on, so it stands with the decision.
    if (detail.approval.state === "pending") showDecided();

    const evidence = $("approval-evidence");
    evidence.replaceChildren();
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
      evidence.append(card);
    }
  } catch (error) {
    if (!review.isConnected || activeApproval?.id !== id || shownApprovalKey !== key) return;
    setDecisionChecks([]);
    review.replaceChildren(element("p", "empty", errorText(error, "errors.review_failed")),
      retryButton(() => loadApprovalReview(id, review)));
  }
}

// showDecided puts the values that the person decides on next to the buttons.
function showDecided() {
  const values = document.querySelector("#task-words .answer-values");
  if (!values) return;
  values.classList.add("decision-values");
  $("decision-context").prepend(values);
  $("decision-context").hidden = false;
  $("words-section").hidden = !$("task-words").childElementCount;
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
