"use strict";

const attentionKey = "goworker.attention.v1";
const historySpan = 7 * 86400000;
let seenMatters = new Map();
let closedMatters = [];
let storageFailed = false;

function savedAttention() {
  try {
    const saved = JSON.parse(localStorage.getItem(attentionKey) || "{}");
    if (!saved || Array.isArray(saved) || typeof saved !== "object") return {};
    return saved;
  } catch {
    return {};
  }
}

function saveAttention(saved) {
  try {
    localStorage.setItem(attentionKey, JSON.stringify(saved));
    storageFailed = false;
    return true;
  } catch {
    storageFailed = true;
    return false;
  }
}

function currentAttention(stored = savedAttention()) {
  return GoWorkerLogic.attention({
    inbox: currentInbox, tasks: currentSnapshot?.tasks, eventsByTask: taskEvents,
    stored: storageFailed ? {} : stored, nowMs: Date.now(),
  });
}

function reminderEnabled(row) {
  const kind = row.item.kind === "approval" ? "approval" : row.decision ? "pause" : row.kind === "ready" ? "mission" : "failure";
  return notifyChoice[kind];
}

function reminder(row) {
  if (!reminderEnabled(row) || globalThis.Notification?.permission !== "granted") return;
  try {
    const notice = new Notification(t("notices.title"), { body: row.title, tag: row.key });
    notice.onclick = () => { window.focus(); openNotices(); };
  } catch {
    // Some embedded browsers expose Notification but cannot display one.
  }
}

// Keep the time the matter disappeared separate from the time it was dismissed.
// A task can stay in the inbox for months.
function refreshAttention() {
  const saved = savedAttention();
  let matters = currentAttention(saved);
  if (!currentInbox) return matters;
  const { decisions, notices, later, dismissed } = matters;
  const rows = [...decisions, ...notices, ...later, ...dismissed];
  const present = new Map(rows.map((row) => [row.key, row]));
  const now = Date.now();
  let dirty = false;
  for (const [key, record] of Object.entries(saved)) {
    if (!record || typeof record !== "object") {
      delete saved[key];
      dirty = true;
    } else if (present.has(key)) {
      if (record.action === "closed" || record.gone) {
        delete saved[key];
        dirty = true;
      }
    } else if (record.action !== "closed" && !record.gone) {
      record.gone = now;
      dirty = true;
    } else if (now - (record.gone ?? record.at) > historySpan) {
      delete saved[key];
      dirty = true;
    }
  }
  for (const [key, row] of seenMatters) {
    if (present.has(key)) continue;
    const event = taskEvents.get(row.taskId)?.findLast(({ kind }) =>
      ["approval_approved", "approval_rejected", "delivered", "failed", "handled", "cancelled", "resumed"].includes(kind));
    const outcome = event && row.since && Date.parse(event.at) > row.since ? event.kind : "closed";
    saved[key] = { action: "closed", print: row.print, at: now, until: null, taskId: row.taskId, title: row.title, outcome };
    dirty = true;
  }
  const fresh = decisions.find((row) => !seenMatters.has(row.key) || (row.print && seenMatters.get(row.key).print !== row.print));
  if (fresh) $("notice-announcement").textContent = t("notices.decide") + " · " + fresh.title;
  seenMatters = present;
  for (const row of present.values()) {
    if (!row.returned) continue;
    delete saved[row.key];
    dirty = true;
    reminder(row);
  }
  const closed = Object.entries(saved).filter(([, entry]) => entry?.action === "closed" && entry.title && Number.isFinite(entry.at));
  closed.sort(([, a], [, b]) => b.at - a.at);
  closedMatters = closed.slice(0, 50).map(([key, entry]) => ({ ...entry, key }));
  for (const [key] of closed.slice(50)) {
    delete saved[key];
    dirty = true;
  }
  if (dirty && !saveAttention(saved)) matters = currentAttention();
  const count = matters.decisions.length;
  const badge = $("bell-count");
  badge.hidden = !count && !matters.notices.length;
  badge.classList.toggle("is-dot", !count);
  badge.textContent = count ? formatNumber(count) : "";
  if (!count && !badge.hidden) badge.append(element("span", "sr-only", t("notices.new")));
  $("tab-work-count").hidden = !count;
  $("tab-work-count").textContent = count ? formatNumber(count) : "";
  $("tab-work-words").textContent = count ? tn("needs.words", { count, n: formatNumber(count) }) : "";
  return matters;
}

