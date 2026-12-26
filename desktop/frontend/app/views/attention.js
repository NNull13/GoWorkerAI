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

function renderAttention({ decisions, notices, later }, force) {
  const list = $("attention-list");
  const visible = decisions.filter((row) => !row.until);
  const clear = currentInbox && !decisions.length && !notices.length && !later.length;
  const heading = $("attention-heading");
  heading.classList.toggle("cockpit-clear", !!clear);
  heading.textContent = t(clear ? "notices.empty" : "cabin.decisions");
  $("attention-later").textContent = later.length ? tn("cabin.for_later", { count: later.length }) : "";
  $("attention-all").textContent = decisions.length > 3 ? tn("cabin.see_all", { count: decisions.length }) : t("notices.all");
  // The rows are patched by key, which would close an open menu.
  if (force || !list.querySelector(".card-menu[open]")) patchChildren(list, visible.slice(0, 3).map((row, i) => matterRow(row, i === 0)));
  const ready = notices.filter((row) => row.kind === "ready").length;
  const failed = notices.length - ready;
  $("attention-summary").hidden = !notices.length;
  $("attention-totals").textContent = [
    ready && tn("cabin.notices.ready", { count: ready }),
    failed && tn("cabin.notices.failed", { count: failed }),
  ].filter(Boolean).join(" · ");
}
