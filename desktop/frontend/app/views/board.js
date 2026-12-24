"use strict";

// The Work tab shows the board or, over the same space, one open task: selectedTaskId is null on the board.

// The places that a person left to open the task on screen, oldest first.
let taskTrail = [];

// currentPlace is where Back returns to: the tab, its open task, the scroll, and the element in use.
function currentPlace() {
  return { tab: activeTab, taskId: activeTab === "work" ? selectedTaskId : null, scroll: window.scrollY, focus: document.activeElement };
}

// openTask opens a task that a person picks anywhere in the window.
function openTask(id, clearFeedback = true) {
  if (!currentSnapshot?.tasks.some((task) => task.id === id)) return;
  const place = currentPlace();
  const trail = place.taskId === id ? taskTrail : [...taskTrail, place];
  setTab("work");
  taskTrail = trail;
  selectTask(id, clearFeedback);
  window.scrollTo(0, 0);
  $("task-back").focus({ preventScroll: true });
}

// closeTask goes back to where the open task was picked.
function closeTask() {
  const place = taskTrail.pop();
  const trail = taskTrail;
  const closed = selectedTaskId;
  setFeedback("");
  setTab(place?.tab ?? "work");
  if (place?.taskId && currentSnapshot.tasks.some((task) => task.id === place.taskId)) {
    taskTrail = trail;
    selectTask(place.taskId);
  }
  window.scrollTo(0, place?.scroll ?? 0);
  // The list may have been drawn again since then, so the same task counts as the same place.
  const card = activeTab === "work" && !selectedTaskId ? $("work-board").querySelector(`[data-task="${CSS.escape(closed)}"]`) : null;
  const target = [place?.focus, card, selectedTaskId ? $("task-back") : null].find((node) => node?.isConnected && node.offsetParent !== null && node !== document.body);
  (target ?? $("tab-" + activeTab)).focus({ preventScroll: true });
}

// renderWorkPage shows the board or the open task, and says where Back goes.
function renderWorkPage() {
  const open = selectedTaskId !== null;
  $("work-overview").hidden = open;
  $("task-page").hidden = !open;
  if (!open) return;
  const place = taskTrail.at(-1);
  $("task-back-label").textContent = place?.taskId ? t("work.back.task", { id: place.taskId }) : t(`work.back.${place?.tab ?? "work"}`);
}

$("task-back").onclick = closeTask;

const boardDoneKey = "goworker.boardDone";
// What is still open comes first; the finished tasks stay folded at the right edge.
const boardColumnOrder = ["queued", "working", "waiting", "problems", "done"];
const boardDonePage = 20;
let boardDoneLimit = boardDonePage;
let boardDoneOpen = storedChoice(boardDoneKey) === "open";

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

// renderProjectFilter offers the projects when there is more than one to choose from.
function renderProjectFilter(tasks) {
  const projects = GoWorkerLogic.taskProjects(tasks);
  if (!projects.includes(filterProject)) filterProject = "";
  const select = $("filter-project");
  select.hidden = projects.length < 2;
  patchChildren(select, [option("", t("filters.all_projects")), ...projects.map((id) => option(id))]);
  select.value = filterProject;
  select.onchange = () => {
    filterProject = select.value;
    renderBoard();
  };
}

// boardHeading names a column and counts its tasks. The one of the finished tasks folds them away.
function boardHeading(name, count) {
  const heading = element("h3", "board-heading");
  heading.id = `board-heading-${name}`;
  const parts = [element("span", "", t(`work.board.${name}`)), element("span", "board-count numeric", count)];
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
    renderBoard();
  };
  const arrow = element("span", "board-arrow", boardDoneOpen ? "›" : "‹");
  arrow.setAttribute("aria-hidden", "true");
  toggle.append(...parts, arrow);
  heading.append(toggle);
  return heading;
}

// The column already says the usual status of its tasks; a card names only another one.
const boardUsualStatus = { queued: "queued", working: "running", waiting: "awaiting_approval", done: "succeeded" };

