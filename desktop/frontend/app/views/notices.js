"use strict";

function initNotices() {
  const drawer = $("notices");
  for (const id of ["bell", "attention-open", "attention-all"]) $(id).onclick = openNotices;
  $("notices-close").onclick = () => drawer.close();
  drawer.onclick = (event) => {
    if (event.target === drawer && event.clientX < drawer.getBoundingClientRect().left) drawer.close();
  };
  drawer.oncancel = (event) => {
    event.preventDefault();
    drawer.close();
    $("bell").focus({ preventScroll: true });
  };
  drawer.onclose = () => {
    const undo = $("undo-notice");
    if (undo && drawer.contains(undo)) document.body.append(undo);
    for (const menu of drawer.querySelectorAll(".card-menu[open]")) menu.open = false;
    if (document.activeElement === document.body) $("bell").focus();
  };
  for (const node of [$("attention-list"), $("notices-body")]) {
    node.onpointerleave = cockpitSoon;
    node.addEventListener("focusout", (event) => {
      const menu = event.target.closest(".card-menu[open]");
      if (menu && !menu.contains(event.relatedTarget)) menu.open = false;
      cockpitSoon();
    });
  }
}

function openNotices() {
  if ($("notices").open) return;
  $("bell").focus({ preventScroll: true });
  $("notices").showModal();
  if (currentSnapshot) renderCockpit(true);
  else renderNotices(currentAttention(), true);
  $("notices-body").scrollTop = 0;
  if ($("undo-notice")) $("notices").append($("undo-notice"));
}

function listBusy(node) {
  const busy = ".matter-list:hover, .matter-list:focus-within, .card-menu[open]";
  return node.matches(busy) || !!node.querySelector(busy);
}

function noticeButton(key, run, style = "action-button") {
  const button = element("button", style, t(key));
  button.type = "button";
  button.onclick = run;
  return button;
}

function noticeAction(row, primary) {
  const { item, kind, taskId } = row;
  const resolve = kind === "delivery" && item.conflicts?.length;
  const label = resolve ? "resolve.send" : {
    decision_needed: "paths.choose", ready: "cockpit.alert.see_work", trigger: "cockpit.alert.trigger_open",
    login_required: "needs.do.login", failed: "cockpit.alert.see_failure", delivery: "needs.do.delivery",
    config_changed: "notices.continue", start_approval: "start.review",
  }[kind] ?? (row.decision ? "cockpit.alert.review" : "cockpit.alert.see_failure");
  const button = noticeButton(label, () => {
    if (resolve) return resolveDelivery(taskId, item.integration?.into);
    $("notices").close();
    if (kind === "trigger") return showTrigger(item.workflow, item.trigger_id);
    if (kind === "decision_needed") return openQuestion(taskId);
    openTask(taskId);
  }, primary ? "action-button action-primary" : "action-button");
  button.setAttribute("aria-label", t(label) + " · " + row.title);
  if (resolve) button.dataset.into = item.integration?.into ?? "";
  if (resolve || kind === "trigger" || !currentSnapshot.tasks.some((task) => task.id === taskId)) {
    button.dataset.needsDaemon = "";
    button.disabled = !daemonLive();
  }
  return button;
}

function editNotices(button, rows, action, hours) {
  const group = button.closest("section, details.notice-group");
  const next = button.closest("li")?.nextElementSibling;
  const heading = group.querySelector("h3, summary");
  const nextGroup = group.nextElementSibling;
  changeAttention(rows, action, hours);
  const fallback = $("notices").open ? $("notices-title") : $("attention-heading");
  const target = next?.isConnected ? next.querySelector("button") : heading.isConnected ? heading
    : nextGroup?.isConnected && nextGroup.querySelector("h3, summary");
  (target || fallback).focus();
}

