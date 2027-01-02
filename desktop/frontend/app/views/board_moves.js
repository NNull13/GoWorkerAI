"use strict";

// The moves of the board: a card goes to another column by dragging it, from the keyboard, or from its
// menu. GoWorkerLogic.boardMoves says what each column does, and the daemon owns the state: a card changes
// its column only when the next snapshot says so. Everything here listens on the board and marks what the
// board drew, again after each redraw, so a redraw never breaks a drag.

const boardMoveColumns = ["queued", "working", "needs", "done"];
// A mouse drags after this many pixels. A finger holds still first, so that it can still scroll the page.
const boardDragStart = 6;
const boardHoldSlack = 10;
const boardHoldMs = 350;
const boardScrollEdge = 72;
const boardMoveIcons = { deliver: "ship", redeliver: "ship", approve: "done", start: "done", handle: "done", keep: "done", open: "approval" };

// The card under the pointer. It is only pressed until it has a ghost, the copy that follows the pointer.
let boardHeld = null;
let boardMenu = null;
// The task whose card has the focus: a card that changes its column is a new element.
let boardFocus = "";
let boardWatcher = null;
let boardEatsClick = false;
const boardSending = new Set();
// Why the last move of a task failed, until the task changes or a person tries again.
const boardFailures = new Map();

function boardTask(id) {
  return currentSnapshot?.tasks.find((task) => task.id === id);
}

function boardMovesOf(id) {
  const task = boardTask(id);
  if (!task) return null;
  const waits = needs();
  // Of several matters of one task the last one stands, as on its card.
  return GoWorkerLogic.boardMoves(task, waits ? waits.items.findLast((item) => item.task_id === id) ?? null : undefined);
}

// boardTaskAt is the task of the card that holds a node, or "". The tasks that wait to start have rows of
// their own above the board.
function boardTaskAt(node) {
  const card = node?.closest?.("#work-board [data-task], #start-waiting .start-row");
  return card?.dataset.task ?? card?.dataset.key ?? "";
}

function boardCardOf(id) {
  return $("work-board").querySelector(`[data-task="${CSS.escape(id)}"]`) ?? $("start-waiting").querySelector(`.start-row[data-key="${CSS.escape(id)}"]`);
}

function boardCardButton(id) {
  const card = boardCardOf(id);
  return card?.querySelector("button.board-card-title, .start-title") ?? card;
}

function focusBoardCard(id) {
  boardCardButton(id)?.focus({ preventScroll: true });
}

function sayOnBoard(task, words) {
  $("selection-announcement").textContent = `${taskTitle(task)}: ${words}`;
}

// markBoard puts on the drawn board what the moves add to it. It writes only what differs, because the
// observer that calls it sees its changes too.
function markBoard() {
  const dragged = boardHeld?.ghost ? boardHeld.id : "";
  const moves = dragged ? boardMovesOf(dragged) : null;
  if (dragged && !moves) {
    letGoBoardCard();
    return;
  }
  const board = $("work-board");
  markClass(board, "is-moving", Boolean(dragged));
  for (const column of board.querySelectorAll(".board-column")) markBoardColumn(column, moves);
  for (const card of [...board.querySelectorAll("[data-task]"), ...$("start-waiting").querySelectorAll(".start-row")]) markBoardCard(card, dragged);
  if (boardMenu && JSON.stringify(boardMovesOf(boardMenu.id)) !== boardMenu.shown) closeBoardMenu(true);
  if (boardFocus && selectedTaskId === null && [null, document.body].includes(document.activeElement)) focusBoardCard(boardFocus);
  boardWatcher?.takeRecords();
}

function markClass(node, name, on) {
  if (node.classList.contains(name) !== on) node.classList.toggle(name, on);
}

function markBoardColumn(column, moves) {
  const name = boardColumnName(column);
  const move = moves?.[name];
  const over = Boolean(move) && boardHeld.over === name;
  markClass(column, "is-home", Boolean(moves) && !move);
  markClass(column, "is-target", Boolean(move?.action));
  markClass(column, "is-closed", Boolean(move?.refused));
  markClass(column, "is-over", over);
  const zone = column.querySelector(".board-drop");
  if (!zone) return;
  const words = !move ? "" : move.refused ? t(`board.move.no.${move.refused}`) : over ? dropWords(move) : t(`board.move.do.${move.action}`);
  if (zone.textContent === words) return;
  const nodes = words ? [element("span", "", words)] : [];
  if (move?.action) nodes.unshift(icon(boardMoveIcons[move.action] ?? "start"));
  patchChildren(zone, nodes);
}

