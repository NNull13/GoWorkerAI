"use strict";

// The approval of the new tasks before they start: its switch and its list on the Tasks tab, and the
// question on the page of a task.

// The task whose rejection a person is writing, and whether its field takes the focus.
let startRejecting = "";
let startRejectFocus = false;

function waitsToStart(task) {
  return GoWorkerLogic.taskStatus(task) === "paused_start_approval";
}

function sendStart(task, decision, reason = "") {
  return sendAction(`./tasks/${encodeURIComponent(task.id)}/start`, { decision, reason: reason.trim() || undefined },
    t(decision === "approve" ? "start.approved" : "start.rejected", { title: taskTitle(task) }));
}

function startButton(label, action, tone = "") {
  const button = element("button", `action-button ${tone}`.trim(), t(label));
  button.type = "button";
  button.dataset.key = label;
  button.dataset.needsDaemon = "";
  button.disabled = !daemonLive();
  button.onclick = action;
  return button;
}

function redrawStart(task) {
  if (selectedTaskId === null) renderBoard();
  else renderPathPanel(task);
}

// startActions are the two answers. Rejecting asks first for a reason, which the coordinator reads.
function startActions(task) {
  const actions = element("div", "start-actions");
  const answer = async (decision, reason) => {
    if (await sendStart(task, decision, reason)) startRejecting = "";
    void refreshState();
  };
  if (startRejecting !== task.id) {
    actions.append(
      startButton("start.approve", () => answer("approve"), "action-primary"),
      startButton("start.reject", () => {
        startRejecting = task.id;
        startRejectFocus = true;
        redrawStart(task);
      }),
    );
    return actions;
  }
  const form = element("form", "start-reject");
  form.dataset.key = "reject";
  const reason = element("input");
  reason.type = "text";
  reason.maxLength = 500;
  reason.autocomplete = "off";
  reason.placeholder = t(task.parent_id ? "start.why" : "start.why_plain");
  reason.setAttribute("aria-label", reason.placeholder);
  const send = element("button", "action-button action-danger", t("start.reject"));
  send.type = "submit";
  const back = startButton("start.back", () => {
    startRejecting = "";
    redrawStart(task);
  });
  form.onsubmit = (event) => {
    event.preventDefault();
    void answer("reject", event.currentTarget.querySelector("input").value);
  };
  form.append(reason, send, back);
  actions.append(form);
  return actions;
}

function focusStartReason(node) {
  if (!startRejectFocus) return;
  startRejectFocus = false;
  node.querySelector(".start-reject input")?.focus();
}

// startQuestion fills the panel of a task that waits to start.
function startQuestion(task) {
  const title = element("h3", "decision-title", t("start.question"));
  title.id = "path-title";
  const parent = currentSnapshot?.tasks.find((item) => item.id === task.parent_id);
  const why = element("p", "path-why", parent ? t("start.from", { title: taskTitle(parent) }) : t("start.from_other"));
  // The panel has this answer once it is drawn.
  queueMicrotask(() => focusStartReason($("path-panel")));
  return [title, why, startActions(task)];
}

function startRow(task, projects) {
  const row = element("li", "start-row");
  row.dataset.key = task.id;
  const open = element("button", "text-button start-title", taskTitle(task));
  open.type = "button";
  open.onclick = () => openTask(task.id);
  const parent = currentSnapshot.tasks.find((item) => item.id === task.parent_id);
  const notes = [workflowName(task.workflow), projects > 1 && task.project, parent && t(GoWorkerLogic.parentLink(task) === "part" ? "queue.part_of" : "queue.launched_by", { title: taskTitle(parent) })];
  const text = element("div", "start-text");
  text.append(open, element("small", "", notes.filter(Boolean).join(" · ")));
  row.append(text, startActions(task));
  return row;
}

// renderStartApproval draws the switch and, while some task waits, the list to answer in one place.
function renderStartApproval(tasks) {
  const on = Boolean(currentSnapshot.hub.start_approval);
  const toggle = $("start-approval");
  if (!actionsSending.has("./start-approval")) toggle.checked = on;
  toggle.disabled = !daemonLive();
  $("start-approval-hint").textContent = t(on ? "start.on_hint" : "start.off_hint");
  toggle.onchange = async () => {
    const wanted = toggle.checked;
    await sendAction("./start-approval", { on: wanted }, t(wanted ? "start.turned_on" : "start.turned_off"));
    void refreshState();
  };
  const waiting = tasks.filter(waitsToStart).sort((a, b) => (a.seq ?? 0) - (b.seq ?? 0));
  const panel = $("start-waiting");
  panel.hidden = waiting.length === 0;
  if (!waiting.length) {
    panel.replaceChildren();
    return;
  }
  const head = element("div", "start-head");
  const title = element("h3", "", tn("start.waiting", { count: waiting.length }));
  title.id = "start-waiting-title";
  head.append(title);
  if (waiting.length > 1) {
    head.append(startButton("start.approve_all", async () => {
      for (const task of waiting) if (!(await sendStart(task, "approve"))) break;
      void refreshState();
    }));
  }
  const list = element("ol", "start-list");
  const projects = GoWorkerLogic.taskProjects(currentSnapshot.tasks).length;
  list.append(...waiting.map((task) => startRow(task, projects)));
  patchChildren(panel, [head, list]);
  focusStartReason(panel);
}
