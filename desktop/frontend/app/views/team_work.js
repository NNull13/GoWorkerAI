"use strict";

// How well the team works: a summary per row, a page for each member, and a comparison of members or models.

let teamView = "members"; // members, member or compare
let teamWork = null; // the rows of GET /team/work for teamWorkDays
let teamWorkDays = 30;
let teamWorkMember = "";
let teamWorkRequest = 0;
let teamWorkFailed = false;
let compareBy = "model";
let compareRole = "";
let compareFlow = "";
let workHistoryAll = false;

const historyRows = 10;

async function loadTeamWork() {
  const mine = ++teamWorkRequest;
  let work = null;
  try {
    work = (await request(`./team/work?days=${teamWorkDays}`)).work;
  } catch {
    // The roster and the pages say that the results are not available.
  }
  if (mine !== teamWorkRequest) return;
  teamWork = work;
  teamWorkFailed = work === null;
  if (teamConfigLoaded) renderTeam();
}

function openTeamView(view, member = "") {
  teamView = view;
  teamWorkMember = member;
  workHistoryAll = false;
  renderTeam();
  window.scrollTo(0, 0);
  if (view === "member") $("team-work").querySelector("button")?.focus({ preventScroll: true });
}

function percentText(share) {
  return new Intl.NumberFormat(languages[language], { style: "percent", maximumFractionDigits: 0 }).format(share);
}

function outOf(part, total) {
  return t("work.of", { part: formatNumber(part), total: formatNumber(total) });
}

function workTime(ms) {
  return GoWorkerLogic.formatStepDuration(ms, t, formatNumber);
}

// workBar shows the parts of a total. Its words are in the label, so colour is not the only sign.
function workBar(parts) {
  const bar = element("div", "work-bar");
  bar.setAttribute("role", "img");
  bar.setAttribute("aria-label", parts.map(({ label, n }) => `${label}: ${formatNumber(n)}`).join(", "));
  for (const { n, tone } of parts) {
    if (!n) continue;
    const part = element("i", `work-${tone}`);
    part.style.flex = String(n);
    bar.append(part);
  }
  return bar;
}

function workParts(sum) {
  return [
    { label: t("work.first"), n: sum.first, tone: "first" },
    { label: t("work.more"), n: sum.more, tone: "more" },
    { label: t("work.not"), n: sum.not, tone: "not" },
  ];
}

function reviewParts(sum) {
  return [
    { label: t("work.reviews_passed"), n: sum.reviews - sum.reviewsBack, tone: "first" },
    { label: t("work.reviews_back"), n: sum.reviewsBack, tone: "more" },
  ];
}

function workHeadline(sum) {
  const line = element("span", "work-headline");
  if (sum.kind === "review") line.append(element("b", "numeric", formatNumber(sum.reviews)), " ", tn("work.reviews", { count: sum.reviews, back: sum.reviewsBack }));
  else if (sum.kind === "work" && sum.counted) line.append(element("b", "numeric", percentText(sum.first / sum.counted)), " ", t("work.first"));
  else line.append(element("b", "numeric", formatNumber(sum.tasks)), " ", tn("work.tasks_done", { count: sum.tasks }));
  return line;
}

// workAverage is what a task takes and costs, of what is known.
function workAverage(sum) {
  if (sum.kind === "review" && sum.decided) return sum.disagreed === 0 ? tn("work.agreed", { count: sum.decided }) : t("work.disagreed", { part: formatNumber(sum.disagreed), total: formatNumber(sum.decided) });
  const time = workTime(sum.durationMs);
  return sum.cost === null ? t("work.average", { time }) : t("work.average_cost", { time, cost: GoWorkerLogic.formatCost(sum.cost, formatDecimal) });
}

// memberPerformance opens the member's results when there is work to show. A new member says what it is for.
function memberPerformance(name, description = "") {
  const sum = teamWork && GoWorkerLogic.memberWork(teamWork, name);
  if (sum && !sum.tasks) return element("p", "member-about", description || t("work.none"));
  const button = element("button", "member-work");
  button.type = "button";
  if (!sum) {
    button.append(element("span", "work-headline", teamWorkFailed ? t("work.unknown") : "…"));
    button.disabled = true;
    return button;
  }
  button.append(workHeadline(sum));
  if (sum.kind === "review") button.append(workBar(reviewParts(sum)));
  else if (sum.counted) button.append(workBar(workParts(sum)));
  const done = sum.kind === "work" && sum.counted ? `${formatNumber(sum.tasks)} ${tn("work.tasks_done", { count: sum.tasks })} · ` : "";
  button.append(element("small", "", done + workAverage(sum)));
  button.append(element("span", "sr-only", name));
  button.onclick = () => openTeamView("member", name);
  return button;
}

