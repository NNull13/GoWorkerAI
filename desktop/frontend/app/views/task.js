"use strict";

function appendEvents(events, reset = false) {
  const audit = $("event-list");
  const transcript = $("transcript-list");
  const follow = reset || transcriptAtEnd();
  const before = transcript.childElementCount;
  if (reset) {
    audit.replaceChildren();
    transcript.replaceChildren();
  }
  for (const event of events) {
    if (transcriptKinds.has(event.kind)) {
      appendTranscript(transcript, event);
    } else if (event.kind !== "agent_session") {
      appendAuditEvent(audit, event);
    }
  }
  $("events-empty").hidden = audit.childElementCount > 0;
  $("transcript-empty").hidden = transcript.childElementCount > 0;
  $("transcript-empty").textContent = startingText();
  $("event-count").textContent = tn("events.count", { count: audit.childElementCount });
  if (follow) transcript.scrollTop = transcript.scrollHeight;
  unreadEntries = follow ? 0 : unreadEntries + transcript.childElementCount - before;
  renderUnread();
  updateSummaryTimes(taskEvents.get(shownTaskId) ?? []);
  $("activity-figure").textContent = tn("story.entries", { count: (taskEvents.get(shownTaskId) ?? []).filter(({ kind }) => transcriptKinds.has(kind)).length });
  const shown = currentSnapshot?.tasks?.find(({ id }) => id === shownTaskId);
  if (shown) renderTaskStory(shown);
  if (shown && !reset && events.some(({ kind }) => kind === "tasks_sent")) renderTaskChildren(shown);
  if (!reset && shownTaskId && events.some((e) => detailKinds.has(e.kind))) {
    const active = currentSnapshot?.tasks?.find((item) => item.id === shownTaskId);
    if (active && !Array.isArray(active.steps)) {
      shownStepsKey = `${active.id}/${active.step}/${active.status}/${active.attempt_id ?? ""}/${usageEventRevision(active.id)}`;
      void loadTaskSteps(active.id);
    }
  }
}

// unreadEntries counts what arrived while the person reads something above.
let unreadEntries = 0;

function transcriptAtEnd() {
  const list = $("transcript-list");
  return list.scrollHeight - list.clientHeight - list.scrollTop < 24;
}

function renderUnread() {
  const button = $("transcript-new");
  button.hidden = unreadEntries === 0;
  button.textContent = `↓ ${tn("transcript.new", { count: unreadEntries })}`;
}

function initTranscript() {
  $("transcript-list").addEventListener("scroll", () => {
    if (!unreadEntries || !transcriptAtEnd()) return;
    unreadEntries = 0;
    renderUnread();
  }, { passive: true });
  $("transcript-new").onclick = () => {
    const list = $("transcript-list");
    list.scrollTo({ top: list.scrollHeight, behavior: calmMotion() ? "auto" : "smooth" });
    list.focus({ preventScroll: true });
  };
}

// startingText says who is about to speak, while nobody has.
function startingText() {
  const task = currentSnapshot?.tasks?.find(({ id }) => id === shownTaskId);
  if (task?.status !== "running") return t("transcript.empty");
  const [lane] = GoWorkerLogic.cockpitLanes({ tasks: [task], eventsByTask: taskEvents, workflows: currentSnapshot.workflows ?? {}, members: currentMembers, nowMs: Date.now() });
  const member = lane?.member ?? lane?.profile;
  return member ? t("transcript.starting", { member }) : t("transcript.empty");
}

// appendTranscript adds what an agent did under the name of its step. Its words read as text; what
// its tools said stays small and scrolls in its own box.
function appendTranscript(list, event) {
  const data = event.data ?? {};
  if (!list.childElementCount || (data.step_id && list.dataset.step !== data.step_id)) {
    list.dataset.step = data.step_id ?? "";
    if (data.step_id) list.append(element("li", "transcript-step", data.step_id));
  }
  const words = event.kind === "agent_message";
  const row = element("li", `transcript-entry${words ? " is-words" : ""}`);
  const header = element("div", "event-header");
  const names = [t(`transcript.${event.kind.replace("agent_", "")}`), data.tool].filter(Boolean);
  header.append(element("strong", "", names.join(" · ")), timestamp(event.at, formatTime));
  if (data.call_id) header.title = data.call_id;
  row.append(header);
  const reasonKey = `transcript.reason.${data.reason}`;
  const reasonParams = data.lost_events == null ? {} : { count: formatNumber(data.lost_events) };
  const text = data.usage ? showUsage(data.usage) : data.path ? `${data.change ?? ""} ${data.path}` : data.reason && has(reasonKey) ? t(reasonKey, reasonParams)
    : event.kind === "agent_tool_call" && data.text ? GoWorkerLogic.toolCallText(data.text) : data.text;
  if (text) row.append(...(words ? answerNodes(text) : [element("pre", "", text)]));
  if (data.truncated) row.append(element("span", "empty", t("transcript.truncated")));
  list.append(row);
}

// actorText names who did something, in the person's language.
function actorText(actor) {
  return GoWorkerLogic.autonomyText(GoWorkerLogic.who(actor), t);
}

// modelEventText names what was chosen to run a step, or what took over when its
// quota ran out.
function modelEventText({ kind, data }) {
  const named = (provider, model) => [provider && providerName(provider), model].filter(Boolean).join(" · ");
  if (kind === "model_selected") return named(data?.provider, data?.model);
  if (kind === "model_fallback") {
    const why = t(data?.reason === "login_required" ? "model.why.login" : "model.why.quota", { name: named(data?.from_provider, data?.from) });
    return `${why} → ${named(data?.to_provider, data?.to)}`;
  }
  return undefined;
}

