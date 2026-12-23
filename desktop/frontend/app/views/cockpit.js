"use strict";

// The pilot cockpit at the top of Home. It only reads data the desktop already has:
// the snapshot, the task events from the feed, /usage, /providers and /team.

const cockpitWindows = [1, 3, 6, 12, 24];
const cockpitOutcomes = ["running", "done", "repair", "paused", "waiting", "failed", "cancelled"];
const cockpitMarks = ["handoff", "approval", "quota"];
const cockpitRefreshMs = 30000;
const cockpitTickMs = 10000;

async function loadCockpitSources(force = false) {
  const now = Date.now();
  if (!force && now - cockpitLoadedAt < cockpitRefreshMs) return;
  cockpitLoadedAt = now;
  const [providers, inbox] = await Promise.allSettled([request("./providers"), request("./inbox")]);
  // Keep the last good value when an endpoint is unavailable; the cockpit never shows invented data.
  if (providers.status === "fulfilled") currentProviders = providers.value;
  if (inbox.status === "fulfilled") currentInbox = inbox.value;
  cockpitSoon();
}

// loadInbox refreshes what needs the operator after the daemon's state changed.
async function loadInbox() {
  try {
    currentInbox = await request("./inbox");
    cockpitSoon();
  } catch {
    // Keep the last inbox; the connection banner already reports an unreachable daemon.
  }
}

// formatUsageTokens is the compact "1 M in · 16 k out" text of the Team cards and the agent lanes.
function formatUsageTokens(usage) {
  if (usage?.tokens_in == null && usage?.tokens_out == null) return "—";
  const count = (value) => (value == null ? "—" : compactNumber(value));
  return t("team.card.tokens_value", { in: count(usage.tokens_in), out: count(usage.tokens_out) });
}

function compactNumber(value) {
  // Not the regional format: British English writes a million as "m".
  return new Intl.NumberFormat(language, { notation: "compact", maximumFractionDigits: 1 }).format(value);
}

function clockTime(ms) {
  return dateFormatter({ hour: "2-digit", minute: "2-digit" }).format(new Date(ms));
}

function spanText(ms) {
  return GoWorkerLogic.formatStepDuration(ms, formatNumber, formatDecimal);
}

function kpiCard(titleKey, stats, note, tone, onOpen) {
  const card = element("section", `panel cockpit-kpi${tone ? ` tone-${tone}` : ""}${onOpen ? " is-link" : ""}`);
  if (onOpen) {
    card.tabIndex = 0;
    card.setAttribute("role", "button");
    card.setAttribute("aria-label", `${t(titleKey)} · ${t("cockpit.kpi.tokens_open")}`);
    card.onclick = onOpen;
    card.onkeydown = (event) => {
      if (event.key === "Enter" || event.key === " ") {
        event.preventDefault();
        onOpen();
      }
    };
  }
  card.append(element("h3", "cockpit-label", t(titleKey)));
  const row = element("div", "cockpit-stats");
  for (const stat of stats) {
    const cell = element("div", `cockpit-stat${stat.tone ? ` tone-${stat.tone}` : ""}`);
    cell.append(element("strong", "numeric", stat.value), element("span", "", t(stat.label)));
    row.append(cell);
  }
  card.append(row);
  for (const line of [note].flat().filter(Boolean)) card.append(element("small", "cockpit-note", line));
  return card;
}

