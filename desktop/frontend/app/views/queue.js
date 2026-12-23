"use strict";

function renderFilters(tasks) {
  const options = GoWorkerLogic.taskFilterOptions(tasks);
  const projectSelect = $("filter-project");
  const statusSelect = $("filter-status");
  patchChildren(projectSelect, [option("", t("filters.all_projects")), ...options.projects.map((p) => option(p))]);
  if (options.projects.includes(filterProject)) projectSelect.value = filterProject;
  else {
    filterProject = "";
    projectSelect.value = "";
  }
  patchChildren(statusSelect, [option("", t("filters.all_statuses")), ...options.statuses.map((s) => option(s, label(s)))]);
  if (options.statuses.includes(filterStatus)) statusSelect.value = filterStatus;
  else {
    filterStatus = "";
    statusSelect.value = "";
  }
  projectSelect.onchange = () => {
    filterProject = projectSelect.value;
    renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
  };
  statusSelect.onchange = () => {
    filterStatus = statusSelect.value;
    renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
  };
}

let needsLookOpen = true;
let doneOpen = false;

// showInTaskList unfolds the finished tasks when a person comes from elsewhere to one of them.
function showInTaskList(id) {
  if (GoWorkerLogic.groupTasks(currentSnapshot?.tasks).done.some((task) => task.id === id)) doneOpen = true;
}

function renderQueue(tasks, approvals) {
  // Opening the tab draws it again.
  if (activeTab !== "work") return;
  renderFilters(tasks);
  document.querySelector(".queue-filters").hidden = !GoWorkerLogic.showFilters(tasks.length, filterProject, filterStatus);
  const filtered = GoWorkerLogic.filterTasks(tasks, filterProject, filterStatus);
  $("queue-empty").hidden = tasks.length > 0;
  $("queue-filtered-empty").hidden = tasks.length === 0 || filtered.length > 0;
  // Older finished tasks stay in the daemon until a person loads them.
  $("task-count").textContent = tn(currentSnapshot?.next ? "queue.count_loaded" : "queue.count", {count: filtered.length});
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
  details.open = doneOpen;
  $("group-done-summary").textContent = `${t("group.done")} (${formatNumber(groups.done.length)})`;
  const loadOlder = $("load-older");
  loadOlder.hidden = !currentSnapshot?.next;
  loadOlder.onclick = loadOlderTasks;
  renderTaskList(attention.querySelector("ol"), groups.attention, ages);
  renderTaskList($("group-active").querySelector("ol"), groups.active);
  renderTaskList($("group-needs-look"), groups.needsLook);
  renderTaskList($("group-done"), groups.done);
  if (workView === "board") renderBoard(tasks);
}

// Subtasks a person folded away in the Work list, by parent task ID.
const collapsedParents = new Set();

