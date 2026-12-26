"use strict";

let currentLimits = null;
let limitsRequest = 0;
let readAgainAt = 0;
let readingLimits = false;
let providerPeriod = 1;
const openModels = new Map();
let providerFocus = "";

async function loadLimits(refresh = false) {
  if (readingLimits || (refresh && Date.now() < readAgainAt)) return;
  const sequence = ++limitsRequest;
  if (refresh) {
    readingLimits = true;
    readAgainAt = Date.now() + cockpitRefreshMs;
    $("quota-read").disabled = true;
  }
  try {
    const result = await request(refresh ? "./limits?refresh=1" : "./limits");
    if (sequence === limitsRequest) currentLimits = result;
  } catch (error) {
    if (sequence !== limitsRequest || error.name === "AbortError" || !daemonLive()) return;
    const previous = error.status === 404 ? [] : currentLimits?.providers ?? [];
    currentLimits = { failed: true, providers: previous.map((row) => row.state === "ok" ? { ...row, state: "unreadable" } : row) };
  } finally {
    if (refresh) readingLimits = false;
    cockpitSoon();
  }
}

function quotaSpan(ms) {
  if (ms >= 86400000) return t("quota.days", { days: Math.floor(ms / 86400000), hours: Math.floor(ms / 3600000) % 24 });
  return ageText(ms);
}

function renewalTime(at, now) {
  if (new Date(at).toDateString() === new Date(now).toDateString()) return clockTime(at);
  return dateFormatter({ weekday: "short", hour: "2-digit", minute: "2-digit" }).format(new Date(at));
}

function readAge(at, old, now) {
  return Number.isFinite(at) ? t(old ? "quota.old" : "quota.age", { age: quotaSpan(Math.max(0, now - at)) }) : "";
}

function providerWords(row, now) {
  const { key, tone, at } = GoWorkerLogic.providerState(row, now);
  return { words: t(key, at > now ? { time: renewalTime(at, now) } : undefined), tone };
}

function providerPercent(percent) {
  return t("cockpit.quota.percent", { percent: formatNumber(percent) });
}

function providerBar(percent) {
  const bar = element("span", "quota-meter");
  bar.setAttribute("aria-hidden", "true");
  const fill = element("span", "quota-fill");
  fill.style.width = Math.min(100, Math.max(0, percent)) + "%";
  bar.append(fill);
  return bar;
}

function quotaRow(window, now, compact = false) {
  const { group, minutes, percent, level, at, expired } = window;
  const wrap = element(compact ? "span" : "div", "quota-window tone-" + (level >= 3 ? "red" : level ? "amber" : "neutral"));
  const label = [group, minutes === 10080 ? t("quota.window.week")
    : minutes > 0 ? minutes % 60 === 0 ? t("quota.window.hours", { n: formatNumber(minutes / 60) })
      : t("providers.window_minutes", { n: formatNumber(minutes) }) : ""].filter(Boolean).join(" · ");
  const reset = expired ? t("quota.renewed", { time: renewalTime(at, now) })
    : Number.isFinite(at) ? t("cockpit.quota.renews_at", { time: renewalTime(at, now) }) : t("quota.no_reset");
  const used = percent == null ? "" : providerPercent(percent);
  wrap.append(element("span", "", [label, used].filter(Boolean).join(" ")), element("span", "quota-reset", reset));
  if (percent != null) wrap.append(providerBar(percent));
  return wrap;
}

function reportedNumber({ value, partial }, format = compactNumber) {
  if (value == null) return t("providers.unknown");
  return partial ? t("providers.partial", { value: format(value) }) : format(value);
}

function usageWords(count, today = false) {
  if (count.value == null) return t(today ? "providers.today_tokens_unknown" : "providers.period_tokens_unknown");
  return t(today ? "providers.today_tokens" : "providers.period_tokens", { count: reportedNumber(count) });
}

function modelName(model) {
  return model || t("quota.default_model");
}

