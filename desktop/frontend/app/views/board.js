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
    if (!daemonLive()) return;
    // A link can point past the newest page, or to a task that is newer than the list.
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
  const card = activeTab === "work" && !selectedTaskId ? $("work-board").querySelector(`[data-task="${CSS.escape(closed)}"] .board-card-title`) : null;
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
// The columns follow the way of a task: it waits, it is worked on, it waits for the person, it ends.
const boardColumnOrder = ["queued", "working", "needs", "done"];
const boardDonePage = 20;
// Closed, the finished column shows only the newest ones.
const boardDoneNewest = 5;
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
  (target?.querySelector?.(".board-card-title") ?? target ?? $("board-heading-" + name) ?? $("tab-work")).focus();
}

function boardHeading(name, count, more = false) {
  const heading = element("h3", "board-title");
  heading.tabIndex = -1;
  heading.id = `board-heading-${name}`;
  heading.append(element("span", "", t(`work.board.${name}`)), element("span", "board-count numeric", count));
  if (name !== "done" || !more) return heading;
  const toggle = element("button", "text-button", t(boardDoneOpen ? "work.board.show_less" : "work.board.show_all"));
  toggle.type = "button";
  toggle.setAttribute("aria-expanded", String(boardDoneOpen));
  toggle.onclick = () => {
    boardDoneOpen = !boardDoneOpen;
    storeChoice(boardDoneKey, boardDoneOpen ? "open" : "");
    renderBoard();
  };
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
  state.append(icon(presentation.icon), element("span", "", taskStateWords(presentation, lane?.member)));
  stateCell.append(state);
  if (age) stateCell.append(age);
  return stateCell;
}

// boardCardState is the first line of a card: the state with its icon, and since when.
function boardCardState(name, task, item) {
  const [outcome, age] = boardRowState(name, task, item, currentMembers).children;
  const [glyph, words] = outcome.children;
  const line = element("div", "board-card-state");
  let time = age?.textContent;
  if (name === "working" && task.status === "running") words.textContent = t("crew.working");
  if (name === "working" && task.status === "paused") {
    words.textContent = t("crew.paused");
    const resume = Date.parse(task.resume_at);
    if (Number.isFinite(resume)) time = t("crew.resume_at", { time: clockTime(resume) });
  }
  line.append(glyph, words);
  if (time) line.append(element("time", "numeric", time));
  return { line, tone: outcome.className.match(/tone-\w+/)?.[0] ?? "" };
}

// boardCardWho says the one thing that matters beside the pips: who has it, why it waits for the
// person, who starts it, or who did it.
function boardCardWho(name, task, row, runs) {
  const turns = runs.filter((run) => run.kind === "member");
  const done = [...new Set(turns.filter((run) => run.state !== "todo").map((run) => run.who))];
  const names = done.length ? new Intl.ListFormat(languages[language]).format(done) : "";
  if (name === "queued") return turns.length ? t("work.board.starts", { member: turns[0].who }) : "";
  if (name === "done") return names;
  if (name === "needs") {
    if (row?.kind !== "ready") return row ? GoWorkerLogic.firstLine(waitReason(row), 240) : "";
    const auto = (taskEvents.get(task.id) ?? []).some((event) => event.kind === "approval_auto" && event.data?.outcome === "approve");
    return auto ? t("work.board.auto_approved") : names;
  }
  if (task.status === "awaiting_approval") return t("cockpit.decision.approval");
  const [lane] = task.status === "running" ? GoWorkerLogic.cockpitLanes({ tasks: [task], eventsByTask: taskEvents, workflows: currentSnapshot.workflows, members: currentMembers, nowMs: Date.now() }) : [];
  const who = lane?.member ?? turns.findLast((run) => run.state !== "todo")?.who ?? "";
  if (task.status !== "paused") return who;
  const why = taskStateWords(GoWorkerLogic.boardRowPresentation(name, task)).split(": ").slice(1).join(": ");
  return [who, why].filter(Boolean).join(", ");
}