function dropWords({ action }) {
  const verb = t(`board.move.do.${action}`).replace("…", "");
  return t("board.move.drop", { verb: verb.charAt(0).toLowerCase() + verb.slice(1) });
}

function markBoardCard(card, dragged) {
  const id = boardTaskAt(card);
  markClass(card, "is-held", id === dragged);
  markClass(card, "is-sending", boardSending.has(id));
  const more = card.querySelector(".board-card-menu");
  const expanded = String(boardMenu?.id === id);
  if (more && more.getAttribute("aria-expanded") !== expanded) more.setAttribute("aria-expanded", expanded);
  if (boardFailures.has(id) && boardFailures.get(id).status !== GoWorkerLogic.taskStatus(boardTask(id))) boardFailures.delete(id);
  const why = boardFailures.get(id)?.why ?? "";
  const note = card.querySelector(".board-card-error");
  if (note?.textContent === why) return;
  note?.remove();
  if (why) card.append(element("p", "board-card-error", why));
}

function boardColumnName(column) {
  return boardMoveColumns.find((name) => column?.classList.contains(`board-${name}`)) ?? "";
}

// watchBoard starts to mark what each redraw draws again. The first move, or the first focus, needs it.
function watchBoard() {
  if (boardWatcher) return;
  boardWatcher = new MutationObserver(markBoard);
  for (const id of ["work-board", "start-waiting"]) {
    boardWatcher.observe($(id), { childList: true, subtree: true, attributes: true, attributeFilter: ["class", "aria-expanded"] });
  }
}

// Dragging.

function pressBoardCard(event) {
  if (event.button !== 0 || !event.isPrimary || event.ctrlKey || boardHeld?.ghost) return;
  letGoBoardCard();
  const id = boardTaskAt(event.target);
  if (!id || boardSending.has(id) || event.target.closest(".board-card-menu, .start-actions")) return;
  const { pointerId: pointer, clientX: x, clientY: y, target } = event;
  boardHeld = { id, pointer, x, y, fromX: x, fromY: y, target, touch: event.pointerType !== "mouse", ghost: null, over: null, frame: 0 };
  if (!boardHeld.touch) return;
  boardHeld.timer = setTimeout(liftBoardCard, boardHoldMs);
  // The touch goes on at this node even when a redraw takes it away.
  target.addEventListener("touchmove", keepPageStill, { passive: false });
}

function keepPageStill(event) {
  if (boardHeld?.ghost) event.preventDefault();
}

function moveBoardPointer(event) {
  const held = boardHeld;
  if (held?.pointer !== event.pointerId) return;
  // The button went up outside the window.
  if (event.type === "pointermove" && !held.touch && !(event.buttons & 1)) {
    letGoBoardCard();
    return;
  }
  held.x = event.clientX;
  held.y = event.clientY;
  if (held.ghost) {
    followBoardPointer();
    return;
  }
  const far = Math.hypot(held.x - held.fromX, held.y - held.fromY);
  if (held.touch && far > boardHoldSlack) letGoBoardCard();
  else if (!held.touch && far >= boardDragStart) liftBoardCard();
}

function liftBoardCard() {
  const held = boardHeld;
  const card = held && boardCardOf(held.id);
  const task = card && boardTask(held.id);
  if (!task) {
    letGoBoardCard();
    return;
  }
  closeBoardMenu();
  watchBoard();
  boardFailures.delete(held.id);
  boardEatsClick = true;
  const box = card.getBoundingClientRect();
  held.offsetX = held.fromX - box.left;
  held.offsetY = held.fromY - box.top;
  held.ghost = boardGhost(card, task);
  held.ghost.style.pointerEvents = "none";
  held.ghost.style.width = `${box.width}px`;
  document.body.append(held.ghost);
  // The board gets the rest of the gesture: a redraw may take the card away.
  try {
    $("work-board").setPointerCapture(held.pointer);
  } catch {
    // The pointer went up meanwhile, and its event ends the drag.
  }
  followBoardPointer();
}

// boardGhost is the copy of a card that follows the pointer. Nobody reads it or reaches it.
function boardGhost(card, task) {
  const drawn = card.matches("[data-task]");
  const ghost = drawn ? card.cloneNode(true) : element("article", "board-card");
  if (!drawn) ghost.append(element("strong", "board-card-title", taskTitle(task)));
  ghost.classList.add("board-ghost");
  ghost.removeAttribute("data-task");
  ghost.setAttribute("aria-hidden", "true");
  ghost.inert = true;
  return ghost;
}