function providerModelTable(models, showCost) {
  const table = element("table", "providers-table");
  table.setAttribute("role", "table");
  table.setAttribute("aria-label", t("providers.models"));
  const head = element("thead");
  const header = element("tr");
  const columns = ["providers.model", "providers.members", "usage.attempts_col", "providers.new_input", "usage.cached", "usage.output", "providers.share"];
  if (showCost) columns.push("providers.cost");
  for (const key of columns) {
    const th = element("th", "", t(key));
    th.scope = "col";
    header.append(th);
  }
  head.append(header);
  const body = element("tbody");
  body.setAttribute("role", "rowgroup");
  for (const row of models) {
    const tr = element("tr");
    tr.dataset.key = "model/" + row.model;
    tr.setAttribute("role", "row");
    const values = [modelName(row.model), row.members.join(", ") || "—", formatNumber(row.attempts),
      reportedNumber(row.fresh, formatNumber), reportedNumber(row.cached, formatNumber), reportedNumber(row.out, formatNumber),
      row.share == null ? t("providers.unknown") : providerPercent(Math.round(row.share))];
    if (showCost) values.push(reportedNumber(row.cost, (cost) => GoWorkerLogic.formatCost(cost, formatDecimal)));
    values.forEach((value, index) => {
      const cell = element(index ? "td" : "th");
      if (!index) cell.scope = "row";
      cell.setAttribute("role", index ? "cell" : "rowheader");
      const label = element("span", "providers-cell-label", t(columns[index]));
      label.setAttribute("aria-hidden", "true");
      cell.append(label, element("span", "", value));
      if (index === 6 && row.share != null) cell.append(providerBar(row.share));
      tr.append(cell);
    });
    body.append(tr);
  }
  table.append(head, body);
  return table;
}

function providerDetail(row, rows, supported, only, now) {
  const block = element("article", "provider-detail");
  block.id = "provider-" + row.id;
  block.tabIndex = -1;
  block.dataset.key = row.id;
  const head = element("header", "providers-line");
  const { words, tone } = providerWords(row, now);
  head.append(element("h3", "", providerName(row.id)), element("strong", "provider-state tone-" + tone, words));
  block.append(head);
  const age = readAge(row.read, row.old || !daemonLive(), Date.now());
  const facts = [row.plan, age, usageWords(GoWorkerLogic.providerTokenCount(rows))].filter(Boolean);
  block.append(element("p", "quota-note", facts.join(" · ")));
  if (row.windows.length) {
    const windows = element("div", "provider-windows");
    windows.append(...row.windows.map((window) => quotaRow(window, now)));
    block.append(windows);
  }
  if (!supported) return block;
  const { models, unused } = GoWorkerLogic.providerModels(rows, row.models);
  if (!models.length && !unused.length) return block;
  const open = openModels.get(row.id) ?? only;
  const toggle = noticeButton("providers.models", () => {
    openModels.set(row.id, !open);
    renderProvidersTab();
  }, "text-button section-toggle");
  toggle.setAttribute("aria-expanded", String(open));
  toggle.setAttribute("aria-controls", "provider-models-" + row.id);
  const detail = element("div", "provider-models");
  detail.id = "provider-models-" + row.id;
  detail.hidden = !open;
  if (open) {
    if (models.length) detail.append(providerModelTable(models, models.some(({ cost }) => cost.value != null)));
    if (unused.length) detail.append(element("p", "quota-note", t("providers.configured", {
      models: unused.map(([model, members]) => modelName(model) + " (" + members.join(", ") + ")").join(", "),
    })));
  }
  block.append(toggle, detail);
  return block;
}