function renderKpis(kpis) {
  const agents = kpis.agents;
  const count = (n) => formatNumber(n);
  const usage = kpis.tokens;
  const tokenCard = (key, window) => {
    if (!usage.available) {
      return kpiCard(key, [{ value: "—", label: "cockpit.kpi.tokens_label" }], t("cockpit.kpi.tokens_unavailable"), "", openUsageDialog);
    }
    const total = window.fresh + window.cached + window.out;
    const split = t("cockpit.kpi.tokens_split", { fresh: compactNumber(window.fresh), cached: compactNumber(window.cached), out: compactNumber(window.out) });
    // Subscriptions report no cost, so a cost line only shows when the daemon knows one.
    const cost = window.costKnown ? t("cockpit.kpi.cost", { cost: GoWorkerLogic.formatCost(window.cost, formatDecimal) }) : "";
    return kpiCard(key, [{ value: compactNumber(total), label: "cockpit.kpi.tokens_label" }], [split, cost, t("cockpit.kpi.tokens_open")], "", openUsageDialog);
  };
  const cards = [
    kpiCard("cockpit.kpi.agents", [
      { value: count(agents.counts.working), label: "cockpit.kpi.agents_working", tone: agents.counts.working ? "blue" : "" },
      { value: agents.rosterKnown ? count(agents.counts.idle) : "—", label: "cockpit.kpi.agents_idle" },
      { value: count(agents.counts.waiting), label: "cockpit.kpi.agents_waiting", tone: agents.counts.waiting ? "amber" : "" },
      { value: count(agents.counts.paused), label: "cockpit.kpi.agents_paused", tone: agents.counts.paused ? "amber" : "" },
    ], agents.rosterKnown ? "" : t("cockpit.kpi.agents_no_roster")),
    kpiCard("cockpit.kpi.tasks", [
      { value: count(kpis.tasks.running), label: "cockpit.kpi.tasks_running", tone: kpis.tasks.running ? "blue" : "" },
      { value: count(kpis.tasks.queued), label: "cockpit.kpi.tasks_queued" },
      { value: count(kpis.tasks.awaiting), label: "cockpit.kpi.tasks_awaiting", tone: kpis.tasks.awaiting ? "amber" : "" },
      { value: count(kpis.tasks.failures), label: "cockpit.kpi.tasks_failures", tone: kpis.tasks.failures ? "red" : "" },
    ]),
    tokenCard("cockpit.kpi.tokens_today", usage.today),
    tokenCard("cockpit.kpi.tokens_week", usage.week),
    kpiCard("cockpit.kpi.approvals", [
      { value: count(kpis.approvals.waiting), label: "cockpit.kpi.approvals_waiting", tone: kpis.approvals.waiting ? "amber" : "" },
    ], kpis.approvals.waiting === 0 ? t("cockpit.kpi.approvals_none")
      : kpis.approvals.oldestMs === null ? "" : t("cockpit.kpi.approvals_oldest", { age: spanText(kpis.approvals.oldestMs) })),
  ];
  patchChildren($("cockpit-kpis"), cards);
}

// The cockpit is the overview; a task opens in the Work tab, where it can be handled.
function openCockpitTask(id) {
  setTab("work");
  selectTask(id);
}

const groupedAlertKeys = {
  approval: "cockpit.alert.group.approval",
  failed: "cockpit.alert.group.failed",
  interrupted: "cockpit.alert.group.interrupted",
  stuck: "cockpit.alert.group.stuck",
  provider: "cockpit.alert.group.provider",
  quota: "cockpit.alert.group.quota",
  config_changed: "cockpit.alert.group.config_changed",
  login_required: "cockpit.alert.group.login_required",
  coordinator: "cockpit.alert.group.coordinator",
  rail_blocked: "cockpit.alert.group.rail_blocked",
  needs_human: "cockpit.alert.group.needs_human",
  budget: "cockpit.alert.group.budget",
  delivery: "cockpit.alert.group.delivery",
  other: "cockpit.alert.group.other",
};

async function copyCommand(command) {
  try {
    await navigator.clipboard.writeText(command);
    setFeedback(t("cockpit.alert.copied", { command }), "green");
  } catch {
    setFeedback(command, "amber");
  }
}

// An approval is decided in the Work card, which asks for the reason and the confirmation.
// The other actions the desktop can do run as they do in task detail; the rest copy their command.
function alertActionButton(alert, action) {
  const id = encodeURIComponent(alert.taskId);
  const label = action.kind === "copy" ? t(action.labelKey, { verb: action.verb }) : t(action.labelKey);
  const button = element("button", `action-button${action.kind === "decide" && action.mode === "approve" ? " action-primary" : ""}${action.mode === "reject" ? " action-danger" : ""}`, label);
  button.type = "button";
  const run = {
    decide: () => {
      openCockpitTask(alert.taskId);
      openDecisionMode(action.mode);
    },
    repin: () => sendAction(`./tasks/${id}/repin`, undefined, t("task.repin_requested", { id: alert.taskId })),
    resume: () => sendAction("./resume", undefined, t("hub.resumed")),
    autonomy_resume: resumeAutonomy,
    handle: (opener) => openHandleDialog(alert.taskId, opener),
    retry: (opener) => retryTask(alert.taskId, opener),
    cancel: () => sendAction(`./tasks/${id}/cancel`, undefined, t("task.cancel_requested", { id: alert.taskId })),
    copy: () => copyCommand(action.command),
  }[action.kind];
  if (action.kind === "copy") {
    button.title = t("cockpit.alert.copy_title", { command: action.command });
    button.setAttribute("aria-label", `${label}. ${t("cockpit.alert.copy_title", { command: action.command })}`);
  } else if (action.kind === "autonomy_resume") {
    button.setAttribute("aria-label", label);
  } else {
    button.setAttribute("aria-label", `${label} · ${alert.taskId}`);
  }
  if (["handle", "retry", "autonomy_resume"].includes(action.kind)) {
    button.dataset.needsDaemon = "";
    button.disabled = !daemonLive();
  }
  if (action.kind === "handle") button.dataset.handleKey = `alert-${alert.taskId}`;
  button.onclick = async (event) => {
    await run(event.currentTarget);
    if (action.kind !== "decide" && action.kind !== "copy" && action.kind !== "handle") void loadInbox();
  };
  return button;
}