function appendAuditEvent(list, event) {
  const tone = statusTones[event.kind] ?? (event.kind === "step_completed" ? "green" : "neutral");
  const row = element("li", `event tone-${tone}`);
  const header = element("div", "event-header");
  const title = label(event.kind === "paused" ? GoWorkerLogic.taskStatus({ status: "paused", reason: event.data?.reason }) : event.kind);
  const time = timestamp(event.at, formatTime);
  header.append(element("strong", "", title), time);
  row.append(header);
  const subject = modelEventText(event) ?? event.data?.step ?? event.data?.approval_id ?? (event.data?.reason && reasonText(event.data.reason));
  if (subject) row.append(element("code", "event-subject", subject));
  if (event.data?.actor) row.append(element("p", "event-index", t("events.by", { who: actorText(event.data.actor) })));
  if ((event.kind === "approval_auto" || event.kind === "approval_forced") && event.data?.facts?.length) {
    const facts = element("ul", "event-facts");
    for (const fact of event.data.facts) facts.append(element("li", "", fact));
    row.append(facts);
  }
  if (event.data && Object.keys(event.data).length > 0) {
    const payload = element("details", "event-payload");
    payload.append(element("summary", "", t("events.index", { seq: event.seq, step: event.step })),
      element("pre", "", JSON.stringify(event.data, null, 2)));
    row.append(payload);
  } else {
    row.append(element("p", "event-index", t("events.index", { seq: event.seq, step: event.step })));
  }
  list.append(row);
}

// updateSummaryTimes says in one line how long the task takes and where it is. The dates wait in its tooltip.
function updateSummaryTimes(events) {
  const node = $("task-summary-times");
  const task = currentSnapshot?.tasks.find(({ id }) => id === shownTaskId);
  if (!node) return;
  const created = events.find((event) => event.kind === "queued");
  // A task that waits to start has not taken any time yet.
  if (!task || !created || waitsToStart(task)) {
    node.textContent = "";
    return;
  }
  const active = cancellableStatuses.has(task.status);
  // A delivery or a note comes after the end of the task and is not part of its time.
  const last = events.findLast((event) => active || event.kind === task.status) ?? events.at(-1);
  const time = spanText((active ? Date.now() : Date.parse(last.at)) - Date.parse(created.at));
  const position = GoWorkerLogic.stepPosition(GoWorkerLogic.workflowSteps(currentSnapshot.workflows, task.workflow), task.step, GoWorkerLogic.takenPaths({ events }));
  node.textContent = [
    active ? t("task.active_for", { time }) : t("task.took", { time }),
    active && position.n && position.total ? t("task.step_of", { n: position.n, total: position.total }) : "",
  ].filter(Boolean).join(" · ");
  node.title = `${t("task.created")}: ${formatDate(created.at)}\n${t("task.last_event")}: ${formatDate(last.at)}`;
}

// detailKinds are the events after which the task detail has news that the snapshot lacks.
const detailKinds = new Set(["agent_usage", "step_completed", "step_decided", "step_continued", "paused", "delivery_started", "delivered", "delivery_failed"]);

let stepsRequestSeq = 0;

function usageEventRevision(taskId) {
  let count = 0;
  for (const ev of taskEvents.get(taskId) ?? []) {
    if (detailKinds.has(ev.kind)) count++;
  }
  return count;
}

async function loadTaskSteps(taskId) {
  const reqId = ++stepsRequestSeq;
  try {
    const detail = await request(`./tasks/${encodeURIComponent(taskId)}`);
    const steps = Array.isArray(detail?.steps) ? detail.steps : [];
    taskSteps.set(taskId, steps);
    if (reqId !== stepsRequestSeq) return;
    taskIntegration.set(taskId, detail?.integration);
    resolutionLinks.set(taskId, { resolves: detail?.resolves, resolved_by: detail?.resolved_by });
    taskPaths.set(taskId, { decisions: detail?.decisions, question: detail?.question, asked: detail?.answer_needed });
    if (selectedTaskId === taskId) {
      renderTaskPaths(detail);
      renderPathPanel(detail);
      renderTaskCost(steps);
      renderStopBanner(detail);
      renderDelivery(detail);
      for (const id of detail.resolved_by ?? []) {
        if (taskIntegration.get(id)?.state === "delivered") break;
        // Delivered tasks carry integration in the snapshot. Only older tasks need a lookup.
        if (currentSnapshot.tasks.some((task) => task.id === id)) continue;
        const linked = await request(`./tasks/${encodeURIComponent(id)}`).catch(() => null);
        if (!linked) continue;
        if (reqId !== stepsRequestSeq || selectedTaskId !== taskId) return;
        taskIntegration.set(id, linked.integration);
        if (linked.integration?.state === "delivered") {
          renderDelivery(detail);
          break;
        }
      }
    }
  } catch {
    if (reqId === stepsRequestSeq) shownStepsKey = "";
    // Keep cached or snapshot step rows if the detail request fails transiently.
  }
}

function stopQuotaCountdown() {
  if (quotaCountdownTimer !== null) {
    clearInterval(quotaCountdownTimer);
    quotaCountdownTimer = null;
  }
}

function formatCountdownText(countdown) {
  if (!countdown) return "";
  const params = countdown.ms == null ? {} : { duration: GoWorkerLogic.formatStepDuration(countdown.ms, t, formatNumber) };
  return `(${t(countdown.key, params)})`;
}