function providerChart(usage, gauges) {
  const ids = gauges.map(({ id }) => id).filter((id) => usage.rows.some(({ provider }) => provider === id));
  const days = usage.days.map((day) => ({
    label: dateFormatter({ month: "short", day: "numeric", timeZone: "UTC" }).format(new Date(day)),
    counts: ids.map((id) => GoWorkerLogic.providerTokenCount(usage.rows.filter((row) => row.day === day && row.provider === id))),
  }));
  const max = Math.max(1, ...days.flatMap(({ counts }) => counts.map(({ value }) => value ?? 0)));
  const chart = element("ul", "provider-chart");
  chart.setAttribute("aria-hidden", "true");
  const table = element("table", "sr-only");
  const head = element("tr");
  for (const label of [t("usage.col_day"), ...ids.map(providerName)]) {
    const th = element("th", "", label);
    th.scope = "col";
    head.append(th);
  }
  const header = element("thead");
  header.append(head);
  const body = element("tbody");
  table.append(element("caption", "", t("providers.chart")), header, body);
  for (const { label, counts } of days) {
    const line = element("li");
    const tr = element("tr");
    const date = element("th", "", label);
    date.scope = "row";
    tr.append(date);
    line.append(element("span", "", label));
    counts.forEach((count, index) => {
      const words = count.value == null && !count.partial ? "" : reportedNumber(count);
      tr.append(element("td", "", words));
      if (!words) return;
      const series = element("span", "provider-chart-series");
      series.append(element("span", "", providerName(ids[index]) + " · " + words));
      if (count.value != null) series.append(providerBar(count.value / max * 100));
      line.append(series);
    });
    chart.append(line);
    body.append(tr);
  }
  patchChildren($("providers-chart-body"), [chart, table]);
}

function currentGauges() {
  return GoWorkerLogic.providerGauges({ report: currentProviders, limits: currentLimits, members: currentMembers, nowMs: cockpitTime() });
}

function renderProvidersTab(gauges = currentGauges()) {
  const now = Date.now();
  const statusTime = cockpitTime();
  const cached = usageReading(providerPeriod);
  const today = usageReading(1);
  const usage = GoWorkerLogic.providerUsage(cached?.report, providerPeriod, statusTime);
  const summary = $("providers-summary");
  const todayWords = usageWords(GoWorkerLogic.providerUsage(today?.report, 1, statusTime).today, true);
  summary.textContent = providerPeriod === 1 ? todayWords : [todayWords, usageWords(usage.total)].join(" · ");
  patchChildren($("providers-period"), GoWorkerLogic.providerPeriods.map((days) =>
    instrumentOption(String(days), days === 1 ? t("providers.today") : t("providers.days", { days: formatNumber(days) }), days === providerPeriod, () => {
      providerPeriod = days;
      renderProvidersTab();
      if (daemonLive()) void loadUsage(days);
    })));
  const read = $("quota-read");
  read.disabled = !daemonLive() || readingLimits || now < readAgainAt;
  read.onclick = () => loadLimits(true);
  const message = $("providers-message");
  message.textContent = !daemonLive() && (cached || today) ? t("providers.offline_age", { age: quotaSpan(Math.max(0, now - (cached ?? today).at)) })
    : !daemonLive() ? t("providers.offline")
      : usageRequests.has(providerPeriod) && !cached ? t("providers.loading")
        : !cached ? t("providers.usage_unavailable") : !usage.rows.length ? t("providers.no_runs") : "";
  $("providers-model-compat").hidden = !cached || usage.supported;
  $("providers-limits-error").hidden = !currentLimits?.failed || !daemonLive();
  const connected = GoWorkerLogic.quotaOrder(gauges.filter(({ installed }) => installed));
  const used = connected.filter(({ members }) => members.length);
  patchChildren($("providers-list"), used.map((row) => providerDetail(row, usage.rows.filter(({ provider }) => provider === row.id), usage.supported, used.length === 1, statusTime)));
  if (providerFocus && $("provider-" + providerFocus)) {
    const target = $("provider-" + providerFocus);
    providerFocus = "";
    target.focus({ preventScroll: true });
    target.scrollIntoView({ block: "nearest" });
  }
  $("providers-empty").hidden = used.length > 0 || !currentMembers || !currentProviders;
  const chart = $("providers-chart");
  chart.hidden = !cached;
  chart.ontoggle = () => { if (chart.open) renderProvidersTab(); };
  if (chart.open && !chart.hidden) providerChart(usage, connected);
  const unused = connected.filter(({ members, signedIn }) => !members.length && signedIn);
  $("providers-unused").hidden = !unused.length;
  patchChildren($("providers-unused-list"), unused.map((row) => {
    const item = element("li");
    item.dataset.key = row.id;
    item.append(element("strong", "", providerName(row.id) + " · " + providerWords(row, statusTime).words));
    item.append(...row.windows.map((window) => quotaRow(window, statusTime)));
    return item;
  }));
  $("providers-quota-note").hidden = ![...used, ...unused].some(({ windows }) => windows.length);
}

