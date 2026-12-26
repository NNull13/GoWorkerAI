"use strict";

let currentLimits = null;
let limitsRequest = 0;
let readAgainAt = 0;
let readingLimits = false;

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

function renewalTime(at, now, full = false) {
  if (!full && new Date(at).toDateString() === new Date(now).toDateString()) return clockTime(at);
  return dateFormatter({ weekday: full ? "long" : "short", hour: "2-digit", minute: "2-digit" }).format(new Date(at));
}

function quotaMeter(id, window, now) {
  const { percent, level, minutes, at, tick, expired } = window;
  const row = element("div", "quota-window numeric");
  const label = minutes === 300 ? t("quota.window.hours", { n: 5 }) : minutes === 10080 ? t("quota.window.week") : "";
  if (expired) {
    row.append(element("small", "quota-reset", [label, t("quota.renewed", { time: clockTime(at) })].filter(Boolean).join(" · ")));
    return row;
  }
  const used = t("quota.used", { percent: formatNumber(percent) });
  const reset = (full) => Number.isFinite(at) ? t("quota.renews", { time: renewalTime(at, now, full), left: quotaSpan(at - now) })
    : t(level === 3 ? "quota.not_told" : percent ? "quota.no_reset" : "quota.untouched");
  const meter = element("span", "quota-meter");
  meter.setAttribute("role", "meter");
  meter.setAttribute("aria-label", [providerName(id), window.group, label].filter(Boolean).join(" · "));
  meter.setAttribute("aria-valuemin", "0");
  meter.setAttribute("aria-valuemax", "100");
  meter.setAttribute("aria-valuenow", String(percent));
  meter.setAttribute("aria-valuetext", used + ", " + reset(true));
  const fill = element("span", "quota-fill");
  fill.style.width = percent + "%";
  meter.append(fill);
  if (tick !== null) {
    const mark = element("span", "quota-tick");
    mark.style.left = tick + "%";
    mark.title = t("quota.tick", { percent: formatNumber(Math.round(tick)) });
    meter.append(mark);
  }
  if (id === "antigravity") row.title = t("quota.left_title", { provider: providerName(id), percent: formatNumber(100 - percent) });
  const word = ["", t("quota.low"), "! " + t("quota.nearly"), "✕ " + t("quota.out")][level];
  row.classList.add("tone-" + (level === 3 ? "red" : level ? "amber" : "neutral"));
  row.append(element("span", "", label), meter, element("span", "quota-value", used),
    element("small", "quota-reset", [word, reset(false)].filter(Boolean).join(" · ")));
  return row;
}

function quotaUsage(id, now) {
  if (!currentUsage) return "";
  const report = id ? { totals: currentUsage.totals?.filter((entry) => entry.provider === id) } : currentUsage;
  const { today, week } = GoWorkerLogic.usageWindows(report, now);
  const total = ({ fresh, cached, out }) => compactNumber(fresh + cached + out);
  const text = t(id ? "quota.spent" : "cabin.usage", { today: total(today), week: total(week) });
  return week.costKnown ? text + " · " + t("cockpit.kpi.cost", { cost: GoWorkerLogic.formatCost(week.cost, formatDecimal) }) : text;
}

function quotaProvider(row, now) {
  const { id, state, plan, old, read, windows, models, refused, refusedAt } = row;
  const name = providerName(id);
  const item = element("li", "quota-provider" + (old ? " is-old" : ""));
  item.dataset.key = id;
  const head = element("div", "quota-head");
  head.append(element("strong", "", [name, plan].filter(Boolean).join(" · ")));
  if (row.exhausted) head.append(element("strong", "quota-out", "✕ " + t("quota.out")));
  if (Number.isFinite(read) && ["ok", "unreadable"].includes(state)) {
    head.append(element("small", "cockpit-note numeric", t(old ? "quota.old" : "quota.age", { age: quotaSpan(Math.max(0, now - read)) })));
  }
  item.append(head);
  if (refused) {
    const at = Date.parse(row.renewsAt);
    const when = at > now ? t("quota.renews", { time: renewalTime(at, now), left: quotaSpan(at - now) }) : t("quota.not_told");
    const told = windows.some((window) => window.level === 3);
    item.append(element("span", "quota-out", [Number.isFinite(refusedAt) && t("quota.refused", { time: clockTime(refusedAt) }), !told && when].filter(Boolean).join(" · ")));
  }
  const message = { signed_out: "cockpit.providers.signed_out", not_installed: "cockpit.providers.missing",
    unsupported: "quota.unsupported", unreadable: "quota.error", pending: "cabin.quota.unknown", ok: windows.length ? "" : "quota.no_windows" }[state];
  if (message && !(currentLimits?.failed && state === "unreadable")) item.append(element("span", "", t(message, { provider: name })));
  if (state === "not_installed" || (state === "signed_out" && row.login)) {
    const help = element("details");
    help.dataset.key = state;
    help.open = !!document.querySelector('#cockpit-providers [data-key="' + id + '"] details[open], #unused-list [data-key="' + id + '"] details[open]');
    help.append(element("summary", "", t(row.login && state === "signed_out" ? "needs.do.login" : "quota.how_install")),
      state === "signed_out" ? element("code", "", row.login) : element("span", "", t("quota.install", { provider: name })));
    item.append(help);
  }
  for (const [model, users] of models) {
    const names = users.map(({ name, other }) => other ? name + " (" + t("quota.last_model", { model: other }) + ")" : name);
    item.append(element("small", "cockpit-note", t("quota.configured", { model: model || t("quota.default_model") }) + " · " + names.join(", ")));
  }
  let group = "";
  for (const window of windows) {
    if (window.group && window.group !== group) item.append(element("strong", "quota-group", window.group));
    group = window.group;
    item.append(quotaMeter(id, window, now));
  }
  if (row.stops.length) item.append(element("span", "quota-out", t("quota.stops", { members: row.stops.join(", ") })));
  if (row.continues.length) item.append(element("span", "", t("quota.goes_on", {
    members: row.continues.map((entry) => entry.name + " → " + providerName(entry.adapter)).join(", "),
  })));
  if (currentUsage) item.append(element("small", "cockpit-note numeric", quotaUsage(id, now)));
  return item;
}

function renderQuota(gauges) {
  const now = Date.now();
  const read = $("quota-read");
  read.disabled = !daemonLive() || readingLimits || now < readAgainAt;
  read.onclick = () => loadLimits(true);
  $("quota-error").hidden = !currentLimits?.failed;
  const unused = gauges.filter((row) => !row.members.length);
  $("quota-unused").hidden = !unused.length || !currentMembers;
  patchChildren($("unused-list"), unused.map((row) => quotaProvider(row, now)));
  patchChildren($("cockpit-providers"), gauges.filter((row) => row.members.length).map((row) => quotaProvider(row, now)));
  $("cabin-usage").textContent = quotaUsage("", now) || t("cockpit.kpi.tokens_open");
  $("cabin-usage").onclick = openUsageDialog;
  $("quota-help").onclick = () => {
    $("quota-note").hidden = !$("quota-note").hidden;
    $("quota-help").setAttribute("aria-expanded", String(!$("quota-note").hidden));
  };
}