function startQuotaCountdown(resumeAt) {
  stopQuotaCountdown();
  quotaCountdownTimer = setInterval(() => {
    if (!daemonLive()) return;
    if ($("task-page").hidden) {
      stopQuotaCountdown();
      return;
    }
    const active = currentSnapshot.tasks?.find((item) => item.id === selectedTaskId);
    if (!active || active.status !== "paused" || !active.resume_at) {
      stopQuotaCountdown();
      return;
    }
    const node = $("task-quota-countdown");
    if (!node) {
      stopQuotaCountdown();
      return;
    }
    node.textContent = formatCountdownText(GoWorkerLogic.quotaCountdown(resumeAt, Date.now()));
  }, 60_000);
}

// repinButton lets the task go on with the configuration that is published now.
function repinButton(task, className) {
  const button = element("button", className, t("task.repin"));
  button.type = "button";
  button.onclick = () => sendAction(`./tasks/${encodeURIComponent(task.id)}/repin`, undefined, t("task.repin_requested", { id: task.id }));
  return button;
}

// memberButton opens the settings of a member over the task that waits for it.
function memberButton(name) {
  const button = element("button", "action-button", t("task.banner.edit_member", { name }));
  button.type = "button";
  button.onclick = async () => {
    await loadTeam();
    openTeamDrawer(name, button);
  };
  return button;
}

function renderStopBanner(task) {
  const node = $("task-stop-banner");
  node.replaceChildren();
  const banner = GoWorkerLogic.taskStopBanner(task, Date.now());
  // The panels above show a pending approval and the question of a decision, so they need no banner.
  if (!banner || ["awaiting_approval", "paused_decision_needed", "paused_answer_needed", "paused_start_approval"].includes(banner.kind)) {
    stopQuotaCountdown();
    node.hidden = true;
    node.className = "task-stop-banner";
    return;
  }
  node.hidden = false;
  node.className = `task-stop-banner tone-${GoWorkerLogic.isClosed(task) ? "neutral" : banner.tone}`;

  if (banner.kind === "paused" || banner.kind === "paused_budget") {
    const budget = banner.kind === "paused_budget";
    const stack = element("div", "stop-banner-stack");
    const main = element("div", "stop-banner-main");
    const copy = element("span", "stop-banner-copy");
    if (banner.resumeAt) {
      const [before, after] = t(budget ? "task.banner.paused_budget" : "task.banner.paused", { time: "\0" }).split("\0");
      copy.append(before ?? "", timestamp(banner.resumeAt), after ?? "");
      const countdown = element("span", "stop-banner-countdown numeric", formatCountdownText(banner.countdown));
      countdown.id = "task-quota-countdown";
      copy.append(" ", countdown);
      startQuotaCountdown(banner.resumeAt);
    } else {
      stopQuotaCountdown();
      copy.textContent = t(budget ? "task.banner.paused_budget_unknown" : "task.banner.paused_unknown");
    }
    main.append(icon("pause"), copy);
    stack.append(main);
    node.append(stack);
    // A limit need not be waited out: the published configuration can have another provider.
    if (!budget) {
      const active = currentSnapshot?.hub?.revision;
      const changed = Boolean(active) && active !== task.revision;
      stack.append(element("p", "stop-banner-reason", t(changed ? "task.banner.paused_changed" : "task.banner.paused_sooner")));
      const member = (taskEvents.get(task.id) ?? []).findLast((event) => event.kind === "member_assigned")?.data?.member;
      if (changed) node.append(repinButton(task, "action-button"));
      else if (member) node.append(memberButton(member));
    }
    return;
  }

  stopQuotaCountdown();
  const stack = element("div", "stop-banner-stack");
  // The status badge in the heading already names the state; this block states the reason beside its action.
  if (banner.kind === "paused_config_changed" || banner.kind === "paused_login_required") {
    const repin = banner.kind === "paused_config_changed";
    const action = repin ? repinButton(task, "action-button action-primary") : element("button", "action-button action-primary", t("task.resume_login"));
    if (!repin) {
      action.type = "button";
      action.onclick = () => sendAction("./resume", undefined, t("hub.resumed"));
    }
    const main = element("div", "stop-banner-main");
    main.append(icon("pause"), element("p", "stop-banner-reason", t(`task.banner.${banner.kind}`)));
    stack.append(main);
    const command = repin ? "" : GoWorkerLogic.loginCommand(taskSteps.get(task.id), currentProviders);
    if (command) stack.append(element("code", "stop-banner-command", command));
    node.append(stack, action);
    return;
  }
  const failure = { kind: "failed", item: { reason: banner.reason }, taskId: task.id };
  const bannerReason = banner.reason ? (banner.kind === "failed" ? failureWords(failure, banner.reason) : reasonText(banner.reason, task)) : t(`task.banner.no_reason.${banner.kind}`);
  const main = element("div", "stop-banner-main");
  main.append(icon(banner.kind === "cancelled" ? "stop" : "failed"), element("p", "stop-banner-reason", GoWorkerLogic.firstLine(bannerReason)));
  stack.append(main);
  const line = banner.kind === "failed" && failureLine(failure);
  if (line) stack.append(line);
  const failed = GoWorkerLogic.failedLines(banner.reason);
  if (failed) stack.append(element("p", "failure-lines", t("failure.what_failed")), element("pre", "review-output failed-lines", failed));
  // The log shows the reason as the daemon sent it, not the one-line words of the catalog.
  const rawReason = banner.reason || bannerReason;
  // A failed step shows its own log below.
  if (banner.kind !== "failed" && rawReason.trim() !== GoWorkerLogic.firstLine(rawReason)) {
    const more = element("details", "failure-log");
    more.append(element("summary", "", t("failure.show_log")), element("pre", "review-output", rawReason));
    stack.append(more);
  }
  node.append(stack);
}

