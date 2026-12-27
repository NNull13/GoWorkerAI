"use strict";

// The timeline under the board: what each task did, from the events that the window has.

const timelineKey = "goworker.timeline";
const timelineRangeKey = "goworker.timelineRange";
const timelineRanges = { "6h": 6 * 3600000, "24h": 24 * 3600000, "7d": 7 * 86400000 };
const timelinePage = 12;
let timelineLimit = timelinePage;
let timelineOpen = storedChoice(timelineKey) !== "closed";
let timelineRange = Object.hasOwn(timelineRanges, storedChoice(timelineRangeKey)) ? storedChoice(timelineRangeKey) : "6h";

function timelineMoment(ms) {
  const long = timelineRange === "7d";
  return new Intl.DateTimeFormat(languages[language], { ...(long ? { day: "numeric", month: "short" } : {}), hour: "2-digit", minute: "2-digit" }).format(ms);
}

function timelineBar(span, from, rangeMs) {
  const bar = element("i", { w: "is-waiting", you: "is-you" }[span.kind] ?? "");
  // The end of a task is a mark: it has no length of its own.
  const width = Math.max((span.to - span.from) / rangeMs * 100, span.kind === "red" || span.kind === "green" ? 1.5 : .4);
  bar.style.left = Math.min((span.from - from) / rangeMs * 100, 100 - width) + "%";
  bar.style.width = width + "%";
  if (span.kind !== "w" && span.kind !== "you") bar.style.setProperty("--tone", `var(--${span.kind})`);
  const who = span.who || t(`timeline.span.${span.kind}`);
  bar.title = t("timeline.span_title", { who, from: timelineMoment(span.from), to: timelineMoment(span.to) });
  return bar;
}

function timelineHead(data) {
  const head = element("div", "line-head");
  head.dataset.key = "head";
  const heading = element("h3");
  const toggle = element("button", "section-toggle", t("timeline.title"));
  toggle.type = "button";
  toggle.setAttribute("aria-expanded", String(timelineOpen));
  toggle.onclick = () => {
    timelineOpen = !timelineOpen;
    storeChoice(timelineKey, timelineOpen ? "open" : "closed");
    renderTimeline();
  };
  heading.append(toggle);
  const words = [tn("timeline.running", { count: data.running })];
  if (data.partial) words.push(t("timeline.partial"));
  const ranges = element("div", "segmented");
  ranges.setAttribute("role", "group");
  ranges.setAttribute("aria-label", t("cockpit.window"));
  ranges.append(...Object.keys(timelineRanges).map((range) => {
    const button = element("button", "", t(`timeline.range.${range}`));
    button.type = "button";
    button.setAttribute("aria-pressed", String(range === timelineRange));
    button.onclick = () => {
      timelineRange = range;
      storeChoice(timelineRangeKey, range);
      renderTimeline();
    };
    return button;
  }));
  head.append(heading, element("p", "numeric", words.join(" · ")), ranges);
  return head;
}

function renderTimeline() {
  if (activeTab !== "work" || selectedTaskId !== null || !currentSnapshot) return;
  const section = $("work-timeline");
  const tasks = GoWorkerLogic.filterTasks(currentSnapshot.tasks, filterProject);
  section.hidden = tasks.length === 0;
  const nowMs = Date.now();
  const rangeMs = timelineRanges[timelineRange];
  const from = nowMs - rangeMs;
  const data = GoWorkerLogic.timelineRows({ tasks, eventsByTask: taskEvents, workflows: currentSnapshot.workflows, members: currentMembers, nowMs, rangeMs });
  const parts = [timelineHead(data)];
  if (timelineOpen) {
    const grid = element("div", "line-grid");
    grid.dataset.key = "grid";
    const axis = element("div", "line-axis");
    axis.append(...Array.from({ length: 7 }, (_, i) => element("span", "", i === 6 ? t("timeline.now") : timelineMoment(from + rangeMs * i / 6))));
    grid.append(axis);
    for (const row of data.rows.slice(0, timelineLimit)) {
      const name = element("button", "line-name", row.title);
      name.type = "button";
      name.title = row.title;
      name.dataset.task = row.taskId;
      name.onclick = () => openTask(row.taskId);
      const track = element("div", "line-track");
      track.dataset.task = row.taskId;
      track.onclick = () => openTask(row.taskId);
      track.append(...row.spans.map((span) => timelineBar(span, from, rangeMs)));
      grid.append(name, track);
    }
    parts.push(grid);
    if (data.rows.length > timelineLimit) {
      const more = element("button", "action-button", t("timeline.more"));
      more.type = "button";
      more.dataset.key = "more";
      more.onclick = () => {
        timelineLimit += timelinePage;
        renderTimeline();
      };
      parts.push(more);
    }
    const key = element("p", "line-key");
    key.dataset.key = "key";
    key.append(...[["blue", "blue"], ["violet", "violet"], ["amber", "paused"], ["red", "red"], ["green", "green"]].map(([tone, word]) => {
      const item = element("span");
      const mark = element("i");
      mark.style.setProperty("--tone", `var(--${tone})`);
      item.append(mark, t(`timeline.key.${word}`));
      return item;
    }));
    parts.push(key);
  }
  patchChildren(section, parts);
}

// The ends of the open bars move without new events.
if (typeof setInterval === "function") setInterval(() => {
  if (!document.hidden) renderTimeline();
}, 60000);
