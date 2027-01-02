"use strict";

// The audit report section of task detail: what the task and the tasks it
// launched did, read from the daemon's bounded report when the section opens.

let reportShownKey = "";
let reportRequestKey = "";

function reportKey(task) {
  return `${task.id}/${task.status}/${task.step}/${task.attempt_id ?? ""}`;
}

// syncTaskReport keeps the section in step with the selected task: it closes
// and clears when the task changes, and reloads an open section when the task moves.
function syncTaskReport(task) {
  const details = $("task-report");
  if (shownTaskId !== task.id) {
    details.open = false;
    $("task-report-body").replaceChildren();
    reportShownKey = "";
  }
  details.ontoggle = () => {
    if (details.open) loadTaskReport(task.id);
  };
  if (details.open && reportShownKey && reportShownKey !== reportKey(task)) loadTaskReport(task.id);
}

async function loadTaskReport(taskId) {
  const task = currentSnapshot?.tasks?.find((item) => item.id === taskId);
  if (!task) return;
  const key = reportKey(task);
  if (key === reportShownKey || key === reportRequestKey) return;
  reportRequestKey = key;
  const body = $("task-report-body");
  if (!body.childElementCount) body.replaceChildren(element("p", "empty", t("report.loading")));
  try {
    const report = await request(`./tasks/${encodeURIComponent(taskId)}/report`);
    if (selectedTaskId !== taskId) return;
    renderTaskReport(report);
    reportShownKey = key;
  } catch (error) {
    if (selectedTaskId === taskId) body.replaceChildren(element("p", "task-report-error", errorText(error)));
  } finally {
    if (reportRequestKey === key) reportRequestKey = "";
  }
}

function reportFactsList(totals) {
  const list = element("dl", "report-facts");
  for (const fact of GoWorkerLogic.reportFacts(totals)) {
    const value = fact.kind === "duration"
      ? GoWorkerLogic.formatStepDuration(fact.value, t, formatNumber)
      : formatNumber(fact.value);
    appendField(list, t(fact.key), value, "numeric");
  }
  return list;
}

function reportSection(titleKey, items, render) {
  if (!items?.length) return null;
  const section = element("section", "report-section");
  section.append(element("h4", "", t(titleKey)));
  const list = element("ul", "report-list");
  for (const item of items) list.append(render(item));
  section.append(list);
  return section;
}

function reportCheckItem(check) {
  const item = element("li", `report-check report-${check.result === "failed" ? "failed" : "passed"}`);
  const head = check.result === "failed"
    ? t(check.repaired ? "report.check.failed_repaired" : "report.check.failed", { step: check.step_id, code: check.exit_code })
    : t("report.check.passed", { step: check.step_id });
  item.append(element("span", "", head));
  for (const failure of check.failures ?? []) {
    const tests = (failure.tests ?? []).join(", ");
    item.append(element("code", "report-failure", tests ? `${failure.package}: ${tests}` : failure.package));
  }
  return item;
}

function reportExcerpt(text, truncated, cutKey = "report.excerpt_cut") {
  const body = element("pre", "report-excerpt", text);
  body.tabIndex = 0;
  const wrap = element("div");
  wrap.append(body);
  if (truncated) wrap.append(element("span", "report-cut", t(cutKey)));
  return wrap;
}