function segmented(label, value, options, choose) {
  const group = element("span", "segmented");
  group.setAttribute("role", "group");
  group.setAttribute("aria-label", label);
  for (const [key, text] of options) {
    const button = element("button", "", text);
    button.type = "button";
    button.dataset.choice = `${label}/${key}`;
    button.setAttribute("aria-pressed", String(key === value));
    button.onclick = () => choose(key);
    group.append(button);
  }
  return group;
}

function workPeriod() {
  return segmented(t("work.period"), teamWorkDays, [7, 30, 90].map((days) => [days, tn("work.days", { count: days })]), (days) => {
    teamWorkDays = days;
    renderTeamWork();
    void loadTeamWork();
  });
}

// renderTeamWork draws the page over the roster, or nothing while the roster is what shows.
function renderTeamWork() {
  const page = $("team-work");
  const members = teamView === "members";
  $("team-roster").hidden = !members;
  page.hidden = members;
  for (const button of $("team-views").children) button.setAttribute("aria-pressed", String((button.dataset.view === "compare") === (teamView === "compare")));
  if (members) return page.replaceChildren();
  const focused = page.contains(document.activeElement) ? document.activeElement.dataset.choice : null;
  page.replaceChildren(...(teamView === "compare" ? comparePage() : memberPage(teamWorkMember)));
  if (focused) [...page.querySelectorAll("[data-choice]")].find(({ dataset }) => dataset.choice === focused)?.focus({ preventScroll: true });
}

function emptyWork(title, note) {
  const box = element("div", "work-none");
  box.append(element("strong", "", title), element("span", "", note));
  return box;
}

function memberPage(name) {
  const member = mergedTeamMembers().find((item) => item.name === name);
  const back = element("button", "text-button work-back", `← ${t("work.back")}`);
  back.type = "button";
  back.onclick = () => {
    openTeamView("members");
    [...$("team-grid").querySelectorAll(".member-card-item")].find(({ dataset }) => dataset.member === name)?.querySelector(".member-work")?.focus();
  };
  const hero = element("header", "work-hero");
  const avatar = element("span", "member-avatar", (name[0] || "?").toUpperCase());
  avatar.setAttribute("aria-hidden", "true");
  const titles = element("div", "member-titles");
  titles.append(element("h2", "member-name", name), element("p", "member-role", member ? [member.role && roleLabel(member.role), memberProvidersText(member)].filter(Boolean).join(" · ") : t("work.gone")));
  hero.append(avatar, titles, workPeriod());
  if (!teamWork) return [back, hero, emptyWork(t("work.unknown"), t("work.unknown_note"))];
  const sum = GoWorkerLogic.memberWork(teamWork, name);
  if (!sum.tasks) return [back, hero, emptyWork(t("work.none_period"), t("work.none_note"))];
  return [back, hero, workFirst(sum), workFacts(sum), ...modelsOf(sum), workHistory(sum)];
}

function workFirst(sum) {
  const box = element("section", "panel work-first");
  const main = element("div");
  const review = sum.kind === "review";
  main.append(element("h3", "cockpit-label", t(review ? "work.reviews_title" : sum.kind === "work" ? "work.first_title" : "work.tasks_title")));
  const figure = element("p", "work-figure numeric");
  if (review) figure.append(formatNumber(sum.reviews), " ", element("small", "", t("work.back_count", { count: formatNumber(sum.reviewsBack) })));
  else if (sum.kind === "work" && sum.counted) {
    figure.append(outOf(sum.first, sum.counted));
    if (sum.counted >= GoWorkerLogic.minCompared) figure.append(" ", element("small", "", percentText(sum.first / sum.counted)));
  } else figure.append(formatNumber(sum.tasks));
  main.append(figure);
  const parts = review ? reviewParts(sum) : sum.kind === "work" && sum.counted ? workParts(sum) : [];
  if (parts.length) {
    const keys = element("p", "work-keys");
    for (const { label, n, tone } of parts) {
      const key = element("span");
      key.append(element("i", `work-${tone}`), `${label} ${formatNumber(n)}`);
      keys.append(key);
    }
    main.append(workBar(parts), keys);
  }
  const strip = element("div");
  strip.append(element("h3", "cockpit-label", t("work.rounds_title")));
  const columns = element("div", "work-strip");
  for (const row of sum.rows.slice(-20)) {
    const text = [row.title, tn("work.rounds", { count: row.rounds }), t(`work.result.${GoWorkerLogic.workResult(row)}`)].join(" · ");
    const column = element("button");
    column.type = "button";
    column.title = text;
    column.setAttribute("aria-label", text);
    column.append(...roundBlocks(row, 6));
    column.onclick = () => openTask(row.task_id);
    columns.append(column);
  }
  strip.append(columns, element("p", "work-note", t("work.rounds_note")));
  box.append(main, strip);
  return box;
}