function followBoardPointer() {
  const held = boardHeld;
  place(held.ghost, held.x - held.offsetX, held.y - held.offsetY);
  const over = boardColumnName(document.elementFromPoint(held.x, held.y)?.closest("#work-board .board-column"));
  if (over !== held.over) {
    held.over = over;
    markBoard();
  }
  if (boardHeld === held) scrollAtEdge(held);
}

// scrollAtEdge moves the page while the pointer stays near its top or its bottom.
function scrollAtEdge(held) {
  const below = window.innerHeight - held.y;
  const by = held.y < boardScrollEdge ? held.y - boardScrollEdge : below < boardScrollEdge ? boardScrollEdge - below : 0;
  if (!by || held.frame) return;
  held.frame = requestAnimationFrame(() => {
    held.frame = 0;
    if (boardHeld !== held) return;
    const before = window.scrollY;
    window.scrollBy({ top: by / 4, behavior: "instant" });
    if (window.scrollY !== before) followBoardPointer();
  });
}

function releaseBoardCard(event) {
  if (boardHeld?.pointer !== event.pointerId) return;
  if (!boardHeld.ghost) {
    letGoBoardCard();
    return;
  }
  moveBoardPointer(event);
  if (!boardHeld) return;
  const { id, over } = boardHeld;
  // A question takes the person away from the board, so the copy has nowhere to go back to.
  letGoBoardCard(!(boardMovesOf(id)?.[over]?.action in boardVisits));
  focusBoardCard(id);
  if (over) makeBoardMove(id, over);
}

function letGoBoardCard(returns = true) {
  const held = boardHeld;
  if (!held) return;
  boardHeld = null;
  clearTimeout(held.timer);
  held.target.removeEventListener("touchmove", keepPageStill);
  if (!held.ghost) return;
  cancelAnimationFrame(held.frame);
  markBoard();
  returnGhost(held.ghost, returns && boardCardOf(held.id));
}

// returnGhost takes the copy back to its card, at once for who asked for less movement.
function returnGhost(ghost, card) {
  if (!card || calmMotion() || !ghost.animate) {
    ghost.remove();
    return;
  }
  const { left, top } = card.getBoundingClientRect();
  const flight = ghost.animate([{ left: ghost.style.left, top: ghost.style.top }, { left: `${left}px`, top: `${top}px` }], { duration: 160, easing: "ease-out" });
  flight.onfinish = flight.oncancel = () => ghost.remove();
}

// The keyboard.

function boardCardKeys(event) {
  if (event.metaKey || event.ctrlKey || event.altKey || event.defaultPrevented) return;
  const id = boardTaskAt(event.target);
  if (!id || event.target.closest(".start-actions")) return;
  const more = event.target.closest(".board-card-menu");
  if (event.key.toLowerCase() === "m" || (event.key === " " && !more)) {
    event.preventDefault();
    if (!event.repeat) openBoardMenu(id, more);
    return;
  }
  const next = boardNeighbour(id, event.key);
  if (!next) return;
  event.preventDefault();
  boardCardButton(next).focus();
}

// boardNeighbour is the task that an arrow goes to: up and down in a column, and across to the nearest
// column with cards.
function boardNeighbour(id, key) {
  const [across, along] = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[key] ?? [];
  if (across === undefined) return "";
  const columns = [...$("work-board").querySelectorAll(".board-column")]
    .map((column) => [...column.querySelectorAll("[data-task]")].filter((card) => card.offsetParent !== null).map((card) => card.dataset.task))
    .filter((ids) => ids.length);
  const at = columns.findIndex((ids) => ids.includes(id));
  const column = columns[at + across];
  if (at < 0 || !column) return "";
  const row = columns[at].indexOf(id) + along;
  return column[across ? Math.min(row, column.length - 1) : row] ?? "";
}

// The menu.