function changeAttention(rows, action, hours) {
  const saved = savedAttention();
  const at = Date.now();
  const until = action === "later" ? GoWorkerLogic.returnTime(hours, at) : null;
  const changed = [];
  for (const row of rows) {
    if (!row.print || (row.decision && action === "dismiss")) continue;
    if (action === "show") delete saved[row.key];
    else saved[row.key] = { action, print: row.print, at, until };
    changed.push(row);
  }
  if (!changed.length || !saveAttention(saved)) setFeedback(t("notices.unsaved"), "amber");
  else if (action === "dismiss") offerNoticeUndo(changed);
  else if (action === "later" && reminderEnabled(changed[0]) && globalThis.Notification?.permission === "default") {
    void Notification.requestPermission()?.catch(() => {});
  }
  renderCockpit(true);
}

const decisionLimit = 5;
const approvalChanges = new Map();

function rememberApprovalChanges({ approval, files }) {
  if (!files?.length) return;
  const { added, removed } = GoWorkerLogic.parseDiff(files.map(({ patch }) => patch).join("\n"));
  approvalChanges.set(approval.id, { hash: approval.hash, count: files.length, added, removed });
  if (approvalChanges.size > 20) approvalChanges.delete(approvalChanges.keys().next().value);
}

function approvalFacts(row) {
  const approval = currentSnapshot.approvals?.find(({ id, hash }) => id === row.item.approval_id && hash === row.item.hash);
  const task = currentSnapshot.tasks.find(({ id }) => id === row.taskId);
  const reviewer = GoWorkerLogic.approvalReviewer(task, approval ?? row.item, currentSnapshot.workflows, taskEvents.get(row.taskId) ?? []);
  const changes = approvalChanges.get(row.item.approval_id);
  return [
    approval?.action && actionName(approval.action.name),
    reviewer && t("cockpit.decision.reviewed", { reviewer }),
    changes && changes.hash === row.item.hash && tn("review.files", changes),
  ].filter(Boolean).join(" · ");
}

function cockpitDecisions({ decisions, notices }) {
  const ready = notices.filter(({ kind }) => kind === "ready");
  const rows = [
    ...decisions.filter(({ until }) => !until),
    ...notices.filter(({ kind }) => kind !== "ready"),
  ];
  rows.sort((a, b) => Number(Boolean(b.item.holds)) - Number(Boolean(a.item.holds)));
  return { rows, ready, count: rows.length + Number(ready.length > 0) };
}

function visibleDecisions(rows, ready) {
  const shown = rows.slice(0, decisionLimit - Number(ready.length > 0));
  if (ready.length) shown.push(ready.length === 1 ? ready[0] : {
    ...ready[0], key: "ready", print: JSON.stringify(ready.map(({ key, print }) => [key, print])), since: null,
    title: tn("cabin.notices.ready", { count: ready.length }),
  });
  return shown;
}

// waitReason says why a matter waits for the person; work ready to deliver needs no reason.
function waitReason(row) {
  if (row.kind === "ready") return "";
  if (!row.decision) return failureWords(row);
  return matterReason(row) || t(row.kind === "approval" ? "cockpit.decision.approval" : "notices.verb." + row.kind);
}

