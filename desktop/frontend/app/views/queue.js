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

function renderQueue(tasks, approvals) {
  renderFilters(tasks);
  document.querySelector(".queue-filters").hidden = !GoWorkerLogic.showFilters(tasks.length, filterProject, filterStatus);
  const filtered = GoWorkerLogic.filterTasks(tasks, filterProject, filterStatus);
  $("queue-empty").hidden = tasks.length > 0;
  $("queue-filtered-empty").hidden = tasks.length === 0 || filtered.length > 0;
  $("task-count").textContent = tn("queue.count", {count: filtered.length});
  if (!GoWorkerLogic.groupTasks(tasks).needsLook.length) needsLookOpen = true;
  const groups = GoWorkerLogic.groupTasks(filtered);
  // Waiting for you: the approval that has waited longest comes first, with its age.
  const waiting = GoWorkerLogic.pendingApprovals({ tasks: filtered, approvals, eventsByTask: taskEvents, nowMs: Date.now() });
  const rank = new Map(waiting.map((row, index) => [row.task.id, index]));
  const ages = new Map(waiting.filter((row) => row.ageMs !== null).map((row) => [row.task.id, row.ageMs]));
  groups.attention.sort((a, b) => (rank.get(a.id) ?? Infinity) - (rank.get(b.id) ?? Infinity));
  const attention = $("group-attention");
  attention.hidden = groups.attention.length === 0;
  attention.classList.toggle("group-urgent", groups.attention.length > 0);
  $("active-empty").hidden = groups.active.length > 0;
  const stuck = GoWorkerLogic.stuckQueue(currentSnapshot);
  $("queue-stuck").hidden = !stuck;
  $("queue-stuck").textContent = stuck ? tn("queue.stuck", { count: stuck.queued, project: stuck.project }) : "";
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
  const loadOlder = $("load-older");
  loadOlder.hidden = !currentSnapshot?.next;
  loadOlder.onclick = loadOlderTasks;
  renderTaskList(attention.querySelector("ol"), groups.attention, ages);
  renderTaskList($("group-active").querySelector("ol"), groups.active);
  renderTaskList($("group-needs-look"), groups.needsLook);
  renderTaskList($("group-done"), groups.done);
  for (const button of document.querySelectorAll(".task-list button")) {
    if (button.dataset.task === selectedTaskId) button.setAttribute("aria-current", "true");
  }
  if (workView === "board") renderBoard(tasks);
}

// Subtasks a person folded away in the Work list, by parent task ID.
const collapsedParents = new Set();

function renderTaskList(list, tasks, ages = new Map()) {
  const focused = list.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  list.replaceChildren();
  const allTasks = currentSnapshot?.tasks ?? tasks;
  const shown = [];
  const renderRow = (row, into) => {
    const task = row.task;
    const item = element("li");
    const button = element("button", "task-button");
    button.type = "button";
    button.dataset.task = task.id;
    const top = element("span", "queue-task-top");
    top.append(element("code", "", task.id), badge(GoWorkerLogic.taskStatus(task), GoWorkerLogic.isClosed(task)));
    const project = ages.has(task.id)
      ? t("queue.waiting", { project: task.project, age: GoWorkerLogic.formatStepDuration(ages.get(task.id), formatNumber, formatDecimal) })
      : task.project;
    button.append(top, element("strong", "queue-task-title", taskTitle(task)), element("span", "queue-project", project));
    const family = GoWorkerLogic.taskFamily(allTasks, task.id);
    if (family.children.length) {
      const progress = GoWorkerLogic.childProgress(family.children);
      button.append(element("span", "queue-subtasks", tn("queue.subtasks_done", { count: progress.total, done: formatNumber(progress.done) })));
    }
    // Work that an agent, a retry, or a trigger started says so; the operator's own needs no label.
    if (GoWorkerLogic.taskOrigin(task.source).kind !== "operator" && !(task.parent_id && family.parent)) {
      button.append(taskOriginNode(task));
    }
    // A subtask shown away from its parent says where it came from.
    if (task.parent_id && into === list && family.parent) {
      button.append(element("span", "queue-parent", t("queue.launched_by", { title: taskTitle(family.parent) })));
    }
    item.append(button);
    shown.push({ button, task });
    if (row.children.length) {
      const collapsed = collapsedParents.has(task.id);
      const toggle = element("button", "subtask-toggle", collapsed
        ? tn("queue.subtasks_show", { count: row.children.length })
        : t("queue.subtasks_hide"));
      toggle.type = "button";
      toggle.setAttribute("aria-expanded", String(!collapsed));
      toggle.onclick = () => {
        if (collapsedParents.has(task.id)) collapsedParents.delete(task.id);
        else collapsedParents.add(task.id);
        queueKey = "";
        renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
        list.querySelector(`.subtask-toggle[data-parent="${CSS.escape(task.id)}"]`)?.focus();
      };
      toggle.dataset.parent = task.id;
      item.append(toggle);
      if (!collapsed) {
        const nested = element("ol", "subtask-list");
        nested.setAttribute("aria-label", t("queue.subtasks_of", { title: taskTitle(task) }));
        for (const child of row.children) renderRow(child, nested);
        item.append(nested);
      }
    }
    into.append(item);
  };
  for (const row of GoWorkerLogic.nestTasks(tasks)) renderRow(row, list);
  const buttons = shown.map((entry) => entry.button);
  shown.forEach(({ button, task }, index) => {
    button.onclick = () => selectTask(task.id);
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
      selectTask(shown[destination].task.id);
    };
    if (button.dataset.task === focused) button.focus({preventScroll: true});
  });
}

