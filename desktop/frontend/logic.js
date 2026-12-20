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

  function permissionLabelKey(access, network) {
    const net = Boolean(network);
    switch (access || "read_only") {
      case "read_only":
        return net ? "team.permission.read_only_network" : "team.permission.read_only";
      case "edit":
        return net ? "team.permission.edit_network" : "team.permission.edit";
      case "edit_and_run":
        return net ? "team.permission.edit_and_run_network" : "team.permission.edit_and_run";
      default:
        return net ? "team.permission.unknown_network" : "team.permission.unknown";
    }
  }

  function providerLabelKey(adapter) {
    switch (adapter) {
      case "codex":
        return "team.provider.codex";
      case "claude":
        return "team.provider.claude";
      case "antigravity":
        return "team.provider.antigravity";
      case "fake":
        return "team.provider.fake";
      default:
        return "team.provider.unknown";
    }
  }

  function deepClone(value) {
    if (Array.isArray(value)) return value.map(deepClone);
    if (value && typeof value === "object") {
      const out = {};
      for (const [key, item] of Object.entries(value)) {
        out[key] = deepClone(item);
      }
      return out;
    }
    return value;
  }

  function cleanStringList(items) {
    const list = Array.isArray(items)
      ? items
      : typeof items === "string"
        ? items.split(",")
        : [];
    const out = [];
    const seen = new Set();
    for (const raw of list) {
      const value = typeof raw === "string" ? raw.trim() : "";
      if (!value || seen.has(value)) continue;
      seen.add(value);
      out.push(value);
    }
    return out;
  }

  function mcpServerNames(config) {
    const out = [];
    for (const tool of config?.tools ?? []) {
      if (tool && tool.kind === "mcp" && typeof tool.name === "string" && tool.name) {
        out.push(tool.name);
      }
    }
    return out;
  }

  function isMcpGrant(grant, servers) {
    return servers.some((server) => grant === server || grant === `${server}.*` || grant.startsWith(`${server}.`));
  }

  function splitProfileGrants(config, grants) {
    const servers = mcpServerNames(config);
    const tools = [];
    const mcp = [];
    for (const raw of grants ?? []) {
      const grant = typeof raw === "string" ? raw.trim() : "";
      if (!grant) continue;
      if (isMcpGrant(grant, servers)) mcp.push(grant);
      else tools.push(grant);
    }
    return { tools, mcp };
  }

  function memberFieldForPath(path, memberName, profileId, regularToolsCount = 0) {
    if (!path || typeof path !== "string") return null;
    if (memberName) {
      const teamPrefix = `team.${memberName}`;
      if (path === teamPrefix) return "name";
      if (path === `${teamPrefix}.role`) return "role";
      if (path === `${teamPrefix}.description`) return "description";
    }
    if (profileId) {
      const profPrefix = `profiles.${profileId}`;
      if (path === profPrefix) return "name";
      if (path === `${profPrefix}.adapter`) return "adapter";
      if (path === `${profPrefix}.access`) return "access";
      if (path === `${profPrefix}.network`) return "network";
      if (path === `${profPrefix}.instructions` || path === `${profPrefix}.instructions_file`) return "instructions";
      if (path === `${profPrefix}.model`) return "model";
      if (path === `${profPrefix}.timeout`) return "timeout";
      if (path === `${profPrefix}.isolation`) return "isolation";
      if (path === `${profPrefix}.max_turns`) return "max_turns";
      if (path === `${profPrefix}.native.mcp` || path.startsWith(`${profPrefix}.native.mcp[`)) return "mcp";
      if (path === `${profPrefix}.skills` || path.startsWith(`${profPrefix}.skills[`)) return "skills";
      if (path === `${profPrefix}.tools` || path.startsWith(`${profPrefix}.tools[`)) {
        const suffix = path.slice(`${profPrefix}.tools`.length);
        const match = /^\[(\d+)\]$/.exec(suffix);
        if (match && Number(match[1]) >= regularToolsCount) return "mcp";
        return "tools";
      }
    }
    return null;
  }

  function applyMemberEdit(config, edit) {
    if (!config || typeof config !== "object" || Array.isArray(config)) {
      throw new Error("config must be an object");
    }
    if (!edit || typeof edit !== "object" || Array.isArray(edit)) {
      throw new Error("edit must be an object");
    }
    const rawName = typeof edit.name === "string" ? edit.name.trim() : "";
    const origName = typeof edit.originalName === "string" ? edit.originalName.trim() : "";
    if (origName && rawName && rawName !== origName) {
      throw new Error("renaming a team member is not allowed");
    }
    const name = origName || rawName;
    if (!name) {
      throw new Error("team member name is required");
    }

    const existingTeam = config.team && typeof config.team === "object" && !Array.isArray(config.team) ? config.team : {};
    const hasExisting = Object.prototype.hasOwnProperty.call(existingTeam, name);
    const isEditMode = Boolean(origName) || edit.isNew === false || edit.mode === "edit";
    const isAddMode = edit.isNew === true || edit.mode === "add";
    if (isEditMode && !hasExisting) {
      throw new Error("renaming a team member is not allowed");
    }
    if (isAddMode && hasExisting) {
      throw new Error(`team member "${name}" already exists`);
    }

    const next = deepClone(config);
    if (!next.team || typeof next.team !== "object" || Array.isArray(next.team)) {
      next.team = {};
    }
    if (!next.profiles || typeof next.profiles !== "object" || Array.isArray(next.profiles)) {
      next.profiles = {};
    }

    const member = hasExisting && next.team[name] && typeof next.team[name] === "object"
      ? next.team[name]
      : {};
    const requestedProfile = typeof edit.profile === "string" ? edit.profile.trim() : "";
    const existingProfileId = hasExisting && typeof member.profile === "string" ? member.profile : "";
    member.profile = existingProfileId || requestedProfile || name;
    const targetProfileId = member.profile;

    if (edit.role !== undefined) {
      member.role = String(edit.role);
    } else if (!hasExisting && member.role === undefined) {
      member.role = "";
    }
    if (edit.description !== undefined) {
      member.description = String(edit.description);
    } else if (!hasExisting && member.description === undefined) {
      member.description = member.role || "";
    }
    next.team[name] = member;

    const hasProfile = Object.prototype.hasOwnProperty.call(next.profiles, targetProfileId)
      && next.profiles[targetProfileId]
      && typeof next.profiles[targetProfileId] === "object"
      && !Array.isArray(next.profiles[targetProfileId]);
    const profile = hasProfile ? next.profiles[targetProfileId] : {};

    if (edit.adapter !== undefined) {
      profile.adapter = String(edit.adapter);
    }
    if (edit.access !== undefined) {
      profile.access = String(edit.access);
    } else if (!hasProfile && profile.access === undefined) {
      profile.access = "read_only";
    }
    if (edit.network !== undefined) {
      profile.network = Boolean(edit.network);
    } else if (!hasProfile && profile.network === undefined) {
      profile.network = false;
    }
    if (edit.instructions !== undefined) {
      if (edit.instructions === null || edit.instructions === "") {
        delete profile.instructions;
      } else {
        profile.instructions = String(edit.instructions);
      }
    }
    if (edit.model !== undefined) {
      const model = edit.model === null ? "" : String(edit.model).trim();
      if (model === "") delete profile.model;
      else profile.model = model;
    }
    if (edit.timeout !== undefined) {
      const timeout = edit.timeout === null ? "" : String(edit.timeout).trim();
      if (timeout === "") delete profile.timeout;
      else profile.timeout = timeout;
    }
    if (edit.isolation !== undefined) {
      const isolation = edit.isolation === null ? "" : String(edit.isolation).trim();
      if (isolation === "") delete profile.isolation;
      else profile.isolation = isolation;
    }
    const rawMaxTurns = edit.max_turns !== undefined ? edit.max_turns : edit.maxTurns;
    if (rawMaxTurns !== undefined) {
      if (rawMaxTurns === null || rawMaxTurns === "") {
        delete profile.max_turns;
      } else if (typeof rawMaxTurns === "number") {
        profile.max_turns = rawMaxTurns;
      } else {
        const text = String(rawMaxTurns).trim();
        profile.max_turns = /^-?\d+$/.test(text) ? Number(text) : text;
      }
    }
    if (edit.skills !== undefined) {
      const skills = cleanStringList(edit.skills);
      if (skills.length > 0) profile.skills = skills;
      else delete profile.skills;
    }
    if (edit.tools !== undefined || edit.mcp !== undefined) {
      const existingSplit = splitProfileGrants(next, profile.tools);
      const regularTools = edit.tools !== undefined ? cleanStringList(edit.tools) : existingSplit.tools;
      const mcpGrants = edit.mcp !== undefined ? cleanStringList(edit.mcp) : existingSplit.mcp;
      const combined = cleanStringList([...regularTools, ...mcpGrants]);
      if (combined.length > 0) profile.tools = combined;
      else delete profile.tools;
    }

    next.profiles[targetProfileId] = profile;
    return next;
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
    permissionLabelKey,
    providerLabelKey,
    splitProfileGrants,
    memberFieldForPath,
    applyMemberEdit,
  };

  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  } else {
    root.GoWorkerLogic = api;
  }
})(typeof globalThis !== "undefined" ? globalThis : this);
