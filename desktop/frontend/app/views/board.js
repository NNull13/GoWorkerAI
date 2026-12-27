"use strict";

// The Work tab shows the board or, over the same space, one open task: selectedTaskId is null on the board.

// The places that a person left to open the task on screen, oldest first.
let taskTrail = [];

// currentPlace is where Back returns to: the tab, its open task, the scroll, and the element in use.
function currentPlace() {
  return { tab: activeTab, taskId: activeTab === "work" ? selectedTaskId : null, scroll: window.scrollY, focus: document.activeElement };
}

// The tab and the task on screen stay there when the window reloads.
const placeKey = "goworker.place";

function restorePlace() {
  const { tab, task } = storedDrafts(placeKey);
  const provider = providerTarget(window.location?.hash);
  if (provider !== undefined) openProviders(provider);
  else if (task && currentSnapshot.tasks.some(({ id }) => id === task)) openTask(task);
  else if (tab && tab !== activeTab) setTab(tab);
}

// openTask opens a task that a person picks anywhere in the window.
function openTask(id, clearFeedback = true) {
  if (!currentSnapshot) return;
  if (!currentSnapshot.tasks.some((task) => task.id === id)) {
    if (!currentSnapshot.next || !daemonLive()) return;
    // A notification or a resolution link can point past the newest page.
    const origin = activeTab;
    const selected = selectedTaskId;
    void request(`./tasks/${encodeURIComponent(id)}`).then((task) => {
      if (activeTab !== origin || selectedTaskId !== selected || task.id !== id) return;
      if (!currentSnapshot.tasks.some((entry) => entry.id === id)) {
        currentSnapshot = { ...currentSnapshot, tasks: [...currentSnapshot.tasks, task] };
      }
      openTask(id, clearFeedback);
    }).catch((error) => setFeedback(errorText(error), "red"));
    return;
  }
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
  $("task-back-label").textContent = place?.taskId ? t("work.back.task") : t(`work.back.${place?.tab ?? "work"}`);
}

$("task-back").onclick = closeTask;

const boardDoneKey = "goworker.boardDone";
// What needs the person comes first; active and pending work follow; finished tasks start folded below.
const boardColumnOrder = ["needs", "working", "queued", "done"];
const boardDonePage = 20;
let boardDoneLimit = boardDonePage;
let boardDoneOpen = storedChoice(boardDoneKey) === "open";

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

// openBoardGroup focuses a task in a group, or its heading when it is absent.
function openBoardGroup(name, taskIds = []) {
  filterProject = "";
  setTab("work");
  const column = $("work-board").querySelector(".board-" + name);
  const target = taskIds.map((id) => column?.querySelector('[data-task="' + CSS.escape(id) + '"]')).find(Boolean);
  (target ?? $("board-heading-" + name) ?? $("tab-work")).focus();
}

function boardHeading(name, count) {
  const heading = element("h3", "board-heading");
  heading.tabIndex = -1;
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
  const arrow = element("span", "board-arrow");
  arrow.setAttribute("aria-hidden", "true");
  arrow.append(icon("chevron"));
  toggle.append(arrow, ...parts);
  heading.append(toggle);
  return heading;
}

// boardRowState is the first cell: state with icon, words and colour, and age.
function boardRowState(name, task, item, members) {
  const stateCell = element("span", "board-row-state");
  const events = taskEvents.get(task.id) ?? [];
  const last = events.findLast((event) => !transcriptKinds.has(event.kind));
  const ms = last ? Math.max(0, Date.now() - Date.parse(last.at)) : NaN;
  const age = Number.isFinite(ms) ? element("span", "numeric", ageText(ms)) : null;
  const presentation = GoWorkerLogic.boardRowPresentation(name, task, item);
  const [lane] = name === "working" && presentation.icon === "start" ? GoWorkerLogic.cockpitLanes({ tasks: [task], eventsByTask: taskEvents, workflows: currentSnapshot.workflows, members, nowMs: Date.now() }) : [];
  const state = element(name === "needs" || name === "done" ? "strong" : "span", `outcome tone-${presentation.tone}`);
  state.append(icon(presentation.icon), lane?.member ? t("needs.works", { member: lane.member }) : presentation.textKey ? t(presentation.textKey) : label(presentation.statusKey));
  stateCell.append(state);
  if (age) stateCell.append(age);
  return stateCell;
}