function renderTaskCost(steps) {
  const container = $("task-cost");
  container.replaceChildren();
  const model = GoWorkerLogic.stepCostTable(steps);
  if (!model) {
    $("cost-row").hidden = true;
    return;
  }
  $("cost-row").hidden = false;
  const { columns, rows, total } = model;
  $("cost-figure").textContent = [
    columns.duration ? GoWorkerLogic.formatStepDuration(total.duration_ms, t, formatNumber) : "",
    columns.cost ? GoWorkerLogic.formatCost(total.cost_micro_usd, formatDecimal) : "",
  ].filter(Boolean).join(" · ");
  const table = element("table", "step-cost-table");
  table.append(element("caption", "sr-only", t("task.cost.caption")));

  const thead = element("thead");
  const headRow = element("tr");
  headRow.append(element("th", "", t("task.cost.step")));
  if (columns.profile) headRow.append(element("th", "", t("task.cost.profile")));
  if (columns.duration) headRow.append(element("th", "num", t("task.cost.duration")));
  if (columns.tokensIn) headRow.append(element("th", "num", t("task.cost.tokens_in")));
  if (columns.tokensOut) headRow.append(element("th", "num", t("task.cost.tokens_out")));
  if (columns.cost) headRow.append(element("th", "num", t("usage.cost")));
  thead.append(headRow);

  const tbody = element("tbody");
  for (const row of rows) {
    const tr = element("tr");
    tr.append(element("td", "mono", row.step));
    if (columns.profile) tr.append(element("td", "mono", row.profile ?? "—"));
    if (columns.duration) {
      tr.append(element("td", "num numeric", GoWorkerLogic.formatStepDuration(row.duration_ms, t, formatNumber)));
    }
    if (columns.tokensIn) {
      tr.append(element("td", "num numeric", row.tokens_in !== null ? formatNumber(row.tokens_in) : "—"));
    }
    if (columns.tokensOut) {
      tr.append(element("td", "num numeric", row.tokens_out !== null ? formatNumber(row.tokens_out) : "—"));
    }
    if (columns.cost) {
      tr.append(element("td", "num numeric", GoWorkerLogic.formatCost(row.cost_micro_usd, formatDecimal)));
    }
    tbody.append(tr);
  }

  const tfoot = element("tfoot");
  const footRow = element("tr");
  footRow.append(element("th", "", t("task.cost.total")));
  if (columns.profile) footRow.append(element("td", "", ""));
  if (columns.duration) {
    footRow.append(element("td", "num numeric", GoWorkerLogic.formatStepDuration(total.duration_ms, t, formatNumber)));
  }
  if (columns.tokensIn) {
    footRow.append(element("td", "num numeric", formatNumber(total.tokens_in)));
  }
  if (columns.tokensOut) {
    footRow.append(element("td", "num numeric", formatNumber(total.tokens_out)));
  }
  if (columns.cost) {
    footRow.append(element("td", "num numeric", GoWorkerLogic.formatCost(total.cost_micro_usd, formatDecimal)));
  }
  tfoot.append(footRow);

  table.append(thead, tbody, tfoot);
  container.append(table);
}

// The question before a cancel that stops more tasks stays open while the same task is drawn again.
let cancelAsked = null;

// renderCancel offers to cancel a task, and the whole mission when it launched others. When more tasks
// stop with it, they are listed first and nothing happens until the pilot confirms.
function renderCancel(task) {
  const cancel = $("cancel-task-button");
  const mission = $("cancel-mission-button");
  const confirm = $("mission-confirm");
  const url = `./tasks/${encodeURIComponent(task.id)}`;
  const waited = GoWorkerLogic.stoppedWith(task, sentBatchesOf, cancellableStatuses);
  const affected = GoWorkerLogic.missionTasks(currentSnapshot.tasks, task.id, cancellableStatuses);
  const ways = {
    task: { opener: cancel, title: "task.cancel_with", yes: "task.cancel", tasks: waited, run: () => sendAction(`${url}/cancel`, undefined, t("task.cancel_requested", { id: task.id })) },
    mission: { opener: mission, title: "mission.confirm_title", yes: "mission.confirm", tasks: affected, run: () => sendAction(`${url}/cancel?tree=true`, undefined, t("mission.requested", { id: task.id })) },
  };
  cancel.hidden = !cancellableStatuses.has(task.status);
  mission.hidden = affected.length === 0 || GoWorkerLogic.taskFamily(currentSnapshot.tasks, task.id).children.length === 0;
  const draw = () => {
    const way = cancelAsked?.id === task.id && ways[cancelAsked.way];
    confirm.hidden = !way || way.opener.hidden || way.tasks.length === 0;
    if (confirm.hidden) {
      cancelAsked = null;
      return;
    }
    $("mission-confirm-title").textContent = t(way.title);
    $("mission-confirm-yes").textContent = t(way.yes);
    $("mission-confirm-list").replaceChildren(...way.tasks.map((item) => {
      const row = element("li", "");
      row.append(element("code", "", item.id), ` ${taskTitle(item)} · `, badge(item.status, item.handled === true));
      return row;
    }));
    $("mission-confirm-yes").onclick = () => {
      close();
      return way.run();
    };
    $("mission-confirm-no").onclick = () => {
      close();
      way.opener.focus();
    };
  };
  const close = () => {
    cancelAsked = null;
    draw();
  };
  const ask = (way) => () => {
    cancelAsked = { id: task.id, way };
    draw();
    $("mission-confirm-yes").focus();
  };
  cancel.onclick = waited.length ? ask("task") : ways.task.run;
  mission.onclick = ask("mission");
  draw();
}