function roundBlocks(row, most) {
  const tone = { first: "first", passed: "first", more: "more", sent_back: "more", not_accepted: "not" }[GoWorkerLogic.workResult(row)] ?? "other";
  return Array.from({ length: Math.max(1, Math.min(row.rounds, most)) }, () => element("i", `work-${tone}`));
}

function workFacts(sum) {
  const facts = [[t("work.time"), workTime(sum.durationMs), t("work.half")]];
  facts.push([t("work.cost"), GoWorkerLogic.formatCost(sum.cost, formatDecimal), t("work.cost_known", { part: formatNumber(sum.costKnown), total: formatNumber(sum.tasks) })]);
  if (sum.kind === "review") facts.push([t("work.disagreed_title"), outOf(sum.disagreed, sum.decided), t("work.disagreed_note")]);
  else if (sum.checked) facts.push([t("work.checks"), outOf(sum.checksFirst, sum.checked), t("work.checks_note")]);
  const box = element("section", "panel work-facts");
  for (const [label, value, note] of facts) {
    const fact = element("div");
    fact.append(element("small", "", label), element("b", "numeric", value), element("small", "", note));
    box.append(fact);
  }
  return box;
}

// modelsOf compares the models of one member, which is the fairest comparison there is.
function modelsOf(sum) {
  const row = sum.rows.at(-1);
  const compared = GoWorkerLogic.compareWork(sum.rows, { by: "model", role: row.role, workflow: row.workflow });
  if (compared.sides.length < 2) return [];
  const box = element("section", "panel work-models");
  box.append(element("h3", "cockpit-label", t("work.models")), compareTable(compared, "model"));
  return [box];
}

function workHistory(sum) {
  const box = element("section", "panel work-history");
  const list = element("ol");
  const rows = sum.rows.toReversed();
  for (const row of workHistoryAll ? rows : rows.slice(0, historyRows)) {
    const result = GoWorkerLogic.workResult(row);
    const button = element("button", "work-row");
    button.type = "button";
    const rounds = element("span", "work-row-rounds");
    rounds.setAttribute("aria-hidden", "true");
    rounds.append(...roundBlocks(row, 6));
    const side = [tn("work.rounds", { count: row.rounds }), workTime(row.duration_ms)];
    if (row.cost_micro_usd !== null) side.push(GoWorkerLogic.formatCost(row.cost_micro_usd, formatDecimal));
    button.append(element("strong", "", row.title), element("span", `work-result work-result-${result}`, t(`work.result.${result}`)), rounds, element("small", "numeric", side.join(" · ")));
    button.onclick = () => openTask(row.task_id);
    const item = element("li");
    item.append(button);
    list.append(item);
  }
  box.append(element("h3", "cockpit-label", t("work.history")), list);
  if (!workHistoryAll && rows.length > historyRows) {
    const more = element("button", "text-button", tn("cockpit.log.more", { count: rows.length - historyRows }));
    more.type = "button";
    more.onclick = () => {
      workHistoryAll = true;
      renderTeamWork();
    };
    box.append(more);
  }
  return box;
}

function comparePage() {
  const bar = element("div", "work-compare-bar");
  bar.append(segmented(t("work.compare_by"), compareBy, [["model", t("work.by_model")], ["member", t("work.by_member")]], (by) => {
    compareBy = by;
    renderTeamWork();
  }));
  if (!teamWork) {
    bar.append(workPeriod());
    return [bar, emptyWork(t("work.unknown"), t("work.unknown_note"))];
  }
  const groups = GoWorkerLogic.workGroups(teamWork);
  if (!groups.length) {
    bar.append(workPeriod());
    return [bar, emptyWork(t("work.none_period"), t("work.compare_none"))];
  }
  // Roles do different work, so one role in one workflow is compared, and never all of them.
  const roles = [...new Set(groups.map(({ role }) => role))];
  if (!roles.includes(compareRole)) compareRole = roles[0];
  const flows = groups.filter(({ role }) => role === compareRole).map(({ workflow }) => workflow);
  if (!flows.includes(compareFlow)) compareFlow = flows[0];
  bar.append(
    workSelect(t("team.field.role"), roles.map((role) => [role, roleLabel(role)]), compareRole, (value) => { compareRole = value; }),
    workSelect(t("work.workflow"), flows.map((flow) => [flow, flow]), compareFlow, (value) => { compareFlow = value; }),
    workPeriod(),
  );
  const compared = GoWorkerLogic.compareWork(teamWork, { by: compareBy, role: compareRole, workflow: compareFlow });
  const panel = element("section", "panel");
  panel.append(compareTable(compared, compareBy));
  const notes = [t("work.compare_note")];
  if (compared.mixed) notes.push(tn("work.mixed", { count: compared.mixed }));
  if (compared.sides.some(({ cost }) => cost === null)) notes.push(t("work.no_cost"));
  notes.push(t("work.fair"));
  return [bar, compareVerdict(compared), panel, element("p", "work-note", notes.join(" "))];
}