function providerTarget(hash) {
  return hash === "#providers" ? "" : /^#provider-(codex|claude|antigravity)$/.exec(hash)?.[1];
}

function openProviders(id) {
  providerFocus = id ?? "";
  setTab("providers");
  if (!id || providerFocus) $("providers-summary").focus();
}

function followProviderLink(event) {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  openProviders(providerTarget(event.currentTarget.hash));
}

function cockpitProvider(row, rows, now) {
  const item = element("li");
  item.dataset.key = row.id;
  const { words, tone } = providerWords(row, now);
  const card = element("a", "quota-provider tone-" + tone);
  card.href = "#provider-" + row.id;
  card.dataset.focus = "provider/" + row.id;
  card.onclick = followProviderLink;
  const head = element("span", "quota-head");
  const state = element("span", "provider-state tone-" + tone);
  state.append(icon(tone === "red" ? "failed" : tone === "amber" ? "approval" : GoWorkerLogic.providerState(row, now).key === "providers.available" ? "done" : "agent"), element("span", "", words));
  head.append(element("strong", "", providerName(row.id)), state);
  card.append(head);
  const models = [...row.models.keys()].map(modelName);
  const modelText = models.slice(0, 2).join(", ") + (models.length > 2 ? " +" + formatNumber(models.length - 2) : "");
  const modelLine = element("span", "quota-model-line", modelText);
  modelLine.title = models.join(", ");
  card.append(modelLine, element("span", "quota-note", [
    usageWords(GoWorkerLogic.providerTokenCount(rows), true),
    tn("providers.member_count", { count: row.members.length }),
  ].join(" · ")));
  card.append(...GoWorkerLogic.compactQuotaWindows(row.windows).map((window) => quotaRow(window, now, true)));
  if (row.exhausted && row.stops.length) card.append(element("span", "provider-state tone-red", t("quota.stops", { members: row.stops.join(", ") })));
  item.append(card);
  return item;
}

function renderCockpitProviders(gauges) {
  const now = Date.now();
  const statusTime = cockpitTime();
  const used = GoWorkerLogic.quotaOrder(gauges.filter(({ members }) => members.length));
  const out = GoWorkerLogic.hiddenProviderStatus(used);
  const hidden = $("cockpit-provider-summary");
  hidden.classList.toggle("tone-red", Boolean(out));
  hidden.textContent = out ? providerName(out.id) + " · " + providerWords(out, statusTime).words
    : tn("providers.provider_count", { count: used.length });
  const open = renderCockpitSection("providers", "cockpit-provider-toggle", "cockpit-provider-content", true);
  hidden.hidden = open;
  const reads = used.filter(({ read }) => Number.isFinite(read)).map(({ read }) => read);
  $("quota-age").textContent = reads.length ? readAge(Math.min(...reads), !daemonLive() || used.some(({ old }) => old), now) : "";
  $("quota-age").hidden = !open;
  $("quota-all").hidden = !open;
  $("quota-all").onclick = followProviderLink;
  const report = usageReading(1)?.report;
  const { rows } = GoWorkerLogic.providerUsage(report, 1, statusTime);
  patchChildren($("cockpit-providers"), open ? used.map((row) => cockpitProvider(row, rows.filter(({ provider }) => provider === row.id), statusTime)) : []);
  $("cockpit-providers-card").classList.toggle("is-collapsed", !open);
}