function renderAlerts(alerts) {
  const rows = [];
  $("cockpit-alerts-clear").hidden = alerts.length > 0;
  $("cockpit-alerts").classList.toggle("has-alerts", alerts.length > 0);
  // More than three of one kind collapse into one line that leads to the Work tab.
  for (const alert of GoWorkerLogic.groupAlerts(alerts, 3)) {
    const item = element("li", `cockpit-alert tone-${alert.tone}`);
    item.dataset.key = `${alert.kind}/${alert.taskId ?? alert.params?.id ?? ""}`;
    let text;
    if (alert.grouped) {
      text = tn(groupedAlertKeys[alert.kind], { count: alert.count });
    } else if (alert.kind === "provider") {
      const time = alert.countdown ? t(alert.countdown.key, alert.countdown.params) : t("cockpit.providers.back_unknown");
      text = t("cockpit.alert.provider", { id: alert.params.id, time });
    } else if (alert.kind === "stuck") {
      text = t("cockpit.alert.stuck", { ...alert.params, elapsed: spanText(alert.elapsedMs), budget: spanText(alert.budgetMs) });
    } else if (["budget", "quota"].includes(alert.kind) && alert.resumeAt) {
      text = t(`cockpit.alert.${alert.kind}_until`, { ...alert.params, time: formatDate(alert.resumeAt) });
    } else {
      text = t(`cockpit.alert.${alert.kind}`, alert.params);
    }
    const dot = element("span", "dot");
    dot.setAttribute("aria-hidden", "true");
    const copy = element("span", "cockpit-alert-text", text);
    for (const fact of alert.facts ?? []) copy.append(element("small", "cockpit-note", GoWorkerLogic.autonomyText(fact, t)));
    if (alert.reason) copy.append(element("small", "cockpit-note cockpit-alert-reason", GoWorkerLogic.firstLine(reasonText(alert.reason))));
    item.append(dot, copy);
    if (alert.grouped) {
      const review = element("button", "action-button", t("cockpit.alert.review"));
      review.type = "button";
      review.onclick = () => setTab("work");
      item.append(review);
    } else if (alert.taskId) {
      const open = element("button", "action-button", t("cockpit.alert.open"));
      open.type = "button";
      open.setAttribute("aria-label", t("cockpit.alert.open_aria", { id: alert.taskId }));
      open.onclick = () => openCockpitTask(alert.taskId);
      item.append(open);
    }
    if (!alert.grouped) {
      for (const action of alert.actions ?? []) item.append(alertActionButton(alert, action));
    }
    rows.push(item);
  }
  patchChildren($("cockpit-alert-list"), rows);
}

function renderProviders(gauges) {
  const rows = [];
  $("cockpit-providers-card").hidden = gauges.length === 0;
  for (const gauge of gauges) {
    const tone = gauge.state === "exhausted" ? "amber" : "neutral";
    const item = element("li", `cockpit-provider tone-${tone}`);
    const head = element("div", "cockpit-provider-head");
    const dot = element("span", "dot");
    dot.setAttribute("aria-hidden", "true");
    head.append(dot, element("strong", "", gauge.id), element("span", "cockpit-provider-state", t(`cockpit.providers.${gauge.state}`)));
    item.append(head);
    if (gauge.exhausted) {
      const back = gauge.countdown ? t("cockpit.providers.back", { time: t(gauge.countdown.key, gauge.countdown.params) }) : t("cockpit.providers.back_unknown");
      item.append(element("small", "cockpit-note", back));
    }
    item.append(element("small", "cockpit-note", gauge.members.length
      ? t("cockpit.providers.members", { members: gauge.members.join(", ") })
      : currentMembers ? t("cockpit.providers.nobody") : ""));
    rows.push(item);
  }
  if (currentProviders?.checked_at && gauges.length) {
    const foot = element("li", "cockpit-provider-foot");
    foot.append(element("small", "cockpit-note", t("cockpit.providers.checked", { time: formatTime(currentProviders.checked_at) })));
    rows.push(foot);
  }
  patchChildren($("cockpit-providers"), rows);
}

