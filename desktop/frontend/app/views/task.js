"use strict";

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
  updateSummaryTimes(taskEvents.get(shownTaskId) ?? []);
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

function updateSummaryTimes(events) {
  const fields = $("task-summary-times");
  if (!fields) return;
  fields.replaceChildren();
  const created = events.find((event) => event.kind === "queued");
  if (created) appendField(fields, t("task.created"), timestamp(created.at));
  if (events.length) appendField(fields, t("task.last_event"), timestamp(events.at(-1).at));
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
  const steps = currentSnapshot.workflows?.[task.workflow]?.steps;
  const progress = GoWorkerLogic.stepProgress(steps, task.step, task.status);
  const list = $("task-steps");
  list.replaceChildren();
  for (const [index, step] of progress.entries()) {
    const marker = {done: "✓ ", current: "● ", failed: "✕ ", pending: ""}[step.state];
    const item = element("li", `step-${step.state}`, `${marker}${index + 1}. ${t(`task.kind.${step.type}`)}`);
    item.title = step.id;
    list.append(item);
  }
  const stepText = !progress.length ? t("task.progress_short", { n: task.step + 1 })
    : task.step >= steps.length ? t("task.progress_done", { total: steps.length })
    : t("task.progress", { n: task.step + 1, total: steps.length, kind: t(`task.kind.${steps[task.step].type}`) });
  appendField(meta, t("task.step"), stepText);
  const summary = $("task-summary");
  const previousDiffSummary = shownTaskId === task.id ? $("task-diff-summary")?.textContent ?? "" : "";
  summary.replaceChildren();
  const fields = element("dl");
  for (const [name, value] of Object.entries(task.inputs ?? {})) {
    const text = typeof value === "string" ? value : JSON.stringify(value);
    appendField(fields, name, text.length > 200 ? text.slice(0, 200) + "…" : text);
  }
  const times = element("dl");
  times.id = "task-summary-times";
  summary.append(fields, times, element("p", "", ""));
  updateSummaryTimes(taskEvents.get(task.id) ?? []);
  summary.lastChild.id = "task-diff-summary";
  summary.lastChild.textContent = previousDiffSummary;
  const revision = element("code", "", task.revision.slice(0, 12));
  revision.title = task.revision;
  const technical = $("task-technical-fields");
  technical.replaceChildren();
  appendField(technical, t("task.config_revision"), revision);
  if (task.attempt_id) appendField(technical, t("approvals.attempt"), task.attempt_id, "mono");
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
  for (const button of document.querySelectorAll(".task-list button")) {
    if (button.dataset.task === id) button.setAttribute("aria-current", "true");
    else button.removeAttribute("aria-current");
  }
}