// retryTask runs the work of an ended task again and opens the new task.
async function retryTask(taskId, button) {
  button.disabled = true;
  try {
    const task = await request(`./tasks/${encodeURIComponent(taskId)}/retry`, post());
    setFeedback(t("task.retried", { id: task.id }), "green");
    submittedTaskId = task.id;
    await refreshState();
  } catch (error) {
    setFeedback(errorText(error), "red");
  } finally {
    button.disabled = !daemonLive();
  }
}

const MAX_HANDLED_NOTE_BYTES = 500;

// The words of the note dialog: for a failure that is dealt with, and for work that stays on its branch.
const handleWords = { title: "handle.title", hint: "handle.note_hint", confirm: "handle.confirm", done: "handle.done" };
const leaveWords = { title: "deliver.leave.title", hint: "deliver.leave.note_hint", confirm: "deliver.leave.open", done: "deliver.leave.done" };

// openHandleDialog asks for the note that marks a task handled. The cockpit alert and the task
// detail both open it. Focus goes back to the button that opened it, found again by its key when
// the cockpit has redrawn the alert meanwhile.
function openHandleDialog(taskId, opener, words = handleWords) {
  const dialog = $("handle-dialog");
  const note = $("handle-note");
  const confirm = $("handle-confirm");
  const error = $("handle-error");
  const key = opener.dataset.handleKey;
  $("handle-title").textContent = t(words.title, { id: taskId });
  confirm.textContent = t(words.confirm);
  note.value = "";
  error.hidden = true;
  const check = () => {
    const text = GoWorkerLogic.boundedText(note.value, MAX_HANDLED_NOTE_BYTES);
    $("handle-note-hint").textContent = text.over ? t("form.too_long", { bytes: text.bytes, max: text.max }) : t(words.hint);
    note.setAttribute("aria-invalid", String(text.over));
    confirm.dataset.invalid = String(!text.value || text.over);
    confirm.disabled = confirm.dataset.invalid === "true" || !daemonLive();
  };
  note.oninput = check;
  check();
  $("handle-cancel").onclick = () => dialog.close();
  dialog.onclose = () => {
    (opener.isConnected ? opener : document.querySelector(`[data-handle-key="${CSS.escape(key)}"]`))?.focus();
  };
  $("handle-form").onsubmit = async (event) => {
    event.preventDefault();
    if (confirm.disabled) return;
    confirm.disabled = true;
    try {
      await request(`./tasks/${encodeURIComponent(taskId)}/handle`, post(JSON.stringify({ note: GoWorkerLogic.boundedText(note.value, MAX_HANDLED_NOTE_BYTES).value })));
    } catch (failure) {
      error.textContent = errorText(failure);
      error.hidden = false;
      check();
      return;
    }
    dialog.close();
    setFeedback(t(words.done, { id: taskId }), "green");
    await refreshState();
  };
  dialog.showModal();
  note.focus();
}

// The confirmation stays open while the same task is redrawn.
let deliverConfirmTask = "";
const resolutionLinks = new Map();

async function resolveDelivery(id, into) {
  const url = `./tasks/${encodeURIComponent(id)}`;
  if (actionsSending.has(url + "/resolve")) return;
  actionsSending.add(url + "/resolve");
  try {
    const branch = into || (await request(url)).integration?.into;
    if (!branch) {
      setFeedback(t("resolve.no_branch"), "red");
      return;
    }
    const result = await request(url + "/resolve", post(JSON.stringify({ into: branch })));
    resolutionLinks.set(result.id, { resolves: id });
    $("notices").close();
    submittedTaskId = result.id;
    await refreshState();
    setFeedback(t("resolve.assigned", { id: result.id }), "green");
    const link = taskLinkButton(result, t("cockpit.alert.open"));
    $("action-feedback").append(link);
  } catch (error) {
    setFeedback(errorText(error), "red");
  } finally {
    actionsSending.delete(url + "/resolve");
  }
}

function renderResolutionLinks(task) {
  const links = [];
  const add = (id, key) => {
    const button = taskLinkButton({ id }, t(key, { id }));
    button.dataset.key = id;
    links.push(button);
  };
  if (task.resolves) {
    add(task.resolves, "resolve.original");
    if (["failed", "rejected", "cancelled", "interrupted"].includes(task.status) || task.integration?.state === "failed") {
      const again = element("button", "action-button", t("resolve.send"));
      again.dataset.key = "resolve-" + task.resolves;
      again.dataset.needsDaemon = "";
      again.disabled = !daemonLive();
      again.onclick = () => resolveDelivery(task.resolves);
      links.push(again);
    }
  }
  let solved;
  for (const id of task.resolved_by ?? []) {
    const linked = currentSnapshot.tasks.find((entry) => entry.id === id);
    const delivered = linked?.integration?.state === "delivered" || taskIntegration.get(id)?.state === "delivered";
    if (delivered) solved = id;
    add(id, delivered ? "resolve.solved" : "resolve.by");
  }
  patchChildren($("resolution-links"), links);
  return solved;
}

