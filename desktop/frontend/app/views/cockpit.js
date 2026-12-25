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
    renderBoard();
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

// metric is one figure of the summary: what it counts, the number, and one line that explains it.
// Every figure leads to the screen with its detail.
function metric({ label: labelKey, value, unit, tone, notes, open, openLabel }) {
  const node = element("button", "metric");
  node.type = "button";
  node.title = t(openLabel);
  node.onclick = open;
  const figure = element("span", `metric-figure${tone ? ` tone-${tone}` : ""}`);
  figure.append(element("strong", "numeric", value), ` ${t(unit)}`);
  node.append(element("span", "metric-label", t(labelKey)), figure, element("span", "cockpit-note", notes.filter(Boolean).join(" · ")));
  return node;
}

function renderKpis({ agents, tasks, tokens }) {
  const some = (key, count) => (count ? tn(key, { count }) : "");
  const total = ({ fresh, cached, out }) => compactNumber(fresh + cached + out);
  patchChildren($("cockpit-kpis"), [
    {
      label: "cockpit.kpi.agents", value: formatNumber(agents.counts.working), unit: "cockpit.kpi.agents_working", tone: agents.counts.working ? "blue" : "",
      notes: [
        agents.rosterKnown ? tn("cockpit.kpi.agents_idle", { count: agents.counts.idle }) : t("cockpit.kpi.agents_no_roster"),
        some("cockpit.kpi.agents_waiting", agents.counts.waiting),
        some("cockpit.kpi.agents_paused", agents.counts.paused),
      ],
      open: () => setTab("team"), openLabel: "cockpit.kpi.agents_open",
    },
    {
      label: "cockpit.kpi.tasks", value: formatNumber(tasks.running), unit: "cockpit.kpi.tasks_running", tone: tasks.running ? "blue" : "",
      notes: [tn("cockpit.kpi.tasks_queued", { count: tasks.queued }), some("cockpit.kpi.tasks_failures", tasks.failures)],
      open: () => setTab("work"), openLabel: "cockpit.kpi.tasks_open",
    },
    {
      label: "cockpit.kpi.tokens_today", value: tokens.available ? total(tokens.today) : "—", unit: "cockpit.kpi.tokens_label",
      notes: tokens.available
        ? [t("cockpit.kpi.tokens_in_week", { count: total(tokens.week) }),
          // Subscriptions report no cost, so it only shows when the daemon knows one.
          tokens.week.costKnown && GoWorkerLogic.formatCost(tokens.week.cost, formatDecimal)]
        : [t("cockpit.kpi.tokens_unavailable")],
      open: openUsageDialog, openLabel: "cockpit.kpi.tokens_open",
    },
  ].map(metric));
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
  decision_needed: "cockpit.alert.group.decision_needed",
  coordinator: "cockpit.alert.group.coordinator",
  rail_blocked: "cockpit.alert.group.rail_blocked",
  needs_human: "cockpit.alert.group.needs_human",
  budget: "cockpit.alert.group.budget",
  delivery: "cockpit.alert.group.delivery",
  ready: "cockpit.alert.group.ready",
  trigger: "cockpit.alert.group.trigger",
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

// The actions the desktop can do run as they do in task detail; the rest copy their command.
function alertActionButton(alert, action) {
  const id = encodeURIComponent(alert.taskId);
  const label = action.kind === "copy" ? t(action.labelKey, { verb: action.verb }) : t(action.labelKey);
  const button = element("button", "action-button", label);
  button.type = "button";
  const run = {
    repin: () => sendAction(`./tasks/${id}/repin`, undefined, t("task.repin_requested", { id: alert.taskId })),
    resume: () => sendAction("./resume", undefined, t("hub.resumed")),
    autonomy_resume: resumeAutonomy,
    handle: (opener) => openHandleDialog(alert.taskId, opener),
    retry: (opener) => retryTask(alert.taskId, opener),
    cancel: () => sendAction(`./tasks/${id}/cancel`, undefined, t("task.cancel_requested", { id: alert.taskId })),
    copy: () => copyCommand(action.command),
    trigger: () => showTrigger(alert.params.workflow, alert.params.id),
  }[action.kind];
  if (action.kind === "copy") {
    button.title = t("cockpit.alert.copy_title", { command: action.command });
    button.setAttribute("aria-label", `${label}. ${t("cockpit.alert.copy_title", { command: action.command })}`);
  } else if (action.kind === "trigger") {
    button.setAttribute("aria-label", `${label} · ${alert.params.workflow}`);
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
    if (!["copy", "handle", "trigger"].includes(action.kind)) void loadInbox();
  };
  return button;
}

// mainAlertAction is the one thing to do for a matter that is settled inside its task or its tab.
function mainAlertAction(alert) {
  if (alert.grouped) return { label: "cockpit.alert.review", run: () => setTab(alert.kind === "trigger" ? "workflows" : "work") };
  const kinds = (alert.actions ?? []).map(({ kind }) => kind);
  if (kinds.includes("decide")) return { label: "cockpit.alert.review", run: () => openTask(alert.taskId) };
  if (kinds.includes("path")) return { label: "paths.choose", run: () => openQuestion(alert.taskId) };
  if (alert.kind === "ready") return { label: "cockpit.alert.see_work", run: () => openTask(alert.taskId) };
  if (alert.kind === "failed") return { label: "cockpit.alert.see_failure", run: () => openTask(alert.taskId) };
  return null;
}

function renderAlerts(alerts, oldestApprovalMs) {
  const rows = [];
  $("cockpit-alerts-oldest").textContent = oldestApprovalMs === null ? "" : t("cockpit.kpi.approvals_oldest", { age: spanText(oldestApprovalMs) });
  $("cockpit-alerts-clear").hidden = alerts.length > 0;
  $("cockpit-alerts").classList.toggle("has-alerts", alerts.length > 0);
  // Work that only waits to be delivered is good news.
  $("cockpit-alerts").classList.toggle("is-good", alerts.length > 0 && alerts.every(({ kind }) => kind === "ready"));
  // More than three of one kind collapse into one line that leads to the Work tab.
  for (const alert of GoWorkerLogic.groupAlerts(alerts, 3)) {
    const item = element("li", `cockpit-alert tone-${alert.tone}`);
    item.dataset.key = `${alert.kind}/${alert.taskId ?? alert.params?.id ?? ""}`;
    let text;
    if (alert.grouped) {
      text = tn(groupedAlertKeys[alert.kind], { count: alert.count });
    } else if (alert.kind === "provider") {
      const time = alert.countdown ? t(alert.countdown.key, alert.countdown.params) : t("cockpit.providers.back_unknown");
      text = t("cockpit.alert.provider", { id: providerName(alert.params.id), time });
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
    if (alert.reason) copy.append(element("small", "cockpit-note cockpit-alert-reason", GoWorkerLogic.firstLine(alert.kind === "trigger" ? triggerErrorWords(alert.reason) : reasonText(alert.reason))));
    item.append(dot, copy);
    // Each matter has one way in, and only the first one is filled: the rest of the choices wait inside.
    const main = mainAlertAction(alert);
    if (main) {
      const button = element("button", `action-button alert-main${rows.length ? "" : " action-primary"}`, t(main.label));
      button.type = "button";
      if (alert.taskId) button.setAttribute("aria-label", `${t(main.label)} · ${alert.params?.title ?? alert.taskId}`);
      button.onclick = main.run;
      item.append(button);
    } else {
      if (alert.taskId) {
        const open = element("button", "action-button", t("cockpit.alert.open"));
        open.type = "button";
        open.setAttribute("aria-label", t("cockpit.alert.open_aria", { id: alert.taskId }));
        open.onclick = () => openTask(alert.taskId);
        item.append(open);
      }
      for (const action of alert.actions ?? []) item.append(alertActionButton(alert, action));
    }
    rows.push(item);
  }
  patchChildren($("cockpit-alert-list"), rows);
}

function renderProviders(gauges) {
  const rows = [];
  $("cockpit-providers-card").hidden = gauges.length === 0;
  // While all of them work, their names are enough.
  const allReady = gauges.length > 1 && gauges.every(({ state }) => state === "signed_in");
  if (allReady) {
    const item = element("li", "cockpit-provider tone-green");
    item.dataset.key = "ready";
    const dot = element("span", "dot");
    dot.setAttribute("aria-hidden", "true");
    const name = element("span", "cockpit-provider-name");
    name.append(element("strong", "", gauges.map(({ id }) => providerName(id)).join(", ")));
    item.append(dot, name, element("span", "cockpit-provider-state", t("cockpit.providers.signed_in")));
    rows.push(item);
  }
  for (const gauge of allReady ? [] : gauges) {
    const item = element("li", `cockpit-provider tone-${gauge.tone}`);
    item.dataset.key = gauge.id;
    const dot = element("span", "dot");
    dot.setAttribute("aria-hidden", "true");
    const used = gauge.members.length ? tn("cockpit.providers.members", { count: gauge.members.length })
      : currentMembers ? t("cockpit.providers.nobody") : "";
    const back = !gauge.exhausted ? ""
      : gauge.countdown ? t("cockpit.providers.back", { time: t(gauge.countdown.key, gauge.countdown.params) }) : t("cockpit.providers.back_unknown");
    const name = element("span", "cockpit-provider-name");
    name.title = gauge.members.join(", ");
    name.append(element("strong", "", providerName(gauge.id)), element("small", "cockpit-note", used));
    const state = element("span", "cockpit-provider-state", t(`cockpit.providers.${gauge.state}`));
    if (back) state.append(element("small", "cockpit-note", back));
    item.append(dot, name, state);
    rows.push(item);
  }
  patchChildren($("cockpit-providers"), rows);
  $("cockpit-providers-checked").textContent = currentProviders?.checked_at ? t("cockpit.providers.checked", { time: formatTime(currentProviders.checked_at) }) : "";
}

// laneTrack draws the steps of a task as short lines: done, the one at work, and the ones to come.
function laneTrack({ stepNumber, stepTotal, finishing, still = false }) {
  const track = element("span", `lane-track${still ? " is-still" : ""}`);
  track.setAttribute("aria-hidden", "true");
  for (let n = 1; n <= (stepTotal ?? 0); n++) {
    track.append(element("span", finishing || n < stepNumber ? "is-done" : n === stepNumber ? "is-current" : ""));
  }
  return track;
}

function renderLanes(lanes) {
  const rows = [];
  $("cockpit-lanes-card").hidden = lanes.length === 0;
  for (const lane of lanes) {
    const item = element("li");
    item.dataset.key = lane.taskId;
    const button = element("button", "row-button");
    button.type = "button";
    button.setAttribute("aria-label", t("cockpit.alert.open_aria", { id: lane.taskId }));
    button.onclick = () => openTask(lane.taskId);
    const step = lane.finishing ? t("cockpit.lanes.finishing") : lane.stepTotal
      ? t("cockpit.lanes.step", { n: lane.stepNumber, total: lane.stepTotal, step: lane.stepId ?? "—" })
      : lane.stepNumber === null ? lane.stepId ?? "—" : t("cockpit.lanes.step_short", { n: lane.stepNumber });
    const parts = [step];
    if (lane.elapsedMs !== null && !lane.finishing) parts.push(t("cockpit.lanes.in_step", { time: spanText(lane.elapsedMs) }));
    const usage = usageByTask[lane.taskId];
    if (usage) parts.push(t("cockpit.lanes.tokens", { tokens: formatUsageTokens(usage) }));
    const head = element("span", "row-head tone-blue");
    const avatar = element("span", "member-avatar lane-avatar", (lane.member ?? lane.profile ?? "?").slice(0, 2).toUpperCase());
    avatar.setAttribute("aria-hidden", "true");
    button.append(avatar);
    head.append(element("strong", "", lane.member ?? lane.profile ?? t("cockpit.lanes.unassigned")));
    if (lane.overBudget) head.append(element("span", "cockpit-over", t("cockpit.lanes.over")));
    button.append(head, element("span", "cockpit-lane-title", lane.title), element("small", "cockpit-note", parts.join(" · ")), laneTrack(lane));
    item.append(button);
    rows.push(item);
  }
  patchChildren($("cockpit-lanes"), rows);
}

function renderWindowPicker() {
  const buttons = [];
  for (const hours of cockpitWindows) {
    const button = element("button", "cockpit-window-button", t("cockpit.timeline.window_option", { hours }));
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

// The legend explains only what the timeline shows now.
function renderLegend(lanes) {
  const shown = new Set(lanes.flatMap((lane) => [...lane.bars.map((bar) => bar.outcome), ...lane.marks.map((mark) => mark.kind)]));
  const entry = (swatch, key) => {
    const item = element("li", "cockpit-legend-item");
    item.append(element("span", swatch), element("span", "", t(key)));
    return item;
  };
  patchChildren($("cockpit-legend"), [
    ...cockpitOutcomes.filter((outcome) => shown.has(outcome)).map((outcome) => entry(`tl-swatch outcome-${outcome}`, `cockpit.outcome.${outcome}`)),
    ...cockpitMarks.filter((kind) => shown.has(kind)).map((kind) => entry(`tl-mark mark-${kind} tl-mark-static`, `cockpit.mark.${kind}`)),
  ]);
}

function renderTimeline(timeline) {
  const body = $("cockpit-timeline");
  const active = timeline.lanes.filter((lane) => lane.bars.length || lane.marks.length);
  $("cockpit-timeline-empty").hidden = active.length > 0;
  renderLegend(active);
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
      node.onclick = () => openTask(bar.taskId);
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
      open.onclick = () => openTask(task.id);
      item.append(open);
    }
    rows.push(item);
  }
  patchChildren($("cockpit-intake"), rows);
}

const autonomyLogLimit = 5;
let autonomyLogOpen = false;

function renderAutonomyLog(tasks) {
  const rows = [];
  $("cockpit-log-empty").hidden = autonomyEvents.length > 0;
  const known = new Set(tasks.map((task) => task.id));
  const events = [...autonomyEvents].reverse();
  for (const event of autonomyLogOpen ? events : events.slice(0, autonomyLogLimit)) {
    const entry = GoWorkerLogic.autonomyEntry(event);
    const item = element("li", "cockpit-log-row");
    item.dataset.key = event.seq;
    const opens = known.has(entry.taskId);
    const row = element(opens ? "button" : "div", "row-button");
    if (opens) {
      row.type = "button";
      row.title = t("cockpit.alert.open_aria", { id: entry.taskId });
      row.onclick = () => openTask(entry.taskId);
    }
    const head = element("span", `row-head tone-${entry.tone}`);
    const dot = element("span", "dot");
    dot.setAttribute("aria-hidden", "true");
    head.append(dot, element("strong", "", GoWorkerLogic.autonomyText(entry, t)), timestamp(entry.at));
    const facts = entry.facts.map((fact) => GoWorkerLogic.autonomyText(fact, t, formatDate));
    row.append(head, element("small", "cockpit-note", [opens ? entry.taskId : "", ...facts].filter(Boolean).join(" · ")));
    item.append(row);
    rows.push(item);
  }
  patchChildren($("cockpit-log"), rows);
  const more = $("cockpit-log-more");
  more.hidden = events.length <= autonomyLogLimit;
  more.setAttribute("aria-expanded", String(autonomyLogOpen));
  more.textContent = autonomyLogOpen ? t("cockpit.log.less") : tn("cockpit.log.more", { count: events.length - autonomyLogLimit });
  more.onclick = () => {
    autonomyLogOpen = !autonomyLogOpen;
    renderAutonomyLog(currentSnapshot?.tasks ?? []);
  };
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

// hasHistory says whether the work goes back an hour: a shorter time line is one bar at its end.
function hasHistory(tasks, now) {
  return tasks.some(({ id }) => {
    const first = taskEvents.get(id)?.[0];
    return first && now - Date.parse(first.at) >= 3600000;
  });
}

const firstStepsKey = "goworker.first_steps";
let firstStepsHidden = storedChoice(firstStepsKey) === "hidden";

// renderFirstSteps leads a new person through one whole turn. It goes away by itself when they did it.
function renderFirstSteps(tasks, approvals) {
  const waiting = tasks.find(({ status }) => status === "awaiting_approval");
  const steps = GoWorkerLogic.firstSteps({ workflows: currentSnapshot.workflows, tasks, approvals });
  const card = $("first-steps");
  card.hidden = firstStepsHidden || steps.every(({ done }) => done);
  if (card.hidden) return;
  $("first-steps-hide").onclick = () => {
    firstStepsHidden = true;
    storeChoice(firstStepsKey, "hidden");
    card.hidden = true;
  };
  const next = steps.find(({ done }) => !done);
  patchChildren($("first-steps-list"), steps.map(({ id, done }) => {
    const item = element("li", `first-step${done ? " is-done" : ""}${id === next.id ? " is-next" : ""}`);
    item.dataset.key = id;
    const mark = element("span", "first-step-mark");
    mark.setAttribute("aria-hidden", "true");
    if (done) mark.append(icon("done"));
    const text = element("span", "first-step-text", t(`first.${id}`));
    if (done) text.append(element("span", "sr-only", ` (${t("first.done")})`));
    item.append(mark, text);
    const run = id !== next.id ? null
      : id === "task" ? () => $("new-task-button").click()
        : id === "approve" && waiting ? () => openTask(waiting.id) : null;
    if (run) {
      const button = element("button", "action-button action-primary", t(id === "task" ? "new.title" : "cockpit.alert.open"));
      button.type = "button";
      if (id === "task") {
        button.dataset.needsDaemon = "";
        button.disabled = !daemonLive();
      }
      button.onclick = run;
      item.append(button);
    }
    return item;
  }));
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
  const kpis = GoWorkerLogic.cockpitKpis({ tasks, approvals, members: currentMembers, workflows, usage: currentUsage, eventsByTask: taskEvents, nowMs: now });
  renderAlerts(GoWorkerLogic.cockpitAlerts({ inbox: currentInbox, tasks, gauges, lanes, autonomy }), kpis.approvals.oldestMs);
  renderIntake(GoWorkerLogic.intake({ tasks, eventsByTask: taskEvents, nowMs: now, windowMs: cockpitWindowHours * 3600000 }));
  renderAutonomyLog(tasks);
  renderKpis(kpis);
  renderProviders(gauges);
  renderLanes(lanes);
  // Panels without data stay hidden instead of announcing work that is not there.
  $("cockpit-timeline-card").hidden = !hasHistory(tasks, now);
  $("cockpit").classList.toggle("is-new", tasks.length === 0);
  renderFirstSteps(tasks, approvals);
  renderWindowPicker();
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
      renderBoard();
      if (shownTaskId) updateSummaryTimes(taskEvents.get(shownTaskId) ?? []);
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