function renderLanes(lanes) {
  const rows = [];
  $("cockpit-lanes-card").hidden = lanes.length === 0;
  for (const lane of lanes) {
    const item = element("li", `cockpit-lane${lane.overBudget ? " tone-amber is-over" : ""}`);
    item.dataset.key = lane.taskId;
    const button = element("button", "cockpit-lane-button");
    button.type = "button";
    button.setAttribute("aria-label", t("cockpit.alert.open_aria", { id: lane.taskId }));
    button.onclick = () => openCockpitTask(lane.taskId);
    const step = lane.finishing ? t("cockpit.lanes.finishing") : lane.stepTotal
      ? t("cockpit.lanes.step", { n: lane.stepNumber, total: lane.stepTotal, step: lane.stepId ?? "—" })
      : t("cockpit.lanes.step_short", { n: lane.stepNumber });
    const parts = [step];
    if (lane.elapsedMs !== null && !lane.finishing) parts.push(t("cockpit.lanes.in_step", { time: spanText(lane.elapsedMs) }));
    const usage = usageByTask[lane.taskId];
    if (usage) parts.push(t("cockpit.lanes.tokens", { tokens: formatUsageTokens(usage) }));
    const head = element("span", "cockpit-lane-head");
    head.append(element("strong", "", lane.member ?? lane.profile ?? t("cockpit.lanes.unassigned")));
    if (lane.overBudget) head.append(element("span", "cockpit-over", t("cockpit.lanes.over")));
    button.append(head, element("span", "cockpit-lane-title", lane.title), element("small", "cockpit-note", parts.join(" · ")));
    item.append(button);
    rows.push(item);
  }
  patchChildren($("cockpit-lanes"), rows);
}

function renderWindowPicker() {
  const buttons = [];
  for (const hours of cockpitWindows) {
    const button = element("button", "action-button cockpit-window-button", t("cockpit.timeline.window_option", { hours }));
    button.type = "button";
    button.setAttribute("aria-pressed", String(hours === cockpitWindowHours));
    button.onclick = () => {
      cockpitWindowHours = hours;
      renderCockpit();
    };
    buttons.push(button);
  }
  patchChildren($("cockpit-window"), buttons);
}

function renderLegend() {
  const items = [];
  for (const outcome of cockpitOutcomes) {
    const item = element("li", "cockpit-legend-item");
    item.append(element("span", `tl-swatch outcome-${outcome}`), element("span", "", t(`cockpit.outcome.${outcome}`)));
    items.push(item);
  }
  for (const kind of cockpitMarks) {
    const item = element("li", "cockpit-legend-item");
    item.append(element("span", `tl-mark mark-${kind} tl-mark-static`), element("span", "", t(`cockpit.mark.${kind}`)));
    items.push(item);
  }
  patchChildren($("cockpit-legend"), items);
}