// renderDelivery shows the branch with a task's work, where the work stands on its way into the
// target branch, and the button that takes it there once the pilot confirms.
function renderDelivery(task) {
  $("retry-task-button").hidden = !GoWorkerLogic.canRetry(task) || !resolutionLinks.has(task.id);
  const solved = renderResolutionLinks(task);
  const view = solved ? null : GoWorkerLogic.integrationView(task);
  const conflict = currentInbox?.items?.find((item) => item.kind === "delivery" && item.task_id === task.id && item.conflicts?.length);
  const resolve = $("resolve-button");
  resolve.hidden = !!solved || !!task.resolves || !(conflict || task.integration?.conflicts?.length);
  resolve.disabled = !daemonLive();
  resolve.onclick = () => resolveDelivery(task.id, conflict?.integration?.into || task.integration?.into);
  $("handle-task-button").hidden = !!solved || !GoWorkerLogic.canHandle(task);
  const confirm = $("deliver-confirm");
  $("task-delivery").hidden = !task.delivery;
  if (deliverConfirmTask !== task.id || !view?.into) deliverConfirmTask = "";
  confirm.hidden = !deliverConfirmTask;
  if (!task.delivery) return;
  $("delivery-branch").textContent = task.delivery.branch;
  $("delivery-branch").title = task.delivery.commit;
  const url = `./tasks/${encodeURIComponent(task.id)}`;
  $("copy-checkout").hidden = view?.branchDeleted === true;
  $("copy-checkout").onclick = () => sendAction(`${url}/copy-checkout`, undefined, t("task.checkout_copied"));

  const state = $("integration-state");
  state.hidden = !view?.textKey;
  state.textContent = view?.textKey ? t(view.textKey, { ...view.params, reason: reasonText(view.params.reason) }) : "";
  const ready = GoWorkerLogic.readyIds(currentInbox).has(task.id);
  const failed = !solved && task.integration?.state === "failed";
  $("task-delivery").className = `task-delivery tone-${failed ? "red" : ready || solved || task.integration?.state === "delivered" ? "green" : "neutral"}`;
  $("delivery-title").replaceChildren(icon(failed ? "failed" : ready ? "ship" : "done"),
    solved ? t("resolve.complete") : failed ? t("delivery.failed") : ready ? t("delivery.ready") : t(`outcome.${GoWorkerLogic.taskOutcome(task)}`));
  const open = $("deliver-button");
  open.hidden = !view?.into;
  open.disabled = !daemonLive();
  $("leave-button").hidden = true;
  if (!view?.into) return;
  const into = view.into;
  open.classList.toggle("action-primary", resolve.hidden);
  open.textContent = failed ? t("resolve.again") : t("deliver.button", { branch: into });
  const leave = $("leave-button");
  leave.hidden = !ready;
  leave.disabled = !daemonLive();
  leave.dataset.handleKey = `leave-${task.id}`;
  leave.onclick = () => openHandleDialog(task.id, leave, leaveWords);
  $("deliver-confirm-title").textContent = t("deliver.confirm_title", { branch: into });
  const typed = $("deliver-branch-name");
  const yes = $("deliver-confirm-yes");
  $("deliver-protected").hidden = !view.protectedKey;
  $("deliver-protected-text").textContent = view.protectedKey ? t(view.protectedKey, { branch: into }) : "";
  const checkName = () => {
    yes.dataset.invalid = String(!GoWorkerLogic.deliverRequest(view, typed.value));
    yes.disabled = !daemonLive() || yes.dataset.invalid === "true";
  };
  typed.oninput = checkName;
  typed.onkeydown = (event) => {
    if (event.key === "Enter" && !event.isComposing) yes.click();
  };
  checkName();
  open.onclick = () => {
    deliverConfirmTask = task.id;
    typed.value = "";
    checkName();
    confirm.hidden = false;
    (view.protectedKey ? typed : yes).focus();
  };
  const close = () => {
    deliverConfirmTask = "";
    confirm.hidden = true;
  };
  $("deliver-confirm-no").onclick = () => {
    close();
    open.focus();
  };
  yes.onclick = async () => {
    const body = GoWorkerLogic.deliverRequest(view, typed.value);
    if (!body) return;
    close();
    open.disabled = true;
    await sendAction(`${url}/deliver`, body, t("deliver.done", { id: task.id, branch: into }));
    open.disabled = !daemonLive();
    void loadTaskSteps(task.id);
  };
}