function cockpitDecisionRow(row, first, ready) {
  const isReady = row.kind === "ready";
  const failure = !row.decision && !isReady;
  const tone = failure ? "red" : isReady ? "green" : "amber";
  const li = element("li", "cockpit-decision-row tone-" + tone);
  if (row.item.kind === "approval") li.classList.add("is-approval");
  li.dataset.key = row.key + "/" + row.print;
  const copy = element("div", "decision-copy");
  const title = element("h4", "cockpit-decision-title", row.title);
  title.title = row.title;
  copy.append(title);
  const reason = waitReason(row);
  if (row.kind === "delivery" && row.item.conflicts?.length) copy.title = row.item.conflicts.join("\n");
  if (reason) copy.append(element("p", "decision-reason", GoWorkerLogic.firstLine(reason, 240)));
  const line = failure && failureLine(row);
  if (line) copy.append(line);
  const facts = row.item.kind === "approval" ? approvalFacts(row) : "";
  if (facts) copy.append(element("p", "decision-facts numeric", facts));
  if (row.changed) copy.append(element("span", "changed", t("notices.changed")));
  const action = isReady ? noticeButton("cockpit.decision.deliver",
    () => ready.length === 1 ? openTask(ready[0].taskId) : openBoardGroup("needs", ready.map(({ taskId }) => taskId))) : noticeAction(row, first);
  if (isReady) {
    action.setAttribute("aria-label", action.textContent + " · " + row.title);
    action.dataset.key = JSON.stringify(ready.map(({ taskId }) => taskId));
  }
  if (failure) action.classList.add("action-danger");
  action.dataset.focus = li.dataset.key + "/action";
  const actions = element("div", "cockpit-decision-actions");
  actions.append(action);
  const menu = matterMenu(row, isReady ? ready : [row]);
  if (menu) {
    menu.firstChild.dataset.focus = li.dataset.key + "/menu";
    actions.append(menu);
  }
  const state = element("div", "board-row-state");
  const presentation = GoWorkerLogic.boardRowPresentation("needs", {}, isReady ? { kind: "ready" } : row.item);
  const stateNode = element("strong", "outcome tone-" + tone);
  const stateKey = { "needs.do.review": "cockpit.state.approval", "cockpit.alert.see_failure": "outcome.failed", "needs.do.delivery": "log.state.delivery_failed", "needs.do.deliver": "cockpit.state.delivery" }[presentation.textKey];
  stateNode.append(icon(presentation.icon), element("span", "", stateKey ? t(stateKey) : taskStateWords(presentation)));
  state.append(stateNode);
  if (row.since != null) state.append(element("small", "numeric", ageText(Math.max(0, cockpitTime() - row.since))));
  li.append(state, copy, actions);
  return li;
}

function calmWords(status) {
  if (!currentInbox) return [t("load.connecting"), ""];
  const next = status?.next;
  const detail = next?.task && !next.at ? t("cockpit.calm.next", { title: taskTitle(next.task) }) : "";
  return [t("cockpit.calm.clear"), detail];
}

function renderAttention(matters, status, force) {
  const { rows, ready, count } = cockpitDecisions(matters);
  const section = $("attention");
  const list = $("attention-list");
  const calm = !count;
  section.classList.toggle("is-calm", calm);
  const [heading, detail] = calm ? calmWords(status) : [t("notices.decide"), ""];
  $("attention-heading").textContent = heading;
  $("attention-next").textContent = detail;
  const newTask = $("calm-new-task");
  newTask.hidden = !calm || !currentInbox;
  newTask.disabled = !daemonLive();
  newTask.onclick = () => $("new-task-button").click();
  const all = $("attention-all");
  all.hidden = count <= decisionLimit;
  all.textContent = all.hidden ? "" : tn("cabin.see_all", { count });
  const shown = visibleDecisions(rows, ready);
  const open = list.querySelector(".card-menu[open]");
  if (!force && open && shown.some((row) => row.key + "/" + row.print === open.closest("li").dataset.key)) return;
  patchChildren(list, shown.map((row, i) => cockpitDecisionRow(row, i === 0, ready)));
}