function renderTaskList(list, tasks, ages = new Map()) {
  const focused = list.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  const families = GoWorkerLogic.taskFamilies(currentSnapshot?.tasks ?? tasks);
  const nested = GoWorkerLogic.nestTasks(tasks);
  // Tab stops once per list, at the open task or the first one; the arrows walk the rest.
  const tabStop = tasks.some((task) => task.id === selectedTaskId) ? selectedTaskId : nested[0]?.task.id;
  const taskRow = (row, isSubtask) => {
    const task = row.task;
    const item = element("li");
    item.dataset.key = task.id;
    const button = element("button", "task-button");
    button.type = "button";
    button.dataset.task = task.id;
    button.tabIndex = task.id === tabStop ? 0 : -1;
    if (task.id === selectedTaskId) button.setAttribute("aria-current", "true");
    const top = element("span", "queue-task-top");
    top.append(element("code", "", task.id), badge(GoWorkerLogic.taskStatus(task), GoWorkerLogic.isClosed(task)));
    const project = ages.has(task.id)
      ? t("queue.waiting", { project: task.project, age: GoWorkerLogic.formatStepDuration(ages.get(task.id), formatNumber, formatDecimal) })
      : task.project;
    button.append(top, element("strong", "queue-task-title", taskTitle(task)), element("span", "queue-project", project));
    const family = families(task.id);
    if (family.children.length) {
      const progress = GoWorkerLogic.childProgress(family.children);
      button.append(element("span", "queue-subtasks", tn("queue.subtasks_done", { count: progress.total, done: formatNumber(progress.done) })));
    }
    // Work that an agent, a retry, or a trigger started says so; the operator's own needs no label.
    if (GoWorkerLogic.taskOrigin(task.source).kind !== "operator" && !(task.parent_id && family.parent)) {
      button.append(taskOriginNode(task));
    }
    // A subtask shown away from its parent says where it came from.
    if (task.parent_id && !isSubtask && family.parent) {
      button.append(element("span", "queue-parent", t(GoWorkerLogic.isRetry(task) ? "queue.retry_of" : "queue.launched_by", { title: taskTitle(family.parent) })));
    }
    button.onclick = () => openTask(task.id);
    button.onkeydown = moveInTaskList;
    item.append(button);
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
        renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
        list.querySelector(`.subtask-toggle[data-parent="${CSS.escape(task.id)}"]`)?.focus();
      };
      toggle.dataset.parent = task.id;
      item.append(toggle);
      if (!collapsed) {
        const subtasks = element("ol", "subtask-list");
        subtasks.setAttribute("aria-label", t("queue.subtasks_of", { title: taskTitle(task) }));
        for (const child of row.children) subtasks.append(taskRow(child, true));
        item.append(subtasks);
      }
    }
    return item;
  };
  patchChildren(list, nested.map((row) => taskRow(row, false)));
  // A row that moved is a new element.
  if (focused && !list.contains(document.activeElement)) {
    list.querySelector(`.task-button[data-task="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
  }
}

// moveInTaskList opens the previous, next, first or last task of a list from the keyboard.
function moveInTaskList(event) {
  const step = { ArrowUp: -1, ArrowDown: 1, Home: -Infinity, End: Infinity }[event.key];
  if (!step) return;
  event.preventDefault();
  const buttons = [...event.currentTarget.closest(".task-list").querySelectorAll(".task-button")];
  const index = buttons.indexOf(event.currentTarget) + step;
  const next = buttons[Math.min(Math.max(index, 0), buttons.length - 1)];
  next.focus();
  openTask(next.dataset.task);
}

// markOpenTask marks the open task in the lists and moves the Tab stop of its list to it.
function markOpenTask(id) {
  for (const list of document.querySelectorAll(".task-list")) {
    const buttons = [...list.querySelectorAll(".task-button")];
    const holdsTask = buttons.some((button) => button.dataset.task === id);
    for (const button of buttons) {
      if (button.dataset.task === id) button.setAttribute("aria-current", "true");
      else button.removeAttribute("aria-current");
      if (holdsTask) button.tabIndex = button.dataset.task === id ? 0 : -1;
    }
  }
}

// openTask shows the start of a task that a person picks, wherever the page was scrolled to.
function openTask(id) {
  selectTask(id);
  const top = $("task-detail").getBoundingClientRect().top;
  if (top < 0 || top > window.innerHeight * 0.75) $("task-detail").scrollIntoView({ block: "start" });
}

const workViewKey = "goworker.workView";
const boardDoneKey = "goworker.boardDone";
// What is still open comes first; the finished tasks stay folded at the right edge.
const boardColumnOrder = ["queued", "working", "waiting", "problems", "done"];
const boardDoneLimit = 20;

function storedChoice(key) {
  try {
    return localStorage.getItem(key) ?? "";
  } catch {
    return "";
  }
}

function storeChoice(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch {
    // Without storage the choice lasts until the window closes.
  }
}

let workView = storedChoice(workViewKey) === "board" ? "board" : "list";
let boardDoneOpen = storedChoice(boardDoneKey) === "open";

// setWorkView switches the Work view; remember false opens a task from the board
// without changing the view the person picked.
function setWorkView(next, remember = true) {
  workView = next === "board" ? "board" : "list";
  if (remember) storeChoice(workViewKey, workView);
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

// boardHeading names a column and counts its tasks. The one of the finished tasks folds them away.
function boardHeading(name, count) {
  const heading = element("h3", "board-heading");
  heading.id = `board-heading-${name}`;
  const parts = [element("span", "", t(`work.board.${name}`)), element("span", "board-count numeric", formatNumber(count))];
  if (name !== "done") {
    heading.append(...parts);
    return heading;
  }
  const toggle = element("button", "board-fold");
  toggle.type = "button";
  toggle.setAttribute("aria-expanded", String(boardDoneOpen));
  toggle.title = t(boardDoneOpen ? "work.board.hide_done" : "work.board.show_done");
  toggle.onclick = () => {
    boardDoneOpen = !boardDoneOpen;
    storeChoice(boardDoneKey, boardDoneOpen ? "open" : "");
    renderBoard(currentSnapshot.tasks);
  };
  const arrow = element("span", "board-arrow", boardDoneOpen ? "›" : "‹");
  arrow.setAttribute("aria-hidden", "true");
  toggle.append(...parts, arrow);
  heading.append(toggle);
  return heading;
}

// The column already says the usual status of its tasks; a card names only another one.
const boardUsualStatus = { queued: "queued", working: "running", waiting: "awaiting_approval", done: "succeeded" };

// renderBoard draws the Work board: five fixed columns, read-only, with no
// dragging, because the daemon owns each task's status. A card opens the task.
function renderBoard(tasks) {
  const board = $("work-board");
  if (board.hidden) return;
  const focused = board.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  const columns = GoWorkerLogic.boardColumns(tasks);
  board.classList.toggle("is-done-open", boardDoneOpen);
  const sections = [];
  for (const name of boardColumnOrder) {
    const all = columns[name];
    const folded = name === "done" && !boardDoneOpen;
    const shown = name === "done" ? all.slice(0, boardDoneLimit) : all;
    const column = element("section", `board-column board-${name}${all.length ? " has-tasks" : ""}`);
    const heading = boardHeading(name, all.length);
    column.setAttribute("aria-labelledby", heading.id);
    if (folded) {
      column.append(heading);
      sections.push(column);
      continue;
    }
    const list = element("ol", "board-cards");
    for (const task of shown) {
      const item = element("li");
      item.dataset.key = task.id;
      const card = element("button", "board-card");
      card.type = "button";
      card.dataset.task = task.id;
      const top = element("span", "queue-task-top");
      top.append(element("code", "", task.id));
      if (task.status !== boardUsualStatus[name]) top.append(badge(task.status, GoWorkerLogic.isClosed(task)));
      card.append(top, element("strong", "queue-task-title", taskTitle(task)), element("span", "queue-project", task.project));
      const position = GoWorkerLogic.stepPosition(currentSnapshot?.workflows?.[task.workflow]?.steps, task.step);
      const waitsToStart = task.status === "queued" && task.step === 0;
      if (position.total && position.n !== null && name !== "done" && !waitsToStart) {
        card.append(element("span", "board-step", t("work.board.step", { n: formatNumber(position.n), total: formatNumber(position.total) })));
      }
      card.onclick = () => {
        showInTaskList(task.id);
        setWorkView("list", false);
        renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
        selectTask(task.id);
        document.querySelector(`.task-list button[data-task="${CSS.escape(task.id)}"]`)?.focus({ preventScroll: true });
      };
      item.append(card);
      list.append(item);
    }
    column.append(heading, list);
    if (!all.length) column.append(element("p", "empty board-empty", t("work.board.empty")));
    if (all.length > shown.length) column.append(element("p", "board-more", tn("work.board.more", { count: all.length - shown.length })));
    sections.push(column);
  }
  patchChildren(board, sections);
  if (focused && !board.contains(document.activeElement)) board.querySelector(`[data-task="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
}

$("work-view-list").onclick = () => setWorkView("list");
$("work-view-board").onclick = () => setWorkView("board");
applyWorkView();