function renderTask(task, approval) {
  selectedTaskId = task.id;
  renderWorkPage();
  renderStopBanner(task);
  $("task-id").textContent = task.id;
  $("task-project").textContent = task.project;
  $("task-title").textContent = taskTitle(task);
  $("task-status").replaceChildren(badge(GoWorkerLogic.taskStatus(task), GoWorkerLogic.isClosed(task)));

  const handleButton = $("handle-task-button");
  handleButton.dataset.handleKey = `task-${task.id}`;
  handleButton.disabled = !daemonLive();
  handleButton.onclick = () => openHandleDialog(task.id, handleButton);

  const retryButton = $("retry-task-button");
  retryButton.disabled = !daemonLive();
  retryButton.onclick = () => retryTask(task.id, retryButton);

  renderCancel(task);
  const menu = $("task-menu");
  menu.hidden = $("cancel-task-button").hidden && $("cancel-mission-button").hidden;
  if (menu.hidden || shownTaskId !== task.id) menu.open = false;

  const meta = $("task-meta");
  meta.replaceChildren();
  const branch = GoWorkerLogic.branchOf(task);
  appendField(meta, t("task.workflow"), branch?.workflow ?? task.workflow, "mono");
  if (branch) appendField(meta, t("task.branch"), branch.label);
  renderPathPanel(task);
  if (!renderTaskPaths(task).length) appendField(meta, t("task.step"), t("task.progress_short", { n: task.step + 1 }));
  appendField(meta, t("task.started_by"), taskOriginNode(task));
  const family = GoWorkerLogic.taskFamily(currentSnapshot.tasks, task.id);
  if (task.parent_id) {
    appendField(meta, t({ retry: "task.retry_of", part: "task.part_of", launched: "task.launched_by" }[GoWorkerLogic.parentLink(task)]), family.parent ? taskLinkButton(family.parent) : element("code", "", task.parent_id));
  }
  if (family.retry) appendField(meta, t("task.retried_as"), taskLinkButton(family.retry));
  if (task.base_task) {
    const base = currentSnapshot.tasks.find((item) => item.id === task.base_task);
    const origin = element("span");
    origin.append(element("code", "", task.base_task));
    if (base) origin.append(" ", taskLinkButton(base));
    appendField(meta, t("task.starts_from"), origin);
  }
  renderTaskChildren(task);

  if (Array.isArray(task.steps)) {
    taskSteps.set(task.id, task.steps);
  }
  renderTaskCost(taskSteps.get(task.id) ?? []);
  const stepsKey = `${task.id}/${task.step}/${task.status}/${task.attempt_id ?? ""}/${usageEventRevision(task.id)}`;
  if (stepsKey !== shownStepsKey) {
    shownStepsKey = stepsKey;
    if (!Array.isArray(task.steps) || GoWorkerLogic.canRetry(task) || task.delivery) {
      void loadTaskSteps(task.id);
    }
  }

  const summary = $("task-summary");
  summary.replaceChildren();
  const fields = element("dl");
  for (const [name, value] of GoWorkerLogic.sortInputs(Object.entries(task.inputs ?? {}))) {
    const { preview, full } = GoWorkerLogic.formatInputPreview(value, 200);
    const labelText = inputLabelText(name);
    if (full === null && preview === taskTitle(task)) continue; // the heading already says it
    if (full === null) {
      appendField(fields, labelText, preview);
    } else {
      const wrap = element("div", "input-expandable");
      wrap.append(element("span", "input-preview", preview));
      const details = element("details", "input-full");
      const inputKey = `${task.id}:${name}`;
      details.open = openTaskInputs.has(inputKey);
      details.addEventListener("toggle", () => {
        if (details.open) openTaskInputs.add(inputKey);
        else openTaskInputs.delete(inputKey);
      });
      const body = element("pre", "input-full-body", full);
      body.tabIndex = 0;
      details.append(element("summary", "", t("task.input.show_all")), body);
      wrap.append(details);
      appendField(fields, labelText, wrap);
    }
  }
  if (task.acceptance) appendField(fields, t("acceptance.title"), acceptanceList(task.acceptance));
  summary.append(fields);
  $("technical-figure").textContent = task.workflow;
  const revision = element("code", "", task.revision.slice(0, 12));
  revision.title = task.revision;
  const technical = $("task-technical-fields");
  technical.replaceChildren();
  appendField(technical, t("task.config_revision"), revision);
  if (task.attempt_id) appendField(technical, t("approvals.attempt"), task.attempt_id, "mono");
  if (task.reason) appendField(technical, label(GoWorkerLogic.taskStatus(task)), task.reason, "mono");
  renderReason(task, family.parent);
  renderDelivery({ ...task, ...resolutionLinks.get(task.id), integration: task.integration ?? taskIntegration.get(task.id) });

  const failedKey = task.status === "failed" ? `${task.id}/${task.step}` : "";
  if (failedKey !== shownFailureKey) {
    shownFailureKey = failedKey;
    const detail = $("failed-step");
    detail.replaceChildren();
    if (failedKey) {
      const output = element("div");
      const step = GoWorkerLogic.workflowSteps(currentSnapshot.workflows, task.workflow)?.[task.step];
      void loadFailedStep(task.id, output, step?.type === "agent").then(() => {
        if (shownFailureKey === failedKey && output.childElementCount) detail.replaceChildren(output);
      });
    }
  }
  syncTaskReport(task);
  if (shownTaskId !== task.id) {
    shownTaskId = task.id;
    appendEvents(taskEvents.get(task.id) ?? [], true);
    void loadTaskHistory(task.id);
    $("selection-announcement").textContent = t("task.selected", { id: task.id, title: taskTitle(task) });
  }
  updateSummaryTimes(taskEvents.get(task.id) ?? []);
  renderTaskStory(task);
  renderApproval(approval);
  renderTaskWork(task, approval);
}

// renderReason says why a task stands where it is, or where the changes of a branch are. Waiting for the
// tasks that it sent, or for its branches, is how a task works, so it does not look like a problem.
function renderReason(task, parent) {
  const node = $("task-reason");
  const work = GoWorkerLogic.branchWork(task, parent);
  const goesOn = ["send_waiting", "send_paused"].includes(GoWorkerLogic.failureReason(task.reason)?.code);
  // The reasons of the decisions, above, already say that a person chose the path.
  const shown = Boolean(task.reason) && task.reason !== "path_chosen" && !["succeeded", "failed", "interrupted", "cancelled", "paused"].includes(task.status);
  node.className = work || goesOn ? "task-note" : "task-reason";
  node.hidden = !work && !shown;
  if (node.hidden) node.textContent = "";
  else if (work) node.textContent = t(`task.branch.work.${work}`, { branch: `goworker/${task.id}` });
  else node.textContent = goesOn ? reasonText(task.reason, task) : t("task.reason", { reason: reasonText(task.reason, task) });
}