// openBoardMenu shows the moves of a card. more is its "⋯" button, when that opened the menu.
function openBoardMenu(id, more) {
  const again = boardMenu?.id === id;
  closeBoardMenu(again);
  const task = boardTask(id);
  if (again || !task || boardSending.has(id)) return;
  watchBoard();
  boardFailures.delete(id);
  const moves = boardMovesOf(id);
  const names = boardMoveColumns.filter((name) => moves[name]?.action);
  const menu = element("div", "board-menu");
  menu.tabIndex = -1;
  menu.setAttribute("role", "menu");
  menu.setAttribute("aria-label", `${t("board.move.to")}: ${taskTitle(task)}`);
  menu.append(element("small", "", t(names.length ? "board.move.to" : "board.move.none")));
  for (const name of names) {
    const move = moves[name];
    const item = boardMenuItem(t(`work.board.${name}`), () => makeBoardMove(id, name, move));
    item.append(element("span", "", t(`board.move.do.${move.action}`)));
    // The page of a task opens without the daemon.
    if (move.action in boardSends) needsDaemon(item);
    menu.append(item);
  }
  if (moves.end) {
    const end = boardMenuItem(t(moves.end === "reject" ? "start.reject" : "task.cancel"), () => endBoardTask(id, moves.end));
    end.className = "is-danger";
    if (moves.end === "cancel") needsDaemon(end);
    menu.append(element("hr"), end);
  }
  menu.addEventListener("keydown", boardMenuKeys);
  // The Space that opened the menu goes up on its first entry, and must not pick it.
  menu.addEventListener("keyup", (event) => {
    if (event.key === " " && !boardMenu?.space) event.preventDefault();
  });
  boardMenu = { id, node: menu, more: Boolean(more), shown: JSON.stringify(moves) };
  document.body.append(menu);
  placeBoardMenu(menu, (more ?? boardCardOf(id)).getBoundingClientRect());
  (menu.querySelector("button:enabled") ?? menu).focus({ preventScroll: true });
  markBoard();
}

function boardMenuItem(words, run) {
  const item = element("button", "", words);
  item.type = "button";
  item.tabIndex = -1;
  item.setAttribute("role", "menuitem");
  item.onclick = () => {
    closeBoardMenu(true);
    run();
  };
  return item;
}

function needsDaemon(button) {
  button.dataset.needsDaemon = "";
  button.disabled = !daemonLive();
}

// placeBoardMenu puts the menu under its card or button, or above when there is no room, and lets it
// scroll with the page.
function placeBoardMenu(menu, box) {
  menu.style.position = "absolute";
  const { width, height } = menu.getBoundingClientRect();
  const left = Math.max(8, Math.min(box.right - width, window.innerWidth - width - 8));
  const below = box.bottom + 4;
  const top = below + height > window.innerHeight ? Math.max(8, box.top - height - 4) : below;
  place(menu, left + window.scrollX, top + window.scrollY);
}

function closeBoardMenu(focus = false) {
  if (!boardMenu) return;
  const { id, node, more } = boardMenu;
  boardMenu = null;
  node.remove();
  if (focus) (more && boardCardOf(id)?.querySelector(".board-card-menu") || boardCardButton(id))?.focus({ preventScroll: true });
  markBoard();
}

function boardMenuKeys(event) {
  boardMenu.space = event.key === " ";
  if (event.key === "Escape" || event.key === "Tab") {
    event.preventDefault();
    event.stopPropagation();
    closeBoardMenu(true);
    return;
  }
  const items = [...boardMenu.node.querySelectorAll("button:enabled")];
  const at = items.indexOf(document.activeElement);
  const next = { ArrowDown: at + 1, ArrowUp: Math.max(at, 0) - 1, Home: 0, End: -1 }[event.key];
  if (next === undefined) return;
  event.preventDefault();
  items.at(next % items.length)?.focus();
}

// The actions.

// makeBoardMove takes a task to a column. shown is the move that a person picked, which may be gone.
function makeBoardMove(id, name, shown) {
  const task = boardTask(id);
  const move = boardMovesOf(id)?.[name];
  if (!task || (!move && !shown)) return;
  if (shown && shown.action !== move?.action) sayOnBoard(task, t("board.move.changed"));
  else if (move.refused) sayOnBoard(task, t(`board.move.no.${move.refused}`));
  else if (move.action in boardSends) void sendFromBoard(task, () => boardSends[move.action](task, move));
  else boardVisits[move.action](task);
}

// boardSends are the moves that the daemon does at once.
const boardSends = {
  start: (task) => sendStart(task, "approve"),
  retry: ({ id }) => sendAction(`./tasks/${encodeURIComponent(id)}/retry`, undefined,
    (next) => t(next?.deduplicated ? "board.move.already" : "task.retried", { id: next?.id ?? id })),
  recover: ({ id }) => sendAction(`./tasks/${encodeURIComponent(id)}/recovery/retry`, undefined, t("recovery.done_retry", { id })),
  resolve: ({ id }, { of }) => resolveDelivery(of ?? id),
};