function renderTimeline(timeline) {
  const body = $("cockpit-timeline");
  const active = timeline.lanes.filter((lane) => lane.bars.length || lane.marks.length);
  $("cockpit-timeline-empty").hidden = active.length > 0;
  if (!active.length) {
    body.replaceChildren();
    return;
  }
  const span = timeline.end - timeline.start;
  const pct = (ms) => `${(Math.min(Math.max((ms - timeline.start) / span, 0), 1) * 100).toFixed(3)}%`;
  const axis = element("div", "tl-row tl-axis");
  const axisTrack = element("div", "tl-track");
  for (const tick of GoWorkerLogic.timelineTicks(timeline.start, timeline.end, 4)) {
    const last = tick.fraction === 1;
    const label = element("span", `tl-tick${last ? " is-now" : ""}`, last ? t("cockpit.timeline.now") : clockTime(tick.time));
    label.style.left = `${tick.fraction * 100}%`;
    axisTrack.append(label);
  }
  axis.append(element("div", "tl-label"), axisTrack);
  const rows = [axis];
  for (const lane of active) {
    const row = element("div", "tl-row");
    row.append(element("div", "tl-label", lane.member ?? lane.profile ?? t("cockpit.lanes.unassigned")));
    const track = element("div", "tl-track");
    for (const fraction of [0.25, 0.5, 0.75]) {
      const grid = element("span", "tl-grid");
      grid.style.left = `${fraction * 100}%`;
      track.append(grid);
    }
    // Concurrent tasks of one profile stack in sub-rows instead of hiding each other.
    const rowEnds = [];
    for (const bar of [...lane.bars].sort((a, b) => a.start - b.start)) {
      let sub = rowEnds.findIndex((end) => end <= bar.start);
      if (sub < 0) sub = rowEnds.length;
      rowEnds[sub] = bar.end;
      const node = element("button", `tl-bar outcome-${bar.outcome}${bar.ongoing ? " is-live" : ""}${bar.clipped ? " is-clipped" : ""}`);
      node.type = "button";
      // The Work tab reaches the same tasks from the keyboard, without a stop per bar.
      node.tabIndex = -1;
      node.dataset.key = `${bar.taskId}/${bar.step}/${bar.start}`;
      node.style.top = `${3 + sub * 22}px`;
      const left = (bar.start - timeline.start) / span;
      const width = Math.max((bar.end - bar.start) / span, 0.004);
      node.style.left = `${Math.min(left, 1 - 0.004) * 100}%`;
      node.style.width = `${Math.min(width, 1 - Math.min(left, 1 - 0.004)) * 100}%`;
      const text = t("cockpit.timeline.bar", { task: bar.title, step: bar.stepId ?? `#${bar.step + 1}`, outcome: t(`cockpit.outcome.${bar.outcome}`), duration: spanText(bar.end - bar.start) });
      node.title = text;
      node.setAttribute("aria-label", `${text}. ${t("cockpit.timeline.open_aria", { id: bar.taskId })}`);
      node.onclick = () => openCockpitTask(bar.taskId);
      track.append(node);
    }
    for (const mark of lane.marks) {
      const node = element("span", `tl-mark mark-${mark.kind}`);
      node.style.left = pct(mark.time);
      node.title = `${t(`cockpit.mark.${mark.kind}`)} · ${mark.title} · ${clockTime(mark.time)}`;
      track.append(node);
    }
    track.style.height = `${Math.max(rowEnds.length, 1) * 22 + 4}px`;
    row.append(track);
    rows.push(row);
  }
  patchChildren(body, rows);
}

function renderIntake(intake) {
  $("cockpit-intake-heading").textContent = t("cockpit.intake.heading", { hours: cockpitWindowHours });
  $("cockpit-intake-empty").hidden = intake.total > 0;
  const rows = [];
  for (const group of intake.groups) {
    const item = element("li", "cockpit-intake-group");
    const name = {
      you: () => t("cockpit.intake.you"),
      agent: () => t("cockpit.intake.agent"),
      trigger: () => t("cockpit.intake.trigger", { name: group.name }),
      token: () => t("cockpit.intake.token", { name: group.name }),
      coordinator: () => t("cockpit.intake.coordinator", { id: group.name }),
    }[group.kind]();
    const head = element("div", "cockpit-intake-head");
    head.append(element("strong", "", name), element("span", "numeric", tn("queue.count", { count: group.count })));
    item.append(head);
    for (const task of group.latest) {
      const open = element("button", "cockpit-link", `${task.id} · ${task.title}`);
      open.type = "button";
      open.dataset.key = task.id;
      open.setAttribute("aria-label", t("cockpit.alert.open_aria", { id: task.id }));
      open.onclick = () => openCockpitTask(task.id);
      item.append(open);
    }
    rows.push(item);
  }
  patchChildren($("cockpit-intake"), rows);
}