const workViewKey = "goworker.workView";
const boardColumnOrder = ["queued", "working", "waiting", "done", "problems"];
const boardDoneLimit = 20;

function storedWorkView() {
  try {
    return localStorage.getItem(workViewKey) === "board" ? "board" : "list";
  } catch {
    return "list";
  }
}

let workView = storedWorkView();

// setWorkView switches the Work view; remember false opens a task from the board
// without changing the view the person picked.
function setWorkView(next, remember = true) {
  workView = next === "board" ? "board" : "list";
  if (remember) {
    try {
      localStorage.setItem(workViewKey, workView);
    } catch {
      // Without storage the choice lasts until the window closes.
    }
  }
  applyWorkView();
}

function applyWorkView() {
  const board = workView === "board";
  $("work-view-list").setAttribute("aria-pressed", String(!board));
  $("work-view-board").setAttribute("aria-pressed", String(board));
  $("work-board").hidden = !board;
  document.querySelector("#panel-work .workspace-grid").hidden = board;
  if (board && currentSnapshot) renderBoard(currentSnapshot.tasks);
}

// renderBoard draws the Work board: five fixed columns, read-only, with no
// dragging, because the daemon owns each task's status. A card opens the task.
function renderBoard(tasks) {
  const board = $("work-board");
  if (board.hidden) return;
  const focused = board.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  const columns = GoWorkerLogic.boardColumns(tasks);
  board.replaceChildren();
  for (const name of boardColumnOrder) {
    const all = columns[name];
    const shown = name === "done" ? all.slice(0, boardDoneLimit) : all;
    const column = element("section", `board-column board-${name}`);
    const heading = element("h3", "board-heading");
    heading.id = `board-heading-${name}`;
    heading.append(element("span", "", t(`work.board.${name}`)), element("span", "board-count numeric", formatNumber(all.length)));
    column.setAttribute("aria-labelledby", heading.id);
    const list = element("ol", "board-cards");
    for (const task of shown) {
      const item = element("li");
      const card = element("button", "board-card");
      card.type = "button";
      card.dataset.task = task.id;
      const top = element("span", "queue-task-top");
      top.append(element("code", "", task.id), badge(task.status, GoWorkerLogic.isClosed(task)));
      card.append(top, element("strong", "queue-task-title", taskTitle(task)), element("span", "queue-project", task.project));
      const position = GoWorkerLogic.stepPosition(currentSnapshot?.workflows?.[task.workflow]?.steps, task.step);
      const waitsToStart = task.status === "queued" && task.step === 0;
      if (position.total && position.n !== null && name !== "done" && !waitsToStart) {
        card.append(element("span", "board-step", t("work.board.step", { n: formatNumber(position.n), total: formatNumber(position.total) })));
      }
      card.onclick = () => {
        setWorkView("list", false);
        selectTask(task.id);
        document.querySelector(`.task-list button[data-task="${CSS.escape(task.id)}"]`)?.focus({ preventScroll: true });
      };
      item.append(card);
      list.append(item);
    }
    column.append(heading, list);
    if (!all.length) column.append(element("p", "empty board-empty", t("work.board.empty")));
    if (all.length > shown.length) column.append(element("p", "board-more", tn("work.board.more", { count: all.length - shown.length })));
    board.append(column);
  }
  if (focused) board.querySelector(`[data-task="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
}

$("work-view-list").onclick = () => setWorkView("list");
$("work-view-board").onclick = () => setWorkView("board");
applyWorkView();
