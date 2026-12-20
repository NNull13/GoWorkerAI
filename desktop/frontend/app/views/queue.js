"use strict";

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