function matterMenu(row) {
  const menu = element("details", "card-menu");
  const summary = element("summary", "icon-button", "⋯");
  summary.setAttribute("aria-label", t("notices.actions", { title: row.title }));
  const items = element("div", "card-menu-items");
  if (row.print) {
    items.append(element("small", "", t("notices.action.later")));
    for (const [key, hours] of [["notices.later.1h", 1], ["notices.later.4h", 4], ["notices.later.tomorrow", 0]]) {
      items.append(noticeButton(key, (event) => editNotices(event.currentTarget, [row], "later", hours), "card-menu-item"));
    }
    if (!row.decision) items.append(noticeButton("notices.action.dismiss", (event) => editNotices(event.currentTarget, [row], "dismiss"), "card-menu-item"));
  }
  const task = currentSnapshot.tasks.find(({ id }) => id === row.taskId);
  const canHandle = GoWorkerLogic.canHandle({ ...row.item, ...task, integration: task?.integration ?? row.item.integration });
  if (row.kind === "ready" || (["failed", "interrupted", "delivery"].includes(row.kind) && canHandle)) {
    const handle = noticeButton("task.handle", (event) => {
      const opener = event.currentTarget.closest("details").firstChild;
      openHandleDialog(row.taskId, opener);
    }, "card-menu-item");
    handle.dataset.needsDaemon = "";
    handle.disabled = !daemonLive();
    summary.dataset.handleKey = "notice-" + row.taskId;
    items.append(handle);
  }
  if (!items.children.length) return null;
  menu.append(summary, items);
  menu.ontoggle = () => { if (menu.open) items.scrollIntoView({ block: "nearest" }); };
  menu.onkeydown = (event) => {
    const node = event.currentTarget;
    if (event.key === "Escape" && node.open) {
      event.preventDefault();
      node.open = false;
      node.firstChild.focus();
    }
    if (!["ArrowDown", "ArrowUp"].includes(event.key)) return;
    event.preventDefault();
    node.open = true;
    const buttons = [...node.querySelectorAll("button:enabled")];
    const index = buttons.indexOf(event.target);
    const next = event.key === "ArrowDown" ? index + 1 : Math.max(index, 0) - 1;
    buttons[(next + buttons.length) % buttons.length]?.focus();
  };
  return menu;
}

function matterRow(row, primary = false) {
  const { kind, item, decision, title, since, until } = row;
  const good = kind === "ready";
  const li = element("li", "matter tone-" + (decision ? "amber" : good ? "green" : "red"));
  li.dataset.key = row.key + "/" + row.print;
  const glyph = element("strong", "matter-mark", decision ? "!" : good ? "✓" : "×");
  glyph.setAttribute("aria-hidden", "true");
  const copy = element("div", "matter-copy");
  const line = element("div", "matter-title");
  if (row.changed) line.append(element("small", "changed", t("notices.changed")));
  line.append(element("strong", "", t(`notices.verb.${kind}`)), element("span", "", title));
  line.title = title;
  const risk = GoWorkerLogic.riskEntries(item.risk)[0];
  const reason = risk ? risk.params?.reasons || GoWorkerLogic.autonomyText(risk, t)
    : kind === "trigger" ? triggerErrorWords(item.reason)
    : kind === "decision_needed" ? t("task.reason_code.decision_needed")
    : kind === "login_required" || kind === "config_changed" ? t(`task.banner.paused_${kind}`)
    : (item.conflicts ?? []).join(", ") ||
      (item.reason && item.kind !== "paused" && reasonText(item.reason)) || item.into || item.project || "";
  const detail = element("small", "", until ? t("notices.returns", { time: formatDate(until) }) : GoWorkerLogic.firstLine(reason));
  detail.title = detail.textContent;
  copy.append(line, detail);
  li.append(glyph, copy, element("small", "numeric", since ? ageText(Math.max(0, cockpitTime() - since)) : ""), noticeAction(row, primary));
  const menu = matterMenu(row);
  if (menu) li.append(menu);
  return li;
}