// boardCard is one task of the board: what it is, and only what its column does not say.
function boardCard(name, task, family, ageMs) {
  const card = element("button", "board-card");
  card.type = "button";
  card.dataset.task = task.id;
  const top = element("span", "board-card-top");
  top.append(element("code", "", task.id));
  if (task.status !== boardUsualStatus[name]) top.append(badge(GoWorkerLogic.taskStatus(task), GoWorkerLogic.isClosed(task)));
  const project = ageMs === undefined ? task.project
    : t("queue.waiting", { project: task.project, age: GoWorkerLogic.formatStepDuration(ageMs, formatNumber, formatDecimal) });
  card.append(top, element("strong", "board-card-title", taskTitle(task)), element("span", "board-card-note", project));
  const position = GoWorkerLogic.stepPosition(currentSnapshot?.workflows?.[task.workflow]?.steps, task.step, GoWorkerLogic.takenPaths({ events: taskEvents.get(task.id) }));
  const waitsToStart = task.status === "queued" && task.step === 0;
  if (position.total && position.n !== null && name !== "done" && !waitsToStart) {
    card.append(element("span", "board-step", t("work.board.step", { n: formatNumber(position.n), total: formatNumber(position.total) })));
  }
  if (family.children.length) {
    const progress = GoWorkerLogic.childProgress(family.children);
    card.append(element("span", "board-step", tn("queue.subtasks_done", { count: progress.total, done: formatNumber(progress.done) })));
  }
  // Work that an agent, a retry, or a trigger started says so; the operator's own needs no label.
  if (family.parent) {
    card.append(element("span", "board-card-note", t(GoWorkerLogic.isRetry(task) ? "queue.retry_of" : "queue.launched_by", { title: taskTitle(family.parent) })));
  } else if (GoWorkerLogic.taskOrigin(task.source).kind !== "operator") {
    card.append(taskOriginNode(task));
  }
  card.onclick = () => openTask(task.id);
  return card;
}

// olderButton ends the finished tasks: it shows more of them, and asks the daemon when none is left.
function olderButton(hidden) {
  const button = element("button", "action-button board-older", t("group.load_older"));
  button.id = "load-older";
  button.type = "button";
  button.onclick = () => {
    boardDoneLimit += boardDonePage;
    if (hidden > 0) renderBoard();
    else void loadOlderTasks();
  };
  // The handler changes with this, so the button is another one.
  button.dataset.key = hidden > 0 ? "more" : "load";
  return button;
}

// renderBoard draws five fixed columns, read-only, with no dragging, because the
// daemon owns each task's status. A card opens the task.
function renderBoard() {
  // Opening the tab and going back to the board draw it again.
  if (activeTab !== "work" || selectedTaskId !== null || !currentSnapshot) return;
  const tasks = currentSnapshot.tasks;
  renderProjectFilter(tasks);
  const stuck = GoWorkerLogic.stuckQueue(currentSnapshot);
  $("queue-stuck").hidden = !stuck;
  $("queue-stuck").textContent = stuck ? tn("queue.stuck", { count: stuck.queued, project: stuck.project }) : "";
  $("board-empty").hidden = tasks.length > 0;
  const board = $("work-board");
  board.hidden = tasks.length === 0;
  const focused = board.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  const families = GoWorkerLogic.taskFamilies(tasks);
  const waiting = GoWorkerLogic.pendingApprovals({ tasks, approvals: currentSnapshot.approvals, eventsByTask: taskEvents, nowMs: Date.now() });
  const ages = new Map(waiting.filter((row) => row.ageMs !== null).map((row) => [row.task.id, row.ageMs]));
  const columns = GoWorkerLogic.boardColumns(GoWorkerLogic.filterTasks(tasks, filterProject));
  // The approval that has waited longest comes first.
  const rank = new Map(waiting.map((row, index) => [row.task.id, index]));
  columns.waiting.sort((a, b) => (rank.get(a.id) ?? Infinity) - (rank.get(b.id) ?? Infinity) || 0);
  board.classList.toggle("is-done-open", boardDoneOpen);
  const sections = boardColumnOrder.map((name) => {
    const all = columns[name];
    const done = name === "done";
    const column = element("section", `board-column board-${name}${all.length ? " has-tasks" : ""}`);
    // Older finished tasks stay in the daemon until a person loads them.
    const heading = boardHeading(name, formatNumber(all.length) + (done && currentSnapshot.next ? "+" : ""));
    column.setAttribute("aria-labelledby", heading.id);
    column.append(heading);
    if (done && !boardDoneOpen) return column;
    const shown = done ? all.slice(0, boardDoneLimit) : all;
    const list = element("ol", "board-cards");
    for (const task of shown) {
      const item = element("li");
      item.dataset.key = task.id;
      item.append(boardCard(name, task, families(task.id), ages.get(task.id)));
      list.append(item);
    }
    column.append(list);
    if (!all.length) column.append(element("p", "empty board-none", t("work.board.empty")));
    const hidden = all.length - shown.length;
    if (done && (hidden > 0 || currentSnapshot.next)) column.append(olderButton(hidden));
    return column;
  });
  patchChildren(board, sections);
  // A card that moved is a new element.
  if (focused && !board.contains(document.activeElement)) board.querySelector(`[data-task="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
}
