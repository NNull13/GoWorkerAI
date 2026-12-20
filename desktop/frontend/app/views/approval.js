"use strict";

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
    header.append(buildApprovalControls(approval));
  }

  detail.append(header);
  const review = element("div", "review-detail");
  detail.append(review);
  loadApprovalReview(approval.id, review);
}

function buildApprovalControls(approval) {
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

  let changesForm = null;
  if (GoWorkerLogic.canRequestChanges(approval)) {
    const changesButton = element("button", "action-button", t("approvals.request_changes"));
    changesButton.type = "button";
    changesButton.id = "request-changes-toggle";
    changesForm = buildChangesForm(approval, changesButton);
    actions.append(changesButton);
  }

  controls.append(reasonLabel, reasonInput, actions);
  if (changesForm) controls.append(changesForm);
  return controls;
}

function buildChangesForm(approval, toggleButton) {
  const form = element("div", "changes-form");
  form.id = "request-changes-form";
  form.hidden = true;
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
    form.hidden = true;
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
  toggleButton.addEventListener("click", () => {
    changesFormOpen = !changesFormOpen;
    form.hidden = !changesFormOpen;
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
  form.append(fbLabel, fbInput, fbHint, fbActions);
  return form;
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