// boardVisits are the moves that a person answers first, each at the question that the window has for it.
const boardVisits = {
  open: ({ id, reason }) => (["decision_needed", "answer_needed"].includes(reason) ? openQuestion : openTask)(id),
  approve: ({ id }) => visitDecision(id, "approve"),
  changes: ({ id }) => visitDecision(id, "changes"),
  deliver: ({ id }) => visitDelivery(id),
  redeliver: ({ id }) => visitDelivery(id),
  handle: ({ id }) => openHandleDialog(id, boardCardButton(id)),
  keep: ({ id }) => visitRecovery(id),
};

function visitDecision(id, mode) {
  openTask(id);
  openDecisionMode(mode);
}

// visitDelivery opens the question before a delivery. Its branch comes with the detail of the task.
async function visitDelivery(id) {
  openTask(id);
  await loadTaskSteps(id);
  const open = $("deliver-button");
  if (activeTab === "work" && selectedTaskId === id && !open.hidden && $("deliver-confirm").hidden) open.click();
}

// visitRecovery asks to keep the work of an interrupted task, in the notice that lists it.
function visitRecovery(id) {
  pendingRecoveryConfirm = { id, action: "keep" };
  renderRecoveryBanner(currentSnapshot);
  $("recovery-list").querySelector(".recovery-confirm button")?.focus();
}

// endBoardTask cancels or rejects a task, with the questions that its page or its row has.
function endBoardTask(id, end) {
  const task = boardTask(id);
  if (!task) return;
  if (end === "reject" && waitsToStart(task)) {
    startRejecting = id;
    startRejectFocus = true;
    renderBoard();
  } else if (end === "reject") {
    visitDecision(id, "reject");
  } else if (GoWorkerLogic.stoppedWith(task, sentBatchesOf, cancellableStatuses).length) {
    openTask(id);
    $("cancel-task-button").click();
  } else {
    void sendFromBoard(task, () => sendAction(`./tasks/${encodeURIComponent(id)}/cancel`, undefined, t("task.cancel_requested", { id })));
  }
}

// sendFromBoard sends an action and marks its card until the window has read the new state. What went
// wrong stays on the card.
async function sendFromBoard(task, send) {
  const { id } = task;
  if (boardSending.has(id)) return;
  watchBoard();
  boardSending.add(id);
  boardFailures.delete(id);
  setFeedback("");
  sayOnBoard(task, t("board.move.sending"));
  markBoard();
  try {
    await send();
    // The actions of the window say their errors there.
    const feedback = $("action-feedback");
    if (!feedback.hidden && feedback.classList.contains("tone-red")) {
      boardFailures.set(id, { why: feedback.textContent, status: GoWorkerLogic.taskStatus(task) });
    }
    await refreshState();
    await loadInbox();
  } finally {
    boardSending.delete(id);
    markBoard();
  }
}

for (const id of ["work-board", "start-waiting"]) {
  $(id).addEventListener("pointerdown", pressBoardCard);
  $(id).addEventListener("keydown", boardCardKeys);
  $(id).addEventListener("selectstart", (event) => {
    if (boardHeld) event.preventDefault();
  });
}
$("work-board").addEventListener("click", (event) => {
  const more = event.target.closest(".board-card-menu");
  if (more) openBoardMenu(boardTaskAt(more), more);
});
document.addEventListener("pointermove", moveBoardPointer);
document.addEventListener("pointerup", releaseBoardCard);
document.addEventListener("pointercancel", (event) => {
  if (boardHeld?.pointer === event.pointerId) letGoBoardCard();
});
document.addEventListener("contextmenu", (event) => {
  if (boardHeld?.touch || boardHeld?.ghost) event.preventDefault();
});
document.addEventListener("pointerdown", ({ target }) => {
  boardEatsClick = false;
  if (!boardTaskAt(target) && !target.closest?.(".board-menu")) boardFocus = "";
  if (boardMenu && !boardMenu.node.contains(target) && !target.closest?.(".board-card-menu")) closeBoardMenu();
}, true);
// The button that a drag began on must not open its task. The keyboard clicks without a detail.
document.addEventListener("click", (event) => {
  if (!boardEatsClick || !event.detail) return;
  boardEatsClick = false;
  event.preventDefault();
  event.stopPropagation();
}, true);
// While a card is in the hand, the keys belong to the drag.
document.addEventListener("keydown", (event) => {
  if (!boardHeld?.ghost) return;
  event.preventDefault();
  event.stopPropagation();
  if (event.key === "Escape") letGoBoardCard();
}, true);
document.addEventListener("focusin", ({ target }) => {
  if (target.closest?.(".board-menu")) return;
  boardFocus = boardTaskAt(target);
  if (boardFocus) watchBoard();
});
window.addEventListener("blur", () => letGoBoardCard());
window.addEventListener("resize", () => closeBoardMenu());