// boardCard is one row of a list: state at a fixed place, what the task is, and who worked on it.
function boardCard(name, task, family, item) {
  const card = element("button", "board-card");
  card.type = "button";
  card.dataset.task = task.id;
  card.title = `${task.id} · ${taskTitle(task)}`;
  const notes = [];
  if (GoWorkerLogic.taskProjects(currentSnapshot.tasks).length > 1) notes.push(task.project);
  if (family.children.length) {
    const progress = GoWorkerLogic.childProgress(family.children);
    notes.push(tn("queue.subtasks_done", { count: progress.total, done: formatNumber(progress.done) }));
  }
  // Work that an agent, a retry, or a trigger started says so; the operator's own needs no label.
  if (family.parent) notes.push(t({ retry: "queue.retry_of", part: "queue.part_of", launched: "queue.launched_by" }[GoWorkerLogic.parentLink(task)], { title: taskTitle(family.parent) }));
  const main = element("span", "board-card-main");
  main.append(element("strong", "board-card-title", taskTitle(task)));
  if (notes.length) main.append(element("span", "board-card-note", notes.join(" · ")));
  else if (GoWorkerLogic.taskOrigin(task.source).kind !== "operator") main.append(taskOriginNode(task));
  card.append(boardRowState(name, task, item, currentMembers), main);
  const runs = GoWorkerLogic.taskRuns({ task, events: taskEvents.get(task.id), workflows: currentSnapshot.workflows, members: currentMembers, nowMs: Date.now() });
  if (runs.length) card.append(relay(runs));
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

// renderBoard draws four groups of rows. The daemon owns each task's status; a row opens the task.
function renderBoard() {
  // Opening the tab and going back to the board draw it again.
  if (activeTab !== "work" || selectedTaskId !== null || !currentSnapshot) return;
  const tasks = currentSnapshot.tasks;
  renderProjectFilter(tasks);
  const stuck = GoWorkerLogic.stuckQueue(currentSnapshot);
  $("queue-stuck").hidden = !stuck;
  $("queue-stuck").textContent = stuck ? tn("queue.stuck", { count: stuck.queued, project: stuck.project }) : "";
  $("board-empty").hidden = tasks.length > 0;
  renderStartApproval(GoWorkerLogic.filterTasks(tasks, filterProject));
  const board = $("work-board");
  board.hidden = tasks.length === 0;
  const focused = board.contains(document.activeElement) ? document.activeElement.dataset.task : null;
  const families = GoWorkerLogic.taskFamilies(tasks);
  const waits = needs();
  const items = new Map((waits?.items ?? []).map((item) => [item.task_id, item]));
  const columns = GoWorkerLogic.boardColumns(GoWorkerLogic.filterTasks(tasks, filterProject).filter((task) => !waitsToStart(task)), waits?.ids);
  // The order of the list in the Cockpit: what blocks first, what is only ready last.
  const rank = new Map([...items.keys()].map((id, index) => [id, index]));
  columns.needs.sort((a, b) => (rank.get(a.id) ?? Infinity) - (rank.get(b.id) ?? Infinity) || 0);
  board.classList.toggle("is-done-open", boardDoneOpen);
  const sections = boardColumnOrder.map((name) => {
    const all = columns[name];
    const done = name === "done";
    const column = element("section", `board-column board-${name}${all.length ? " has-tasks" : ""}`);
    // Older finished tasks stay in the daemon until a person loads them.
    const heading = boardHeading(name, formatNumber(all.length) + (done && currentSnapshot.next ? "+" : ""));
    if (name === "needs" && waits) {
      const ids = new Set(waits.decisions.map((row) => row.taskId));
      const count = all.filter((task) => ids.has(task.id)).length;
      heading.lastChild.textContent = t("notices.board", { count: formatNumber(count), rest: formatNumber(all.length - count) });
    }
    column.setAttribute("aria-labelledby", heading.id);
    column.append(heading);
    if (done && !boardDoneOpen) return column;
    const shown = done ? all.slice(0, boardDoneLimit) : all;
    const list = element("ol", "board-cards");
    for (const task of shown) {
      const item = element("li");
      item.dataset.key = task.id;
      item.append(boardCard(name, task, families(task.id), items.get(task.id)));
      list.append(item);
    }
    column.append(list);
    if (!all.length) column.append(element("p", "empty board-none", t("work.board.empty")));
    const hidden = all.length - shown.length;
    if (done && (hidden > 0 || currentSnapshot.next)) column.append(olderButton(hidden));
    return column;
  });
  patchChildren(board, sections);
  // A row that moved is a new element.
  if (focused && !board.contains(document.activeElement)) board.querySelector(`[data-task="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true });
}