function renderAutonomyLog(tasks) {
  const rows = [];
  $("cockpit-log-empty").hidden = autonomyEvents.length > 0;
  const known = new Set(tasks.map((task) => task.id));
  for (const event of [...autonomyEvents].reverse()) {
    const entry = GoWorkerLogic.autonomyEntry(event);
    const item = element("li", `cockpit-log-row tone-${entry.tone}`);
    item.dataset.key = event.seq;
    const body = element("div", "cockpit-log-body");
    body.append(timestamp(entry.at), element("strong", "", GoWorkerLogic.autonomyText(entry, t)));
    for (const fact of entry.facts) body.append(element("small", "cockpit-note", GoWorkerLogic.autonomyText(fact, t, formatDate)));
    item.append(body);
    if (known.has(entry.taskId)) {
      const open = element("button", "action-button", entry.taskId);
      open.type = "button";
      open.setAttribute("aria-label", t("cockpit.alert.open_aria", { id: entry.taskId }));
      open.onclick = () => openCockpitTask(entry.taskId);
      item.append(open);
    }
    rows.push(item);
  }
  patchChildren($("cockpit-log"), rows);
}

// The header chip is separate from Pause all: dispatch can run while nothing may start on its own.
function renderAutonomyChip(pause) {
  const chip = $("autonomy-chip");
  chip.hidden = !pause;
  if (!pause) return;
  const by = actorText(pause.by);
  const detail = t(pause.why ? "autonomy.chip_title" : "autonomy.chip_title_plain", { who: by, why: pause.why });
  chip.title = detail;
  chip.setAttribute("aria-label", `${t("autonomy.chip")}. ${detail}`);
}

// cockpitSoon redraws the Cockpit once for all the news of a moment.
let cockpitPending = 0;

function cockpitSoon() {
  cockpitPending ||= setTimeout(() => {
    cockpitPending = 0;
    renderCockpit();
  }, 100);
}

function renderCockpit() {
  const section = $("cockpit");
  if (!currentSnapshot) {
    section.hidden = true;
    return;
  }
  section.hidden = false;
  const autonomy = currentSnapshot.hub.autonomy_paused;
  renderAutonomyChip(autonomy);
  // Opening the tab draws it again.
  if (activeTab !== "cockpit") return;
  const now = Date.now();
  const tasks = currentSnapshot.tasks ?? [];
  const approvals = currentSnapshot.approvals ?? [];
  const workflows = currentSnapshot.workflows ?? {};
  const lanes = GoWorkerLogic.cockpitLanes({ tasks, eventsByTask: taskEvents, workflows, members: currentMembers, nowMs: now });
  const gauges = GoWorkerLogic.providerGauges({ report: currentProviders, members: currentMembers, profiles: currentConfig?.profiles, nowMs: now });
  renderAlerts(GoWorkerLogic.cockpitAlerts({ inbox: currentInbox, tasks, gauges, lanes, autonomy }));
  renderIntake(GoWorkerLogic.intake({ tasks, eventsByTask: taskEvents, nowMs: now, windowMs: cockpitWindowHours * 3600000 }));
  renderAutonomyLog(tasks);
  renderKpis(GoWorkerLogic.cockpitKpis({ tasks, approvals, members: currentMembers, workflows, usage: currentUsage, eventsByTask: taskEvents, nowMs: now }));
  renderProviders(gauges);
  renderLanes(lanes);
  // Panels without data stay hidden instead of announcing work that is not there.
  $("cockpit-timeline-card").hidden = tasks.length === 0;
  renderWindowPicker();
  renderLegend();
  const order = (currentMembers ?? []).filter((member) => member.role === "coordinator").flatMap((member) => [member.name, member.profile]);
  const stepped = tasks.map((task) => ({ ...task, steps: taskSteps.get(task.id) ?? task.steps }));
  renderTimeline(GoWorkerLogic.buildTimeline({ tasks: stepped, eventsByTask: taskEvents, workflows, members: currentMembers, nowMs: now, windowMs: cockpitWindowHours * 3600000, order }));
}

// Relative times and countdowns move without new events, so redraw on a slow tick while the Cockpit or Work tab is visible.
function startCockpitTimer() {
  if (cockpitTimer) return;
  cockpitTimer = setInterval(() => {
    if (document.hidden) return;
    if (activeTab === "work" && currentSnapshot) {
      // Waiting ages move without new events.
      renderQueue(currentSnapshot.tasks, currentSnapshot.approvals);
      return;
    }
    if (activeTab === "team") {
      // Elapsed step times on the Team cards move without new events.
      refreshTeamActivity();
      return;
    }
    if (activeTab !== "cockpit") return;
    if (!currentMembers) void loadRoster();
    void loadCockpitSources(false);
    renderCockpit();
  }, cockpitTickMs);
}