function reportActionItem(action) {
  const resultKeys = {
    done: "report.action.done",
    failed: "report.action.failed",
    skipped: "report.action.skipped",
    done_by_person: "report.action.done_by_person",
    pending: "report.action.pending",
    uncertain: "report.action.uncertain",
    rejected: "report.action.rejected",
    cancelled: "report.action.cancelled",
    expired: "report.action.expired",
    superseded: "report.action.superseded",
  };
  const result = (value) => t(resultKeys[value] ?? "report.action.uncertain");
  const appendDetails = (item, entry) => {
    if (entry.decided_by) {
      const who = entry.decided_by.kind === "workflow" ? t("report.action.workflow_actor") : actorText(entry.decided_by);
      item.append(element("span", "", t("events.by", { who })));
    }
    if (entry.reason) item.append(element("q", "report-quote", entry.reason));
  };
  const item = element("li");
  item.append(element("span", "", t("report.action.outcome", {
    step: action.step_id, name: action.name, result: result(action.result),
  })));
  appendDetails(item, action);
  if (action.output) {
    item.append(element("span", "", t("report.action.output")),
      reportExcerpt(action.output, action.output_truncated, "report.action.output_cut"));
  }
  const attempts = action.attempts ?? [];
  if (attempts.length) {
    const list = element("ul", "report-list");
    for (const [index, attempt] of attempts.entries()) {
      const row = element("li");
      row.append(element("span", "", t("report.action.attempt", {
        number: formatNumber(index + 1), result: result(attempt.result),
      })));
      appendDetails(row, attempt);
      if (attempt.destination) {
        row.append(element("span", "", t("report.action.destination", { destination: attempt.destination })));
      }
      if (attempt.data) {
        row.append(element("span", "", t(attempt.corrected ? "report.action.corrected_data" : "report.action.data")),
          reportExcerpt(attempt.data, attempt.data_truncated, "report.action.data_cut"));
      }
      list.append(row);
    }
    item.append(list);
  }
  return item;
}

function renderTaskReport(report) {
  const body = $("task-report-body");
  body.replaceChildren();
  const cut = GoWorkerLogic.reportCut(report);
  if (cut.truncated) body.append(element("p", "report-note", t("report.truncated")));
  const children = report.children ?? [];
  if (children.length || cut.omittedTasks) {
    body.append(element("h4", "", t("report.this_task")));
  }
  body.append(reportFactsList(report.totals));
  if (cut.detailOmitted) body.append(element("p", "report-note", t("report.detail_omitted")));
  // The report names the paths, and the detail of the task knows how a person reads them.
  const labels = new Map(taskPaths.get(report.task.id)?.decisions?.map((item) => [item.step, item.label]));
  const sections = [
    reportSection("report.checks", report.checks, reportCheckItem),
    reportSection("report.repairs", report.repairs, (repair) => {
      const item = element("li");
      item.append(element("span", "", t(`report.repair.${repair.state}`, { step: repair.step_id, attempt: formatNumber(repair.attempt) })));
      if (repair.excerpt) item.append(reportExcerpt(repair.excerpt, repair.truncated));
      return item;
    }),
    reportSection("report.decisions", GoWorkerLogic.taskDecisions(report.decisions?.map((item) => ({ label: labels.get(item.step), ...item }))), decisionItem),
    reportSection("report.actions", report.actions, reportActionItem),
    reportSection("report.approvals", report.approvals, (approval) => {
      const item = element("li");
      item.append(badge(approval.state));
      if (approval.decided_by) item.append(element("span", "", t("events.by", { who: actorText(approval.decided_by) })));
      if (approval.feedback) item.append(element("q", "report-quote", approval.feedback));
      if (approval.reason) item.append(element("q", "report-quote", approval.reason));
      return item;
    }),
    reportSection("report.out_of_scope", report.out_of_scope, (note) => element("li", "", note.text)),
    reportSection("report.handoffs", report.handoffs, (handoff) => {
      const item = element("li");
      item.append(element("span", "", handoff.step_id), reportExcerpt(handoff.excerpt, handoff.truncated));
      return item;
    }),
  ];
  for (const section of sections) if (section) body.append(section);
  if (children.length || cut.omittedTasks) {
    const tree = element("section", "report-section");
    tree.append(element("h4", "", t("report.with_launched")), reportFactsList(report.tree_totals));
    const list = element("ul", "report-list");
    for (const child of children) {
      const item = element("li", "report-child");
      const childTask = currentSnapshot?.tasks?.find((entry) => entry.id === child.task.id);
      item.append(badge(child.task.status, child.task.handled === true),
        childTask ? taskLinkButton(childTask) : element("span", "", child.task.summary || child.task.workflow),
        element("code", "", child.task.id));
      if (child.detail_omitted) item.append(element("span", "report-cut", t("report.child_detail_omitted")));
      list.append(item);
    }
    tree.append(list);
    if (cut.omittedTasks) tree.append(element("p", "report-note", tn("report.omitted_tasks", { count: cut.omittedTasks })));
    body.append(tree);
  }
  if (cut.omittedChoices) body.append(element("p", "report-note", tn("report.omitted_choices", { count: cut.omittedChoices })));
}