function historyRow(row) {
  const li = element("li", "matter-history");
  li.dataset.key = row.key || row.taskId + "/" + row.at;
  const text = element("div", "matter-copy");
  text.append(element("span", "", row.title), element("small", "", [t(`notices.outcome.${row.outcome ?? "dismissed"}`), formatDate(row.at)].join(" · ")));
  li.append(text);
  if (!row.outcome) li.append(noticeButton("notices.show_again", (event) => editNotices(event.currentTarget, [row], "show"), "text-button"));
  if (row.taskId) {
    const record = noticeButton("notices.record", () => { $("notices").close(); openTask(row.taskId); }, "text-button");
    if (!currentSnapshot?.tasks.some((task) => task.id === row.taskId)) {
      record.dataset.needsDaemon = "";
      record.disabled = !daemonLive();
    }
    li.append(record);
  }
  return li;
}

function renderNotices({ decisions, later, notices, dismissed }, force) {
  const body = $("notices-body");
  $("notices-update").hidden = daemonLive() || !currentSnapshot?.at;
  if (currentSnapshot?.at && !daemonLive()) $("notices-update").textContent = t("cabin.last_update", { time: clockTime(currentSnapshot.at) });
  if (!force && listBusy(body)) return;
  const groups = [];
  const add = (name, rows, folded = false) => {
    if (!rows.length) return;
    const group = element(folded ? "details" : "section", "notice-group");
    group.dataset.key = name;
    if (folded) group.open = !!body.querySelector(`[data-key="${name}"][open]`);
    const head = element(folded ? "summary" : "h3", "cockpit-label", t(`notices.${name}`) + " · " + formatNumber(rows.length));
    if (!folded) head.tabIndex = -1;
    if (name === "ready" && rows.every((row) => row.print)) {
      const dismiss = noticeButton("notices.dismiss_all", (event) => editNotices(event.currentTarget, rows, "dismiss"), "text-button");
      dismiss.dataset.key = JSON.stringify(rows.map((row) => [row.key, row.print]));
      head.append(dismiss);
    }
    const list = element("ul", "matter-list");
    list.append(...rows.map((row, i) => name === "history" ? historyRow(row) : matterRow(row, name === "decide" && i === 0)));
    group.append(head, list);
    groups.push(group);
  };
  add("decide", decisions.filter((row) => !row.until));
  add("failures", notices.filter((row) => row.kind !== "ready"));
  add("ready", notices.filter((row) => row.kind === "ready"));
  add("later", later, true);
  if (!groups.length) {
    const empty = element("div", "notice-empty", currentInbox ? "✓ " + t("notices.empty") : t("load.connecting"));
    if (nextNotice) empty.append(element("small", "", nextNotice));
    groups.push(empty);
  }
  const history = [...dismissed, ...closedMatters].filter((row) => Date.now() - row.at <= historySpan);
  add("history", history.sort((a, b) => b.at - a.at).slice(0, 50), true);
  patchChildren(body, groups);
}

function offerNoticeUndo(rows) {
  $("undo-notice")?.remove();
  const toast = element("div", "undo-notice", rows.length === 1 ? t("notices.dismissed") : tn("notices.bulk", { count: rows.length }));
  toast.id = "undo-notice";
  const undo = noticeButton("notices.undo", () => {
    clearTimeout(timer);
    toast.remove();
    changeAttention(rows, "show");
    ($("notices").open ? $("notices-title") : $("attention-heading")).focus();
  }, "text-button");
  toast.append(undo);
  ($("notices").open ? $("notices") : document.body).append(toast);
  let timer, started, left = 10000;
  function resume() {
    if (!toast.isConnected || toast.matches(":hover, :focus-within") || timer) return;
    started = Date.now();
    timer = setTimeout(() => toast.remove(), left);
  }
  function pause() {
    if (!timer) return;
    clearTimeout(timer);
    timer = null;
    left -= Date.now() - started;
  }
  for (const type of ["pointerenter", "focusin"]) toast.addEventListener(type, pause);
  for (const type of ["pointerleave", "focusout"]) toast.addEventListener(type, () => setTimeout(resume));
  resume();
}