function workSelect(label, options, value, choose) {
  const select = element("select");
  select.setAttribute("aria-label", label);
  select.dataset.choice = label;
  for (const [key, text] of options) select.append(new Option(text, key, false, key === value));
  select.onchange = () => {
    choose(select.value);
    renderTeamWork();
  };
  return select;
}

function sideName(side) {
  return side.member ?? (side.model || t("work.default_model"));
}

function sideNote(side) {
  return [side.provider && providerName(side.provider), tn("work.tasks", { count: side.counted })].filter(Boolean).join(" · ");
}

function compareVerdict({ verdict, sides }) {
  const [best, next] = sides;
  const words = {
    alone: () => [t("work.verdict.alone"), t(compareBy === "model" ? "work.verdict.alone_model" : "work.verdict.alone_member")],
    few: () => {
      const short = sides.find(({ counted }) => counted < GoWorkerLogic.minCompared);
      return [t("work.verdict.few"), t("work.verdict.few_note", { name: sideName(short), count: formatNumber(short.counted), needed: formatNumber(GoWorkerLogic.minCompared) })];
    },
    close: () => [t("work.verdict.close"), t("work.verdict.close_note", { a: percentText(best.share), b: percentText(next.share) })],
    clear: () => {
      const note = [t("work.verdict.clear_note", { a: percentText(best.share), b: percentText(next.share), count: formatNumber(best.counted + next.counted) })];
      const extra = best.cost === null || next.cost === null ? 0 : best.cost - next.cost;
      if (extra) note.push(t(extra > 0 ? "work.verdict.costs_more" : "work.verdict.costs_less", { cost: GoWorkerLogic.formatCost(Math.abs(extra), formatDecimal) }));
      return [t("work.verdict.clear", { name: sideName(best) }), note.join(" ")];
    },
  };
  const [title, note] = words[verdict]();
  const box = element("div", `work-verdict tone-${verdict === "clear" ? "green" : "neutral"}`);
  box.setAttribute("role", "status");
  const disc = element("span", "decision-disc");
  disc.append(icon(verdict === "clear" ? "done" : "pause"));
  const text = element("div");
  text.append(element("strong", "", title), element("p", "", note));
  box.append(disc, text);
  return box;
}

function compareTable({ sides }, by) {
  const table = element("table", "work-table");
  const head = element("tr");
  const titles = [t(by === "model" ? "work.model" : "work.member"), t("work.first_title"), t("work.rounds_mean"), t("work.time"), t("work.cost")];
  for (const title of titles) {
    const cell = element("th", "", title);
    cell.scope = "col";
    head.append(cell);
  }
  const body = element("tbody");
  for (const side of sides) {
    const row = element("tr");
    const name = element("th", "work-side");
    name.scope = "row";
    name.append(element("strong", "", sideName(side)), element("small", "", sideNote(side)));
    const share = element("td", "work-share numeric");
    const few = side.counted < GoWorkerLogic.minCompared;
    if (few) share.append(outOf(side.first, side.counted));
    else {
      share.append(percentText(side.share), " ", element("small", "", outOf(side.first, side.counted)));
      const range = element("div", "work-range");
      range.title = t("work.range", { low: percentText(side.low), high: percentText(side.high) });
      const span = element("i", "work-range-span");
      span.style.left = `${side.low * 100}%`;
      span.style.width = `${(side.high - side.low) * 100}%`;
      const point = element("i", "work-range-point");
      point.style.left = `${side.share * 100}%`;
      range.append(span, point, element("span", "sr-only", range.title));
      share.append(range);
    }
    row.append(name, share);
    const cost = GoWorkerLogic.formatCost(side.cost, formatDecimal);
    for (const [index, value] of [formatDecimal(side.rounds, 1), workTime(side.durationMs), cost].entries()) {
      const cell = element("td", "numeric", value);
      cell.dataset.label = titles[index + 2];
      row.append(cell);
    }
    body.append(row);
  }
  const headRows = element("thead");
  headRows.append(head);
  table.append(headRows, body);
  return table;
}

for (const button of $("team-views").children) {
  button.addEventListener("click", () => openTeamView(button.dataset.view === "compare" ? "compare" : "members"));
}
