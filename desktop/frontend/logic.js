"use strict";

(function (root) {
  function canRequestChanges(approval) {
    if (!approval || approval.state !== "pending") return false;
    const max = Number(approval.max_revisions ?? 0);
    const used = Number(approval.revisions ?? 0);
    return max > 0 && used < max;
  }

  function filterTasks(tasks, project, status) {
    return (tasks ?? []).filter((task) => {
      if (project && task.project !== project) return false;
      if (status && task.status !== status) return false;
      return true;
    });
  }

  function taskFilterOptions(tasks) {
    const projects = new Set();
    const statuses = new Set();
    for (const task of tasks ?? []) {
      if (task.project) projects.add(task.project);
      if (task.status) statuses.add(task.status);
    }
    return {
      projects: Array.from(projects).sort((a, b) => a.localeCompare(b)),
      statuses: Array.from(statuses).sort((a, b) => a.localeCompare(b)),
    };
  }

  function addNullable(current, value) {
    if (value === null || value === undefined) return current;
    return (current ?? 0) + Number(value);
  }

  function taskUsageMap(report) {
    const byTask = {};
    for (const attempt of report?.attempts ?? []) {
      if (!attempt.task_id) continue;
      let entry = byTask[attempt.task_id];
      if (!entry) {
        entry = { tokens_in: null, tokens_out: null, cost_micro_usd: null };
        byTask[attempt.task_id] = entry;
      }
      entry.tokens_in = addNullable(entry.tokens_in, attempt.tokens_in);
      entry.tokens_out = addNullable(entry.tokens_out, attempt.tokens_out);
      entry.cost_micro_usd = addNullable(entry.cost_micro_usd, attempt.cost_micro_usd);
    }
    return byTask;
  }

  function formatCost(costMicroUSD, formatNum = String) {
    if (costMicroUSD === null || costMicroUSD === undefined) return "—";
    const usd = Number(costMicroUSD) / 1_000_000;
    const digits = usd > 0 && usd < 0.01 ? 4 : 2;
    return `$${formatNum(usd, digits)}`;
  }

  function formatTokenPair(usage, formatNum = String) {
    if (!usage) return "—";
    const hasIn = usage.tokens_in !== null && usage.tokens_in !== undefined;
    const hasOut = usage.tokens_out !== null && usage.tokens_out !== undefined;
    if (!hasIn && !hasOut) return "—";
    const inText = hasIn ? formatNum(usage.tokens_in) : "—";
    const outText = hasOut ? formatNum(usage.tokens_out) : "—";
    return `${inText} / ${outText}`;
  }

  function dailyTotals(totals, limit = 7) {
    const byDay = new Map();
    for (const row of totals ?? []) {
      if (!row.day) continue;
      let entry = byDay.get(row.day);
      if (!entry) {
        entry = {
          day: row.day,
          attempts: 0,
          unknown_attempts: 0,
          unknown_cost_attempts: 0,
          tokens_in: 0,
          tokens_out: 0,
          cost_micro_usd: 0,
        };
        byDay.set(row.day, entry);
      }
      entry.attempts += Number(row.attempts ?? 0);
      entry.unknown_attempts += Number(row.unknown_attempts ?? 0);
      entry.unknown_cost_attempts += Number(row.unknown_cost_attempts ?? 0);
      entry.tokens_in += Number(row.tokens_in ?? 0);
      entry.tokens_out += Number(row.tokens_out ?? 0);
      entry.cost_micro_usd += Number(row.cost_micro_usd ?? 0);
    }
    return Array.from(byDay.values())
      .sort((a, b) => b.day.localeCompare(a.day))
      .slice(0, limit)
      .map((entry) => ({
        day: entry.day,
        attempts: entry.attempts,
        tokens_in: entry.unknown_attempts < entry.attempts ? entry.tokens_in : null,
        tokens_out: entry.unknown_attempts < entry.attempts ? entry.tokens_out : null,
        cost_micro_usd: entry.unknown_cost_attempts < entry.attempts ? entry.cost_micro_usd : null,
      }));
  }

  const api = {
    canRequestChanges,
    filterTasks,
    taskFilterOptions,
    taskUsageMap,
    formatCost,
    formatTokenPair,
    dailyTotals,
  };

  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  } else {
    root.GoWorkerLogic = api;
  }
})(typeof globalThis !== "undefined" ? globalThis : this);