// taskLinkButton opens another task of the snapshot in the detail panel. A list of branches names each
// one by its label only, since all of them have the title of their task.
function taskLinkButton(target, name = taskTitle(target)) {
  const button = element("button", "task-link", name);
  button.type = "button";
  button.title = target.id;
  button.onclick = () => openTask(target.id);
  return button;
}

// renderTaskChildren lists the tasks that this one sent, by step, and those that it launched, with
// their status, progress, who works, and the project when it is another one.
function renderTaskChildren(task) {
  const batches = sentBatchesOf(task);
  patchChildren($("task-sent"), batches.map(sentGroup(task)));
  const sent = new Set(batches.flatMap(({ tasks }) => tasks.map(({ id }) => id)));
  const children = GoWorkerLogic.taskFamily(currentSnapshot.tasks, task.id).children.filter(({ id }) => !sent.has(id));
  const section = $("task-children");
  section.hidden = children.length === 0;
  if (!children.length) return;
  const progress = GoWorkerLogic.childProgress(children);
  $("task-children-progress").textContent = tn("queue.subtasks_done", { count: progress.total, done: formatNumber(progress.done) });
  patchChildren($("task-children-list"), children.map((child) => childRow(child, task.project)));
}

function sentBatchesOf(task) {
  return GoWorkerLogic.sentBatches({ task, tasks: currentSnapshot.tasks, events: taskEvents.get(task.id), workflows: currentSnapshot.workflows });
}

// sentGroup draws what a workflow step sent, or the branches of a parallel step: how it goes, and each task.
function sentGroup(task) {
  return ({ step, target, waits, branches, tasks, total, left, succeeded }) => {
    const group = element("section", "task-children");
    group.dataset.key = step;
    const numbers = { left: formatNumber(left), done: formatNumber(succeeded) };
    const progress = branches ? tn(left ? "task.branches.waiting" : "task.branches.ended", { count: total, ...numbers }) : !total ? t("task.sent.none") : !waits ? tn("task.sent.gone", { count: total }) : left ? tn("task.sent.waiting", { count: total, ...numbers }) : tn("task.sent.ended", { count: total, ...numbers });
    const list = element("ol", "task-children-list");
    list.append(...tasks.map((sent, index) => childRow(sent, task.project, branches && (GoWorkerLogic.branchOf(sent)?.label ?? branches[index]))));
    const heading = branches ? `${stepKindLabel("parallel")}: ${GoWorkerLogic.inputLabel(step)}` : t("task.sent.heading", { target: GoWorkerLogic.inputLabel(target) || step });
    group.append(element("h3", "", heading), element("p", "task-children-progress", progress), list);
    return group;
  };
}

// childRow is one task that this one started, with the name of its branch if it is one. The window may
// not have an old one any more.
function childRow(child, project, branch) {
  const item = element("li", "task-child");
  item.dataset.key = child.id;
  if (!child.status) {
    item.append(...(branch ? [element("strong", "", branch)] : []), element("code", "", child.id));
    return item;
  }
  const awaited = GoWorkerLogic.awaitedMember(child, currentMembers);
  item.append(awaited ? badge("queued", false, t("task.waits_for", { who: awaited })) : badge(GoWorkerLogic.taskStatus(child), child.handled === true), taskLinkButton(child, branch), element("code", "", child.id));
  const [lane] = GoWorkerLogic.cockpitLanes({ tasks: [child], eventsByTask: taskEvents, workflows: currentSnapshot.workflows, members: currentMembers, nowMs: Date.now() });
  if (lane?.member) item.append(element("span", "task-child-who", t("needs.works", { member: lane.member })));
  if (child.project !== project) item.append(element("span", "chip-empty", child.project));
  return item;
}

// reasonText is why a task stopped, in the words of the window when it knows the reason. The daemon says
// the same of tasks and of branches; the step of the task tells which ones they are.
function reasonText(reason, task) {
  if (has(`task.reason_code.${reason}`)) return t(`task.reason_code.${reason}`);
  const known = GoWorkerLogic.failureReason(reason);
  if (!known) return reason;
  const branches = task && has(`failure.reason.${known.code}_branches`) && sentBatchesOf(task).at(-1)?.branches;
  return t(`failure.reason.${known.code}${branches ? "_branches" : ""}`, known.params);
}

// inputLabelText names a workflow input for people: the catalog knows the usual keys, the rest is made readable.
function inputLabelText(key) {
  return has(`input.label.${key}`) ? t(`input.label.${key}`) : GoWorkerLogic.inputLabel(key);
}

// taskStepLabel names a step as the Flows tab does: an agent step by its id, with
// "· check" when it has a check and the member when known; an approval as the review.
function taskStepLabel(step) {
  if (step.type === "decision") {
    return t("paths.step", { decision: decisionName(step.id), path: step.path ? pathName(step.path) : t("paths.undecided") });
  }
  if (step.auto) return `${t("task.kind.approval_auto")} (${t("task.approval_auto")})`;
  if (step.type === "tool" || step.type === "action") return step.id;
  if (step.type !== "agent") return t(`task.kind.${step.type}`);
  const name = step.check ? t("task.kind.agent_check", { id: step.id }) : step.id;
  return step.member ? `${name} (${step.member})` : name;
}

// selectTask draws a task in the open page; openTask takes a person there.
function selectTask(id, clearFeedback = true) {
  const task = currentSnapshot.tasks.find((item) => item.id === id);
  if (!task) return;
  if (clearFeedback) setFeedback("");
  storeDrafts(placeKey, { tab: "work", task: id });
  const approvals = currentSnapshot.approvals.filter((item) => item.task_id === id);
  renderTask(task, approvals.find((item) => item.state === "pending") ?? approvals[0]);
}
