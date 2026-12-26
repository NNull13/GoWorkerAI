"use strict";

let flightLogHours = 6;
const openFlightHours = new Set();
const flightTones = { working: "blue", needs_you: "amber", paused: "amber", failed: "red",
  delivery_failed: "red", to_deliver: "green", delivered: "green", done: "green" };

function flightLogSummary(counts) {
  return Object.entries(counts).filter(([, count]) => count > 0)
    .map(([kind, count]) => tn(`log.summary.${kind}`, { count })).join(" · ") || t("log.quiet");
}

function flightDayText(at, nowMs) {
  const day = GoWorkerLogic.flightDay(at, nowMs);
  return day === "date" ? dateFormatter({ month: "short", day: "numeric", year: "numeric" }).format(at) : t(`log.day.${day}`);
}

function flightTime(at, nowMs) {
  const value = new Date(at).toISOString();
  const today = GoWorkerLogic.flightDay(at, nowMs) === "today";
  return timestamp(value, () => today ? clockTime(at) : t("log.date_time", { day: flightDayText(at, nowMs), time: clockTime(at) }));
}

function flightWords(row) {
  const { outcome, reason, into, conflicts, approved, failedBefore } = row;
  let note;
  if (outcome === "delivered" && into) note = t("log.into", { branch: into });
  else if (outcome === "delivery_failed" || outcome === "failed") note = failureWords({ kind: outcome === "failed" ? "failed" : "delivery", item: { reason, conflicts }, taskId: row.task.id });
  else if (outcome === "needs_you" && has(`log.wait.${reason}`)) note = t(`log.wait.${reason}`);
  else if (outcome === "needs_you" && row.task.status === "awaiting_approval") note = t("log.note.needs_you");
  else if (outcome !== "paused" && reason) note = GoWorkerLogic.firstLine(reasonText(reason));
  else if (!approved) note = t(`log.note.${outcome}`);
  return [approved ? t("log.approved") : "", note, failedBefore ? t("log.failed_before") : ""].filter(Boolean).join(" · ");
}

function flightPeople(worked) {
  return worked.map(([name, ms]) => ms > 0 ? t("log.person_time", { name, time: crewAge(ms) }) : name).join(" · ");
}

function flightLine(tag, tone, stamp, state, copy, people) {
  const line = element(tag, `log-line tone-${tone}`);
  stamp.className = "log-stamp numeric";
  const point = element("span", "log-point");
  point.setAttribute("aria-hidden", "true");
  line.append(stamp, point, element("span", "log-state", state), copy);
  if (people) line.append(element("span", "log-people", people));
  return line;
}

function flightTaskRow(row, nowMs) {
  const { task, title, outcome } = row;
  const item = element("li", "log-item");
  item.dataset.key = task.id;
  const copy = element("span", "log-copy");
  copy.append(element("strong", "", title), element("span", "log-note", flightWords(row)));
  const button = flightLine("button", flightTones[outcome], flightTime(row.at, nowMs),
    t(`log.state.${outcome}`), copy, flightPeople(row.worked));
  button.type = "button";
  button.dataset.focus = "log-task/" + task.id;
  button.onclick = () => openTask(task.id);
  item.append(button);
  return item;
}

function flightStretch({ hours, rows, counts }, nowMs, focusedTask) {
  const end = hours[0], start = hours.at(-1);
  const item = element("li", "log-item");
  item.dataset.key = "hours/" + start;
  const range = t(start === end ? "log.hour" : "log.hours", {
    start: formatNumber(new Date(start).getHours()), end: formatNumber(new Date(end).getHours()),
  });
  const stamp = element("span", "", flightDayText(end, nowMs));
  const label = element(rows.length ? "strong" : "span", "log-copy", flightLogSummary(counts));
  const line = flightLine(rows.length ? "button" : "div", "neutral", stamp, range, label);
  item.append(line);
  if (!rows.length) return item;
  const list = element("ol", "log-list log-group");
  list.id = "log-hours-" + start;
  line.type = "button";
  line.dataset.focus = item.dataset.key;
  line.setAttribute("aria-controls", list.id);
  line.append(icon("chevron"));
  if (rows.some(({ task }) => "log-task/" + task.id === focusedTask)) hours.forEach((hour) => openFlightHours.add(hour));
  const expanded = hours.some((hour) => openFlightHours.has(hour));
  line.setAttribute("aria-expanded", String(expanded));
  list.hidden = !expanded;
  line.onclick = (event) => {
    if (expanded && event?.currentTarget.nextElementSibling.contains(document.activeElement)) {
      event.currentTarget.focus({ preventScroll: true });
    }
    for (const hour of hours) {
      if (expanded) openFlightHours.delete(hour);
      else openFlightHours.add(hour);
    }
    renderCockpit(true);
  };
  if (!list.hidden) list.append(...rows.map((row) => flightTaskRow(row, nowMs)));
  item.append(list);
  return item;
}

function renderFlightLog(input) {
  const { nowMs } = input;
  const { counts, working, recent, stretches, last } = GoWorkerLogic.flightLog({
    ...input, ready: GoWorkerLogic.readyIds(currentInbox),
  }, flightLogHours);
  const open = renderCockpitSection("log", "log-toggle", "log-content", true);
  // What waits or is paused stands higher on the page.
  $("log-summary").textContent = flightLogSummary({ ...counts, paused: 0, needs_you: 0 });
  const picker = $("cockpit-window");
  picker.hidden = !open;
  if (!open) return;
  patchChildren(picker, [1, 6, 24].map((hours) => {
    const button = element("button", "", t("cockpit.window_option", { hours: formatNumber(hours) }));
    button.type = "button";
    button.dataset.key = button.dataset.focus = "log-period/" + hours;
    button.setAttribute("aria-pressed", String(hours === flightLogHours));
    button.onclick = () => {
      flightLogHours = hours;
      renderCockpit(true);
    };
    return button;
  }));
  const empty = $("log-empty");
  empty.hidden = recent.length > 0 || working.length > 0;
  empty.textContent = tn("log.empty", { count: flightLogHours });
  const rows = [];
  if (working.length) {
    const item = element("li", "log-item");
    item.dataset.key = "now";
    const names = working.map(([name]) => name);
    const list = new Intl.ListFormat(languages[language]).format(names);
    item.append(flightLine("div", "blue", element("span", "", t("log.now")), t("log.state.working"),
      element("strong", "log-copy", tn("log.working", { count: names.length, names: list })),
      flightPeople(working.filter(([, activity]) => activity.elapsedMs > 0).map(([name, activity]) => [name, activity.elapsedMs]))));
    rows.push(item);
  }
  rows.push(...recent.map((row) => flightTaskRow(row, nowMs)));
  const focusedTask = document.activeElement?.dataset?.focus;
  for (const hour of openFlightHours) if (hour < nowMs - 25 * 3600000) openFlightHours.delete(hour);
  rows.push(...stretches.map((stretch) => flightStretch(stretch, nowMs, focusedTask)));
  patchChildren($("log-list"), rows);
  $("log-last").hidden = empty.hidden || !last;
  patchChildren($("log-last-list"), !empty.hidden && last ? [flightTaskRow(last, nowMs)] : []);
}