// boardCard is one task: its state, its title, how far it is, and the menu of its moves.
function boardCard(name, task, family, item, row) {
  const { line, tone } = boardCardState(name, task, item);
  const card = element("article", "board-card " + tone);
  card.dataset.task = task.id;
  const notes = [];
  if (GoWorkerLogic.taskProjects(currentSnapshot.tasks).length > 1) notes.push(task.project);
  const runs = GoWorkerLogic.taskRuns({ task, events: taskEvents.get(task.id), workflows: currentSnapshot.workflows, members: currentMembers, nowMs: Date.now() });
  const who = boardCardWho(name, task, row, runs);
  if (who) notes.push(who);
  if (family.children.length) {
    const progress = GoWorkerLogic.childProgress(family.children);
    notes.push(tn("queue.subtasks_done", { count: progress.total, done: formatNumber(progress.done) }));
  }
  const title = element("button", "board-card-title", taskTitle(task));
  title.type = "button";
  title.title = `${task.id} · ${taskTitle(task)}`;
  // Work that an agent, a retry, or a trigger started says so; the operator's own needs no label.
  if (family.parent) title.title += " · " + t({ retry: "queue.retry_of", part: "queue.part_of", launched: "queue.launched_by" }[GoWorkerLogic.parentLink(task)], { title: taskTitle(family.parent) });
  else if (GoWorkerLogic.taskOrigin(task.source).kind !== "operator") title.title += " · " + taskOriginNode(task).textContent;
  title.onclick = () => openTask(task.id);
  const steps = element("div", "board-card-steps");
  const pips = element("span", "board-pips");
  pips.setAttribute("aria-hidden", "true");
  pips.append(...GoWorkerLogic.taskPips(runs, task.status, GoWorkerLogic.stepCount(currentSnapshot.workflows, task.workflow)).map((state) => element("i", state && "is-" + state)));
  const text = element("span", "", notes.join(" · "));
  text.title = text.textContent;
  steps.append(pips, text);
  const menu = element("button", "board-card-menu", "⋯");
  menu.type = "button";
  menu.title = t("work.board.more");
  menu.setAttribute("aria-label", t("work.board.more"));
  menu.setAttribute("aria-haspopup", "menu");
  menu.setAttribute("aria-expanded", "false");
  card.append(line, title, steps, menu);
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

// fullProjectLine says why the tasks of a project are still pending: others take every place it has.
// It links to them, first those that wait for the person's approval.
function fullProjectLine(full) {
  const line = element("p", "queue-full");
  line.dataset.key = full.project;
  line.classList.toggle("is-yours", full.awaiting_approval.length > 0);
  line.append(element("span", "", tn("queue.full", { count: full.waiting, project: full.project })));
  const others = full.tasks.filter((id) => !full.awaiting_approval.includes(id));
  for (const [key, ids] of [["queue.full_approval", full.awaiting_approval], ["queue.full_other", others]]) {
    if (!ids.length) continue;
    line.append(element("span", "", tn(key, { count: ids.length })));
    // The hub answers after the list of tasks, so it can name one that the list lacks. openTask reads that one.
    line.append(...ids.map((id) => {
      const task = currentSnapshot.tasks.find((entry) => entry.id === id);
      return task ? taskLinkButton(task) : taskLinkButton({ id }, id);
    }));
  }
  return line;
}

// renderBoard draws four columns of cards. The daemon owns each task's status; a card opens its task.
function renderBoard() {
  // Opening the tab and going back to the board draw it again.
  if (activeTab !== "work" || selectedTaskId !== null || !currentSnapshot) return;
  const tasks = currentSnapshot.tasks;
  renderProjectFilter(tasks);
  patchChildren($("queue-full"), (currentSnapshot.hub?.full ?? []).map(fullProjectLine));
  $("board-empty").hidden = tasks.length > 0;
  renderStartApproval(GoWorkerLogic.filterTasks(tasks, filterProject));
  const board = $("work-board");
  board.hidden = tasks.length === 0;
  const active = board.contains(document.activeElement) ? document.activeElement : null;
  const focused = active?.closest?.("[data-task]")?.dataset.task;
  const part = active?.className === "board-card-menu" ? ".board-card-menu" : ".board-card-title";
  const families = GoWorkerLogic.taskFamilies(tasks);
  const waits = needs();
  const items = new Map((waits?.items ?? []).map((item) => [item.task_id, item]));
  const columns = GoWorkerLogic.boardColumns(GoWorkerLogic.filterTasks(tasks, filterProject).filter((task) => !waitsToStart(task)), waits?.ids);
  // The order of the list in the Cockpit: what blocks first, what is only ready last.
  const rank = new Map([...items.keys()].map((id, index) => [id, index]));
  columns.needs.sort((a, b) => (rank.get(a.id) ?? Infinity) - (rank.get(b.id) ?? Infinity) || 0);
  const reasons = new Map((waits?.rows ?? []).map((row) => [row.taskId, row]));
  const sections = boardColumnOrder.map((name) => {
    const all = columns[name];
    const done = name === "done";
    const column = element("section", `board-column board-${name}`);
    // Older finished tasks stay in the daemon until a person loads them.
    const more = all.length > boardDoneNewest || Boolean(currentSnapshot.next);
    const heading = boardHeading(name, formatNumber(all.length) + (done && currentSnapshot.next ? "+" : ""), more);
    column.setAttribute("aria-labelledby", heading.id);
    column.append(heading, element("div", "board-drop"));
    const shown = done ? all.slice(0, boardDoneOpen ? boardDoneLimit : boardDoneNewest) : all;
    const list = element("ol", "board-cards");
    for (const task of shown) {
      const item = element("li");
      item.dataset.key = task.id;
      item.append(boardCard(name, task, families(task.id), items.get(task.id), reasons.get(task.id)));
      list.append(item);
    }
    column.append(list);
    if (!all.length) column.append(element("p", "board-empty", t("work.board.empty")));
    const hidden = all.length - shown.length;
    if (done && boardDoneOpen && (hidden > 0 || currentSnapshot.next)) column.append(olderButton(hidden));
    return column;
  });
  patchChildren(board, sections);
  // A card that moved is a new element.
  if (focused && !board.contains(document.activeElement)) board.querySelector(`[data-task="${CSS.escape(focused)}"] ${part}`)?.focus({ preventScroll: true });
  if (typeof renderTimeline === "function") renderTimeline();
}
