"use strict";

(function (root) {
  function stepProgress(steps, stepIndex, status) {
    if (!Array.isArray(steps) || !Number.isInteger(stepIndex) || stepIndex < 0) return [];
    // A finished task points one past its last step.
    if (stepIndex >= steps.length && !(status === "succeeded" && stepIndex === steps.length)) return [];
    return steps.map((step, index) => ({
      id: step.id, type: step.type,
      state: status === "succeeded" || index < stepIndex ? "done"
        : index === stepIndex && ["failed", "interrupted"].includes(status) ? "failed"
        : index === stepIndex && !["cancelled"].includes(status) ? "current" : "pending",
    }));
  }

  function parseDiff(patch) {
    const result = { lines: [], files: 0, added: 0, removed: 0 };
    if (!patch) return result;
    const lines = patch.split("\n");
    if (lines.at(-1) === "") lines.pop();
    for (const text of lines) {
      let kind = "ctx";
      if (/^(diff --git |---|\+\+\+|new file|deleted file|index |rename )/.test(text)) kind = "file";
      else if (text.startsWith("@@")) kind = "hunk";
      else if (text.startsWith("+")) kind = "add";
      else if (text.startsWith("-")) kind = "del";
      if (text.startsWith("diff --git ")) result.files++;
      if (kind === "add") result.added++;
      if (kind === "del") result.removed++;
      result.lines.push({ kind, text });
    }
    return result;
  }

  function statusSummary({ paused, interrupted = 0, running = 0, waiting = 0, needsReview = 0 }) {
    const tone = paused ? (interrupted > 0 ? "red" : "amber") : (needsReview > 0 ? "amber" : "green");
    const parts = [{ key: paused ? "summary.paused" : "summary.ready" }];
    for (const [key, count] of [["summary.needs_review", needsReview], ["summary.working", running], ["summary.waiting", waiting]]) {
      if (count > 0) parts.push({ key, count });
    }
    return { tone, parts };
  }

  function groupTasks(tasks) {
    const groups = { attention: [], active: [], done: [] };
    for (const task of tasks ?? []) {
      const group = ["awaiting_approval", "interrupted"].includes(task.status) ? "attention"
        : ["queued", "running", "cancelling", "ready", "paused_quota"].includes(task.status) ? "active" : "done";
      groups[group].push(task);
    }
    return groups;
  }

  function showFilters(taskCount, project, status) {
    return taskCount > 3 || Boolean(project || status);
  }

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
    stepProgress,
    parseDiff,
    statusSummary,
    groupTasks,
    showFilters,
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
