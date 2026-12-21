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

let needsLookOpen = true;
let doneOpen = false;

function renderQueue(tasks) {
  renderFilters(tasks);
  document.querySelector(".queue-filters").hidden = !GoWorkerLogic.showFilters(tasks.length, filterProject, filterStatus);
  const filtered = GoWorkerLogic.filterTasks(tasks, filterProject, filterStatus);
  $("queue-empty").hidden = tasks.length > 0;
  $("queue-filtered-empty").hidden = tasks.length === 0 || filtered.length > 0;
  $("task-count").textContent = tn("queue.count", {count: filtered.length});
  if (!GoWorkerLogic.groupTasks(tasks).needsLook.length) needsLookOpen = true;
  const groups = GoWorkerLogic.groupTasks(filtered);
  const attention = $("group-attention");
  attention.hidden = groups.attention.length === 0;
  attention.classList.toggle("group-urgent", groups.attention.length > 0);
  $("active-empty").hidden = groups.active.length > 0;
  const needsLook = $("group-needs-look-details");
  needsLook.hidden = groups.needsLook.length === 0;
  needsLook.classList.toggle(
    "group-failed",
    groups.needsLook.some((task) => task.status === "failed" || task.status === "interrupted"),
  );
  needsLook.ontoggle = () => { needsLookOpen = needsLook.open; };
  if (groups.needsLook.some((task) => task.id === selectedTaskId)) needsLookOpen = true;
  needsLook.open = needsLookOpen;
  $("group-needs-look-summary").textContent = `${t("group.needs_look")} (${formatNumber(groups.needsLook.length)})`;
  const details = $("group-done-details");
  details.ontoggle = () => { doneOpen = details.open; };
  if (groups.done.some((task) => task.id === selectedTaskId)) doneOpen = true;
  details.open = doneOpen;
  $("group-done-summary").textContent = `${t("group.done")} (${formatNumber(groups.done.length)})`;
  renderTaskList(attention.querySelector("ol"), groups.attention);
  renderTaskList($("group-active").querySelector("ol"), groups.active);
  renderTaskList($("group-needs-look"), groups.needsLook);
  renderTaskList($("group-done"), groups.done);
}

function renderTaskList(list, tasks) {
  const focused = list.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  list.replaceChildren();
  const buttons = tasks.map((task) => {
    const item = element("li");
    const button = element("button", "task-button");
    button.type = "button";
    button.dataset.task = task.id;
    const top = element("span", "queue-task-top");
    top.append(element("code", "", task.id), badge(task.status));
    button.append(top, element("strong", "queue-task-title", taskTitle(task)), element("span", "queue-project", task.project));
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
    if (button.dataset.task === focused) button.focus({preventScroll: true});
  });
}
