"use strict";

(function (root) {
  // branchOf reads the name that the daemon gives to the workflow of a parallel branch, as {workflow,
  // label}, or gives null for any other task. No name of a workflow has a space.
  function branchOf(task) {
    const [workflow, ...label] = String(task?.workflow ?? "").split(" · ");
    return label.length ? { workflow, label: label.join(" · ") } : null;
  }

  // taskTitle names a task. Every branch has the data of its task, so its label tells them apart.
  function taskTitle(task) {
    const branch = branchOf(task);
    return branch ? `${branch.label} · ${ownTitle({ ...task, workflow: branch.workflow })}` : ownTitle(task);
  }

  function ownTitle(task) {
    const summary = task.inputs?.summary;
    const boardId = task.inputs?.board_id;
    const hasSummary = typeof summary === "string" && summary.trim();
    const hasBoardId = typeof boardId === "string" && boardId.trim();
    if (hasBoardId) {
      if (!hasSummary) return `${boardId} · ${task.workflow}`;
      return summary.startsWith(boardId) ? summary : `${boardId} · ${summary}`;
    }
    if (hasSummary) return summary;
    return firstInputLine(task.inputs) ?? task.workflow;
  }

  // firstInputLine is the first line of a task's brief, issue, or first text
  // input, so a task without a summary is not named only by its workflow.
  function firstInputLine(inputs) {
    if (!inputs || typeof inputs !== "object") return null;
    const preferred = ["brief", "issue", "title", "goal", "prompt", "request"];
    const keys = [...preferred.filter((key) => key in inputs), ...Object.keys(inputs).filter((key) => !preferred.includes(key)).sort()];
    for (const key of keys) {
      const value = inputs[key];
      if (typeof value !== "string") continue;
      const line = value.split("\n").map((part) => part.trim()).find(Boolean);
      if (!line) continue;
      if (line.length <= 80) return line;
      // Cutting between the two halves of a character such as an emoji leaves a broken one.
      const high = line.charCodeAt(78);
      return `${line.slice(0, high >= 0xd800 && high <= 0xdbff ? 78 : 79).trimEnd()}…`;
    }
    return null;
  }

  // isClosed is true for a failure the operator marked handled or that a newer
  // identical task replaced; it no longer needs attention.
  const FINISHED = ["succeeded", "failed", "cancelled", "interrupted", "rejected"];

  function isClosed(task) {
    return task?.handled === true || task?.superseded === true;
  }

  // withOlderTasks adds to a snapshot the finished tasks of an earlier one that the newest
  // page has moved past, so tasks loaded with "Load older" stay in the list. It keeps the
  // earlier snapshot's cursor for the next older page.
  function withOlderTasks(snapshot, earlier) {
    const shown = new Set(snapshot.tasks.map((task) => task.id));
    const kept = earlier.tasks.filter((task) => FINISHED.includes(task.status) && !shown.has(task.id));
    return { ...snapshot, tasks: [...kept, ...snapshot.tasks].sort((a, b) => a.seq - b.seq), next: earlier.next };
  }

  // reloadOlderTasks reads again, through fetchPage, the older finished pages a person loaded,
  // until the snapshot holds as many finished tasks as the earlier one did. The older tasks
  // come from the server, so their handled and superseded marks are current.
  async function reloadOlderTasks(snapshot, earlier, fetchPage) {
    const finished = (list) => list.filter((task) => FINISHED.includes(task.status)).length;
    const wanted = finished(earlier.tasks);
    let merged = snapshot;
    while (merged.next && finished(merged.tasks) < wanted) {
      merged = withOlderTasks(merged, await fetchPage(merged.next));
    }
    return merged;
  }

  // mergeEvents joins two lists of one task's events by sequence number, oldest first.
  function mergeEvents(current, loaded) {
    const bySeq = new Map();
    for (const event of [...(loaded ?? []), ...(current ?? [])]) bySeq.set(event.seq, event);
    return [...bySeq.values()].sort((a, b) => a.seq - b.seq);
  }

  // pruneEvents bounds the events kept in memory for one task. It drops the oldest
  // droppable events (transcript lines) first, so state changes the cockpit reads stay.
  function pruneEvents(events, limit, droppable) {
    let extra = events.length - limit;
    if (extra <= 0) return events;
    return events.filter((event) => {
      if (extra > 0 && droppable.has(event.kind)) {
        extra--;
        return false;
      }
      return true;
    });
  }

  // boardColumns sorts tasks into the board's four columns: the ones that wait to start, the ones in
  // progress, the ones that need the person, and the finished ones. needs holds the IDs from attention. Until
  // the daemon has said what it needs, the status of each task tells.
  function boardColumns(tasks, needs = null) {
    const columns = { queued: [], working: [], needs: [], done: [] };
    const open = ["running", "cancelling", "paused", "waiting"];
    for (const task of tasks ?? []) {
      const waits = needs ? needs.has(task.id)
        : waitsForOperator(task) || (task.status === "waiting" && task.reason === "coordinator_budget_spent")
          || !(["queued", "ready", "succeeded", "rejected", "cancelled", ...open].includes(task.status) || isClosed(task));
      columns[["queued", "ready"].includes(task.status) ? "queued"
        : waits ? "needs" : [...open, "awaiting_approval"].includes(task.status) ? "working" : "done"].push(task);
    }
    const oldest = (a, b) => (a.seq ?? 0) - (b.seq ?? 0);
    const newest = (a, b) => (b.seq ?? 0) - (a.seq ?? 0);
    columns.queued.sort(oldest);
    columns.working.sort(oldest);
    columns.needs.sort(oldest);
    columns.done.sort(newest);
    return columns;
  }

  // taskPips is one mark for each step of a task: "done", "now", or "" for one to come. Past six,
  // the first five and the last one.
  // total is how many steps the workflow has: a task that ended early never reached the rest.
  function taskPips(runs, status, total = 0) {
    const steps = new Map();
    for (const run of runs ?? []) steps.set(run.step, run.state);
    const pips = [...steps].sort((a, b) => a[0] - b[0]).map(([, state]) => status === "succeeded" || state === "done" || state === "ok" ? "done" : state === "todo" ? "" : "now");
    while (pips.length < total) pips.push(status === "succeeded" ? "done" : "");
    return pips.length > 6 ? [...pips.slice(0, 5), pips.at(-1)] : pips;
  }

  // stepCount is how many turns the workflow of a task has, or 0 when the window does not know it.
  function stepCount(workflows, name) {
    const steps = workflowSteps(workflows, name);
    return (Array.isArray(steps) ? steps : []).filter((step) => ["agent", "approval", "tool", "action", "workflow", "parallel"].includes(step.type)).length;
  }

  // timelineRows turns the events of each task into what it did during the last rangeMs, newest
  // activity first. Only what the events prove is drawn; partial says that some history is missing.
  function timelineRows({ tasks, eventsByTask, workflows, members, nowMs, rangeMs }) {
    const from = nowMs - rangeMs;
    const rows = [];
    let partial = false;
    let running = 0;
    for (const task of tasks ?? []) {
      const events = eventsOf(eventsByTask, task.id).filter((event) => Number.isFinite(eventTime(event))).sort((a, b) => a.seq - b.seq);
      const steps = expandSteps(workflowSteps(workflows, task.workflow));
      const spans = [];
      let open = null;
      let turn = { kind: "blue", who: "" };
      let first = "";
      let last = 0;
      const close = (time) => {
        if (open && time > open.from) spans.push({ ...open, to: time });
        open = null;
      };
      const begin = (kind, time, who = "") => {
        if (open?.kind === kind && open.who === who) return;
        close(time);
        open = { kind, who, from: time };
      };
      const end = (kind, time) => {
        close(time);
        if (kind) spans.push({ kind, who: "", from: time, to: time });
      };
      for (const event of events) {
        const time = eventTime(event);
        const data = event.data ?? {};
        switch (event.kind) {
          case "queued": case "submitted": case "ready":
            begin("w", time);
            break;
          case "running":
            begin(turn.kind, time, turn.who);
            break;
          case "member_assigned": {
            const step = steps[event.step] ?? {};
            const member = (members ?? []).find(({ name }) => name === data.member);
            const review = /review/i.test(`${step.role ?? ""} ${step.profile ?? ""} ${member?.role ?? ""}`);
            turn = { kind: review ? "violet" : "blue", who: data.member ?? "" };
            begin(turn.kind, time, turn.who);
            break;
          }
          case "paused":
            begin(waitsForOperator({ status: "paused", reason: data.reason }) ? "you" : "amber", time);
            break;
          case "waiting":
            begin(data.reason === "coordinator_budget_spent" ? "you" : "w", time);
            break;
          case "awaiting_approval":
            begin("you", time);
            break;
          case "approval_approved": case "approval_changes_requested":
            close(time);
            break;
          case "succeeded":
            end("green", time);
            break;
          case "failed": case "interrupted": case "approval_rejected": case "approval_expired":
            if (spans.at(-1)?.kind !== "red") end("red", time);
            break;
          case "cancelled":
            end("", time);
            break;
          default:
            continue;
        }
        first ||= event.kind;
        last = time;
      }
      if (!first) {
        const updated = Date.parse(task.updated_at);
        if (!(updated < from)) partial = true;
        continue;
      }
      if (open) {
        if (FINISHED.includes(task.status)) {
          partial = true;
          close(last);
        } else {
          if (open.kind === "blue" || open.kind === "violet") running += 1;
          last = open.kind === "w" ? last : nowMs;
          close(nowMs);
        }
      }
      const shown = spans.filter((span) => span.to >= from).map((span) => ({ ...span, from: Math.max(span.from, from) }));
      if (!shown.length) continue;
      if (!["queued", "submitted", "ready"].includes(first)) partial = true;
      rows.push({ taskId: task.id, title: taskTitle(task), last, spans: shown });
    }
    rows.sort((a, b) => b.last - a.last);
    return { rows, running, partial };
  }

  const boardNames = ["queued", "working", "needs", "done"];
  // The daemon starts with these words what the resolution of a conflict must meet, and refuses a copy of it.
  const resolutionStart = "The task was already done and approved";
  const cancellable = ["queued", "ready", "running", "awaiting_approval", "paused", "waiting"];

  // boardMoves says what a person does by taking the card of a task to each of the other columns: the
  // action and whether something is asked before it, or why not. A move is a shortcut to an action that the
  // daemon has, never a state of its own. end is how the menu can end the task, which no column does. item
  // is what the inbox says of the task: null when it says nothing, undefined while it is not known.
  function boardMoves(task, item) {
    const starts = taskStatus(task) === "paused_start_approval";
    const columns = boardColumns([task], item === undefined ? null : new Set(item ? [task.id] : []));
    const home = starts ? "" : boardNames.find((name) => columns[name].length);
    const moves = starts ? { queued: noMove("approve_first"), working: canMove("start"), needs: noMove("comes_alone"), done: noMove("not_started") }
      : { queued: queuedMoves, working: workingMoves, needs: neededMoves, done: finishedMoves }[home](task, item);
    const reject = starts || (home === "needs" && waitsForApproval(task, item));
    return { ...moves, end: reject ? "reject" : cancellable.includes(task.status) ? "cancel" : null };
  }

  function canMove(action, asks = false) {
    return { action, asks };
  }

  function noMove(key) {
    return { refused: key };
  }

  function queuedMoves() {
    return { working: noMove("starts_alone"), needs: noMove("comes_alone"), done: noMove("not_done") };
  }

  function workingMoves() {
    return { queued: noMove("team_moves"), needs: noMove("team_moves"), done: noMove("team_ends") };
  }

  function waitsForApproval(task, item) {
    return item ? item.kind === "approval" : task.status === "awaiting_approval";
  }

  // needsRecovery is true for an interrupted task that waits for a recovery decision, which marking it
  // handled does not make: it holds its project, or its workspace has the only copy of its work.
  function needsRecovery(item) {
    return !!(item?.holds || item?.retained);
  }

  // neededMoves are the answers to what a task waits for.
  function neededMoves(task, item) {
    if (waitsForApproval(task, item)) {
      const rounds = !item || canRequestChanges({ ...item, state: "pending" });
      return { queued: noMove("no_return"), working: rounds ? canMove("changes", true) : noMove("no_rounds"), done: canMove("approve", true) };
    }
    if (item?.kind === "ready") {
      return { queued: noMove("was_done"), working: noMove("ended"), done: item.into ? canMove("deliver", true) : noMove("no_branch") };
    }
    if (item?.kind === "delivery") {
      return { queued: noMove("was_done"), working: item.conflicts?.length ? canMove("resolve") : noMove("no_conflict"), done: canMove("redeliver", true) };
    }
    if (task.status === "interrupted" && needsRecovery(item)) {
      const again = againMove(task);
      return { queued: noMove("no_return"), working: again.action === "retry" ? canMove("recover") : again.action ? noMove("decide_first") : again, done: canMove("keep", true) };
    }
    if (task.status === "failed" || (task.status === "interrupted" && item)) {
      return { queued: noMove("no_return"), working: againMove(task), done: canMove("handle", true) };
    }
    return { queued: noMove("no_return"), working: canMove("open"), done: canMove("open") };
  }

  function finishedMoves(task) {
    if (!["failed", "rejected", "cancelled"].includes(task.status)) return { queued: noMove("finished"), working: noMove("finished"), needs: noMove("finished") };
    return { queued: noMove("no_return"), working: againMove(task), needs: noMove("comes_alone") };
  }

  // againMove runs a task that ended without its work once more. The one that resolved a conflict cannot
  // run twice: the task whose delivery conflicts goes back to the team instead.
  function againMove(task) {
    if (branchOf(task)) return noMove("part");
    if (task.superseded) return noMove("replaced");
    const of = resolutionOf(task);
    return of ? { ...canMove("resolve"), of } : canMove("retry");
  }

  // resolutionOf is the task whose conflict this one resolves, or "". A list of tasks does not carry resolves.
  function resolutionOf(task) {
    return task.resolves ?? (task.base_task && task.acceptance?.startsWith(resolutionStart) ? task.base_task : "");
  }

  function boardRowPresentation(group, task, item) {
    if (group === "needs") {
      const kind = item?.kind === "ready" ? "ready" : item ? inboxAlertKind(item) : task.integration?.state === "failed" ? "delivery" : taskStatus(task).replace(/^paused_/, "");
      const verbs = { approval: "needs.do.review", decision_needed: "paths.choose", answer_needed: "ask.answer", delivery: "needs.do.delivery", failed: "cockpit.alert.see_failure", interrupted: "cockpit.alert.see_failure", ready: "needs.do.deliver", login_required: "needs.do.login" };
      const tone = kind === "ready" ? "green" : ["failed", "interrupted", "delivery"].includes(kind) ? "red" : "amber";
      return { tone, icon: kind === "ready" ? "ship" : tone === "red" ? "failed" : "approval", textKey: item?.kind === "approval" || task.status === "awaiting_approval" ? "needs.do.review" : verbs[kind] ?? "cockpit.alert.open" };
    }
    if (group === "working") {
      const waiting = task.status === "awaiting_approval";
      return { tone: waiting || task.status === "paused" ? "amber" : "blue", icon: waiting ? "approval" : task.status === "paused" ? "pause" : "start", statusKey: taskStatus(task) };
    }
    if (group === "queued") return { tone: "neutral", icon: "schedule", textKey: "status.queued" };
    const outcome = taskOutcome(task);
    const looks = { working: ["blue", "start"], needs_you: ["amber", "approval"], to_deliver: ["green", "ship"], delivered: ["green", "done"], done: ["green", "done"], queued: ["neutral", "schedule"], paused: ["neutral", "pause"], rejected: ["red", "failed"], failed: ["red", "failed"], cancelled: ["neutral", "stop"] };
    const failedDelivery = task.integration?.state === "failed";
    const interrupted = task.status === "interrupted";
    const [tone, icon] = failedDelivery || interrupted ? ["red", "failed"] : looks[outcome];
    return { tone: isClosed(task) ? "neutral" : tone, icon, ...(interrupted && !failedDelivery ? { statusKey: "interrupted" } : { textKey: failedDelivery ? "delivery.failed" : `outcome.${outcome}` }) };
  }

  // The words of a decision that the daemon fixes: its last path, and the field of the changed files.
  const elsePath = "else";
  const filesField = "files";
  const inputField = "input.";

  // ruleField splits what a rule looks at into the step that answers it and the name of the answer.
  // A value of the task has no step.
  function ruleField(field) {
    if (field.startsWith("input.")) return { step: "", name: field.slice("input.".length) };
    const dot = field.lastIndexOf(".");
    return { step: field.slice(0, Math.max(dot, 0)), name: field.slice(dot + 1) };
  }

  // taskDecisions pairs each decision of a task with the path that its rules give now, when a later
  // round found another one. A task keeps the path of the first round.
  function taskDecisions(decisions) {
    const byStep = new Map();
    for (const decision of decisions ?? []) {
      const seen = byStep.get(decision.step);
      if (!seen) byStep.set(decision.step, { decision, now: decision.now ?? "" });
      else seen.now = decision.now ?? "";
    }
    return [...byStep.values()];
  }

  // takenPaths maps each decision that a task took to its path. The detail of the task says it, and
  // so do the events of the feed; later rounds repeat the same path.
  function takenPaths({ decisions, events } = {}) {
    const taken = {};
    for (const event of events ?? []) {
      if (event.kind === "step_decided" && event.data?.path) taken[event.data.step] = event.data.path;
    }
    for (const decision of decisions ?? []) {
      if (decision.path) taken[decision.step] = decision.path;
    }
    return taken;
  }

  // stepRoute says whether a task that took these paths runs the step at position i of the workflow:
  // "runs", "skips", or "open" while it depends on a decision whose path is not known.
  function stepRoute(steps, i, taken = {}) {
    const inside = steps[i].in ?? [];
    let route = "runs";
    for (const { decision, path } of inside) {
      if (taken[decision] === undefined) route = "open";
      else if (taken[decision] !== path) return "skips";
    }
    for (const step of steps.slice(0, i)) {
      const path = step.paths?.find((item) => item.name === taken[step.id]);
      if (path?.finish && !inside.some((branch) => branch.decision === step.id)) return "skips";
    }
    return route;
  }

  // stepAt is the position in the workflow of the step that the daemon's counter points at, or -1
  // past the last one. The counter counts the check of an agent step on its own.
  function stepAt(steps, stepIndex) {
    let position = 0;
    return steps.findIndex((step) => {
      position += step.type === "agent" && step.check === true ? 2 : 1;
      return stepIndex < position;
    });
  }

  // knownPaths adds to the paths taken those that hold the current step, since a task on a step took
  // the paths that lead to it. A path taken wins: after a person chooses one, the counter stays on the
  // first step below the decision, which can be of another path, until the task runs again.
  function knownPaths(steps, stepIndex, taken) {
    const inside = steps[stepAt(steps, stepIndex)]?.in ?? [];
    return { ...Object.fromEntries(inside.map(({ decision, path }) => [decision, path])), ...taken };
  }

  // nextIndex moves the counter past the steps that the task skips, to the one that it runs next.
  function nextIndex(steps, stepIndex, paths) {
    let position = 0;
    for (const [i, step] of steps.entries()) {
      const end = position + (step.type === "agent" && step.check === true ? 2 : 1);
      if (stepIndex < end && stepRoute(steps, i, paths) !== "skips") return Math.max(stepIndex, position);
      position = end;
    }
    return Math.max(stepIndex, position);
  }

  // stepProgress lists the steps of a workflow for the task strip. An agent step
  // with a check is one entry, since the check belongs to it; index is the entry's
  // first position in the daemon's step counter, which counts the check on its own.
  // owners maps a step id to the member who worked it, when known. taken holds the paths of the
  // decisions: a step of another path is "skipped", and one that still depends on a decision
  // is left out.
  function stepProgress(steps, stepIndex, status, owners = {}, taken = {}) {
    if (!Array.isArray(steps) || !Number.isInteger(stepIndex) || stepIndex < 0) return [];
    const expanded = steps.reduce((total, step) => total + (step.type === "agent" && step.check === true ? 2 : 1), 0);
    // A finished task points one past its last step.
    if (stepIndex >= expanded && !(status === "succeeded" && stepIndex === expanded)) return [];
    const paths = knownPaths(steps, stepIndex, taken);
    const current = nextIndex(steps, stepIndex, paths);
    const stateAt = (position) => status === "succeeded" || position < current ? "done"
      : position === current && ["failed", "interrupted"].includes(status) ? "failed"
      : position === current && status !== "cancelled" ? "current" : "pending";
    let position = 0;
    return steps.flatMap((step, i) => {
      const check = step.type === "agent" && step.check === true;
      const route = stepRoute(steps, i, paths);
      const states = [stateAt(position), ...(check ? [stateAt(position + 1)] : [])];
      const entry = {
        id: step.id, type: step.type, check, index: position,
        state: states.includes("failed") ? "failed" : states.includes("current") ? "current"
          : states.every((state) => state === "done") ? "done" : "pending",
      };
      if (step.type === "agent" && owners[step.id]) entry.member = owners[step.id];
      if (step.type === "decision" && paths[step.id] !== undefined) entry.path = step.paths?.find((path) => path.name === paths[step.id]) ?? { name: paths[step.id] };
      position += check ? 2 : 1;
      if (route === "open") return [];
      return [route === "skips" ? { ...entry, state: "skipped" } : entry];
    });
  }

  // toolCallText is what an agent gave a tool, for a person: the command itself, or one line for each
  // value. Text that is not a JSON object, such as one cut for its size, stays as it is.
  function toolCallText(text) {
    let input;
    try {
      input = JSON.parse(text);
    } catch {
      return text;
    }
    if (input === null || typeof input !== "object" || Array.isArray(input)) return text;
    const shown = (value) => typeof value === "string" ? value : JSON.stringify(value);
    if (typeof input.command === "string") return input.command;
    const entries = Object.entries(input);
    if (entries.length === 1) return shown(entries[0][1]);
    return entries.map(([name, value]) => {
      const words = shown(value);
      return words.includes("\n") ? `${name}:\n${words}` : `${name}: ${words}`;
    }).join("\n");
  }

  // autoApprovals lists the positions of the approvals that the rules gave without asking a person. The
  // last word on each position counts.
  function autoApprovals(events) {
    const auto = new Map();
    for (const event of events ?? []) {
      if (event.kind === "approval_approved") auto.set(event.step, event.data?.actor?.kind === "auto");
    }
    return new Set([...auto].filter(([, given]) => given).map(([step]) => step));
  }

  // stepPosition says which entry of the task strip a step counter value falls in, counting an
  // agent step and its check as one and leaving out the steps that the task skips. past is true when
  // the task is past its last step, and then n is null. A decision whose path is not known also
  // leaves out n when it comes before that step, and total wherever it is.
  function stepPosition(steps, stepIndex, taken = {}) {
    const list = Array.isArray(steps) ? steps : [];
    const paths = knownPaths(list, stepIndex, taken);
    const at = stepAt(list, nextIndex(list, stepIndex, paths));
    const routes = list.map((step, i) => stepRoute(list, i, paths));
    const count = (some) => some.includes("open") ? null : some.filter((route) => route === "runs").length;
    return { n: at < 0 ? null : count(routes.slice(0, at + 1)), total: count(routes), past: list.length > 0 && at < 0 };
  }

  // stepOwners maps each step id to the member who worked it: the recorded usage
  // rows first, then the roster member running the task for its current step.
  function stepOwners({ task, members, steps }) {
    const owners = {};
    for (const row of task?.steps ?? []) {
      if (row.member) owners[row.step_id] = row.member;
    }
    const running = (members ?? []).find((member) => (member.running ?? []).includes(task?.id));
    const current = stepProgress(steps, task?.step, task?.status).find((entry) => entry.state === "current" && entry.type === "agent");
    if (running && current && !owners[current.id]) owners[current.id] = running.name;
    return owners;
  }

  // parseDiff reads a git patch into the lines that a person reviews: one per file with its
  // path and what happened to it, and those of its hunks. Lines before the first hunk of a
  // file are git's own, so a removed line such as "-- note" is never taken for one of them.
  function parseDiff(patch) {
    const result = { lines: [], files: 0, added: 0, removed: 0 };
    const lines = String(patch ?? "").split("\n");
    if (lines.at(-1) === "") lines.pop();
    let file = null;
    let hunk = false;
    for (const text of lines) {
      if (text.startsWith("diff --git ")) {
        file = { kind: "file", text: text.replace(/^diff --git (?:.* )?"?b\//, "").replace(/"$/, ""), change: "" };
        hunk = false;
        result.files++;
        result.lines.push(file);
      } else if (text.startsWith("@@")) {
        hunk = true;
        result.lines.push({ kind: "hunk", text });
      } else if (hunk) {
        const kind = { "+": "add", "-": "del" }[text[0]] ?? "ctx";
        if (kind === "add") result.added++;
        if (kind === "del") result.removed++;
        result.lines.push({ kind, text });
      } else if (file) {
        if (text.startsWith("new file")) file.change = "added";
        else if (text.startsWith("deleted file")) file.change = "deleted";
        else if (text.startsWith("rename from ")) Object.assign(file, { change: "renamed", from: text.slice(12) });
        else if (/^(GIT binary patch|Binary files )/.test(text)) result.lines.push({ kind: "binary", text: "" });
      }
    }
    return result;
  }

  function statusSummary({ paused = false, failed = 0, interrupted = 0, running = 0, waiting = 0, needsReview = 0 } = {}) {
    const hasFailure = failed > 0 || interrupted > 0;
    const tone = hasFailure ? "red" : (paused || needsReview > 0 ? "amber" : "green");
    const parts = [];
    if (paused) parts.push({ key: "summary.paused" });
    else if (!hasFailure) parts.push({ key: "summary.ready" });
    for (const [key, count] of [
      ["summary.failed", failed],
      ["summary.interrupted", interrupted],
      ["summary.needs_review", needsReview],
      ["summary.working", running],
      ["summary.waiting", waiting],
    ]) {
      if (count > 0) parts.push({ key, count });
    }
    return { tone, parts };
  }

  // Slot holders from the hub snapshot. An older daemon omits active_tasks, so the
  // running and cancelling tasks stand in for it and capacity is one.
  function activeSlots(hub, tasks) {
    const list = tasks ?? [];
    if (Array.isArray(hub?.active_tasks)) {
      const byId = new Map(list.map((task) => [task.id, task]));
      const max = Number.isInteger(hub.max_slots) && hub.max_slots >= 1 ? hub.max_slots : 1;
      const active = hub.active_tasks.map((id) => byId.get(id)).filter(Boolean);
      return { tasks: active, used: hub.active_tasks.length, max: Math.max(max, hub.active_tasks.length) };
    }
    const active = list.filter((task) => task.status === "running" || task.status === "cancelling");
    return { tasks: active, used: active.length, max: 1 };
  }

  // usedReferences lists the references of earlier tasks, newest first, with the title of the last task of each.
  function usedReferences(tasks, max = 30) {
    const titles = new Map();
    for (const task of [...(tasks ?? [])].sort((a, b) => (b.seq ?? 0) - (a.seq ?? 0))) {
      const code = typeof task.inputs?.board_id === "string" ? task.inputs.board_id.trim() : "";
      if (code && !titles.has(code)) titles.set(code, taskTitle(task));
    }
    return [...titles].slice(0, max).map(([code, title]) => ({ code, title }));
  }

  function newestTask(tasks) {
    return tasks.reduce((latest, task) => ((task.seq ?? 0) > (latest?.seq ?? -1) ? task : latest), undefined);
  }

  // taskOrigin reads a task's source: who admitted it, and the trigger ID for a
  // trigger admission or the token name for an external agent. Unknown or missing sources count as the operator's.
  function taskOrigin(source) {
    if (typeof source === "string" && source.startsWith("trigger/") && source.length > "trigger/".length) {
      return { kind: "trigger", trigger: source.slice("trigger/".length) };
    }
    if (typeof source === "string" && source.startsWith("token/") && source.length > "token/".length) {
      return { kind: "token", token: source.slice("token/".length) };
    }
    if (source === "agent" || (typeof source === "string" && source.startsWith("agent/"))) return { kind: "agent" };
    if (source === "workflow") return { kind: "workflow" };
    if (source === "recovery") return { kind: "recovery" };
    return { kind: "operator" };
  }

  // workflowTriggers lists the triggers that start a workflow, sorted by ID.
  function workflowTriggers(triggers, workflow) {
    return (triggers ?? []).filter((trigger) => trigger.workflow === workflow)
      .sort((a, b) => String(a.id).localeCompare(String(b.id)));
  }

  // readCron reads a cron as one of the choices of the trigger form; "cron" is any other.
  function readCron(cron) {
    const choice = { repeat: "cron", time: "09:00", weekday: "1", day: "1", cron: cron ?? "" };
    const [minute, hour, day, month, weekday, ...rest] = choice.cron.trim().split(/\s+/);
    if (weekday === undefined || rest.length || month !== "*") return choice;
    if (minute === "0" && [hour, day, weekday].every((field) => field === "*")) return { ...choice, repeat: "hourly" };
    const within = (field, low, high) => /^\d{1,2}$/.test(field) && Number(field) >= low && Number(field) <= high;
    if (!within(minute, 0, 59) || !within(hour, 0, 23)) return choice;
    const time = `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`;
    if (day === "*" && weekday === "*") return { ...choice, repeat: "daily", time };
    if (day === "*" && weekday === "1-5") return { ...choice, repeat: "weekdays", time };
    if (day === "*" && within(weekday, 0, 7)) return { ...choice, repeat: "weekly", time, weekday: String(Number(weekday) % 7) };
    if (weekday === "*" && within(day, 1, 31)) return { ...choice, repeat: "monthly", time, day: String(Number(day)) };
    return choice;
  }

  // writeCron is the cron of a choice of the trigger form.
  function writeCron({ repeat, time, weekday, day, cron }) {
    if (repeat === "cron") return cron.trim().split(/\s+/).join(" ");
    if (repeat === "hourly") return "0 * * * *";
    const [hour, minute] = time.split(":").map(Number);
    const days = { daily: "* * *", weekdays: "* * 1-5", weekly: `* * ${weekday}`, monthly: `${day} * *` };
    return `${minute} ${hour} ${days[repeat]}`;
  }

  // newTriggerID names a trigger after its workflow and what starts it.
  function newTriggerID(taken, workflow, source) {
    const suffix = { schedule: "schedule", git: "commits", github: "issues", pull_request: "pulls", mail: "mail", workflow: "after" }[source] ?? source;
    const base = `${workflow.slice(0, 48)}-${suffix}`;
    for (let n = 1; ; n++) {
      const id = n === 1 ? base : `${base}-${n}`;
      if (!Object.hasOwn(taken ?? {}, id)) return id;
    }
  }

  // mailSection leaves out what the daemon fills in by itself.
  function mailSection({ address, from, server, verifier, folder }) {
    const optional = Object.entries({ server, verifier, folder }).map(([name, text]) => [name, text.trim()]).filter(([, text]) => text);
    return { address: address.trim(), from: from.split(/[\s,;]+/).filter(Boolean), ...Object.fromEntries(optional) };
  }

  // needsMailServer reports whether the provider of an address is one that the daemon does not know.
  function needsMailServer(address) {
    const [, domain = ""] = address.trim().toLowerCase().split("@");
    return /\.[a-z]{2,}$/.test(domain) && !["gmail.com", "googlemail.com", "icloud.com", "me.com", "mac.com"].includes(domain);
  }

  // readSample is the JSON object in the text, or null when it is something else.
  function readSample(text) {
    try {
      const value = JSON.parse(text);
      return value && typeof value === "object" && !Array.isArray(value) ? value : null;
    } catch {
      return null;
    }
  }

  // sampleValues names the fields of an example as templates read them.
  function sampleValues(text) {
    return Object.keys(readSample(text) ?? {}).filter((name) => /^[A-Za-z_]\w*$/.test(name)).map((name) => `data.${name}`);
  }

  // webhookExample is a command that starts the trigger. Without the key at hand it names where it goes.
  function webhookExample(address, key, certificate) {
    const trust = certificate ? " --cacert goworker.pem" : "";
    return `curl${trust} ${address} \\\n  -H "Authorization: Bearer ${key || "KEY"}" \\\n  -H "Content-Type: application/json" \\\n  -d '{"title":"Hello"}'`;
  }

  // withWebhooks is the configuration with other programs let in as the form says.
  function withWebhooks(config, { reach, port, address }) {
    const next = deepClone(config);
    delete next.webhooks;
    if (!reach) return next;
    next.webhooks = { reach };
    if (Number(port)) next.webhooks.port = Number(port);
    if (reach === "outside") next.webhooks.public_url = `https://${address.trim().replace(/^https:\/\//i, "").replace(/\/+$/, "")}`;
    return next;
  }

  // buildTrigger turns the trigger form into its configuration. It keeps the limits that the form does not show.
  function buildTrigger(form, previous) {
    const limits = { ...previous?.limits };
    for (const [name, value] of [["max_open", form.maxOpen], ["max_per_day", form.maxPerDay]]) {
      if (Number(value) > 0) limits[name] = Number(value);
      else delete limits[name];
    }
    const own = {
      schedule: () => ({ cron: writeCron(form), timezone: form.timezone, catch_up: form.catchUp }),
      git: () => ({ branch: form.branch.trim() }),
      github: () => ({ repository: form.repository.trim(), label: form.label.trim() }),
      pull_request: () => ({ repository: form.repository.trim(), branch: form.branch.trim(), ...(form.drafts && { drafts: true }) }),
      mail: () => ({ mail: mailSection(form) }),
      workflow: () => ({ after: form.after, outcome: form.outcome }),
      webhook: () => (form.sample.trim() ? { sample: readSample(form.sample) } : {}),
    }[form.source]();
    const inputs = Object.fromEntries(Object.entries(form.inputs).filter(([, text]) => text.trim()));
    const rules = (form.rules ?? []).map(({ field, is, value }) => ({ field, is, value: value.trim() })).filter(({ value }) => value);
    const conditions = rules.length ? { conditions: { match: form.match === "any" ? "any" : "all", rules } } : {};
    return { source: form.source, project: form.project, ...own, ...conditions, target: { workflow: form.workflow, inputs }, limits };
  }

  // withTrigger is the configuration with a trigger added or changed, or removed when it is null.
  function withTrigger(config, id, trigger) {
    const next = deepClone(config);
    next.triggers = { ...next.triggers };
    if (trigger) next.triggers[id] = trigger;
    else delete next.triggers[id];
    if (!Object.keys(next.triggers).length) delete next.triggers;
    return next;
  }

  // triggerLastEvent is a trigger's newest audit event, if any.
  function triggerLastEvent(trigger) {
    let latest = null;
    for (const event of trigger?.events ?? []) {
      if (!latest || event.seq > latest.seq) latest = event;
    }
    return latest;
  }

  // reportFacts lists the figures of an audit report's totals that the task
  // detail shows, in order. A null token count is unknown and is left out.
  function reportFacts(totals) {
    if (!totals) return [];
    const facts = [
      { key: "report.fact.steps", value: totals.steps, kind: "count" },
      { key: "report.fact.duration", value: totals.duration_ms, kind: "duration" },
      { key: "report.fact.waited", value: totals.waited_ms, kind: "duration" },
      { key: "report.fact.tokens_in", value: totals.tokens_in, kind: "count" },
      { key: "report.fact.tokens_out", value: totals.tokens_out, kind: "count" },
      { key: "report.fact.failed_checks", value: totals.failed_checks, kind: "count" },
      { key: "report.fact.repairs", value: totals.repairs, kind: "count" },
      { key: "report.fact.revisions", value: totals.revisions, kind: "count" },
    ];
    return facts.filter((fact) => fact.value !== null && fact.value !== undefined && !(fact.kind === "duration" && fact.key === "report.fact.waited" && fact.value === 0));
  }

  // reportCut says what an audit report left out, so the view can say so.
  function reportCut(report) {
    return {
      truncated: report?.truncated === true,
      detailOmitted: report?.detail_omitted === true,
      omittedTasks: report?.omitted_tasks ?? 0,
      omittedChoices: report?.omitted_choices ?? 0,
    };
  }

  // isRetry says that a person sent an interrupted task again. Its parent is that task, which did
  // not launch it.
  // parentLink says what a task is of the one that it comes from: a "retry", a "part" that a step of
  // its workflow sent, or work that an agent "launched".
  function parentLink(task) {
    return isRetry(task) ? "retry" : taskOrigin(task.source).kind === "workflow" ? "part" : "launched";
  }

  function isRetry(task) {
    return task.source === "recovery";
  }

  // taskFamilies answers, for the ID of a task, which task of the list launched it or is retried by
  // it, if any, the tasks it launched, oldest first, and its own retry.
  function taskFamilies(tasks) {
    const byId = new Map();
    const children = new Map();
    const retries = new Map();
    for (const task of tasks ?? []) {
      byId.set(task.id, task);
      if (!task.parent_id) continue;
      if (isRetry(task)) {
        retries.set(task.parent_id, task);
        continue;
      }
      if (!children.has(task.parent_id)) children.set(task.parent_id, []);
      children.get(task.parent_id).push(task);
    }
    for (const list of children.values()) list.sort((a, b) => (a.seq ?? 0) - (b.seq ?? 0));
    return (id) => ({ parent: byId.get(byId.get(id)?.parent_id) ?? null, children: children.get(id) ?? [], retry: retries.get(id) ?? null });
  }

  // taskFamily is the family of one task.
  function taskFamily(tasks, id) {
    return taskFamilies(tasks)(id);
  }

  // missionTasks lists a task and every task below it whose status is in cancellable,
  // parents first, so the pilot sees exactly what cancelling the mission would stop.
  function missionTasks(tasks, rootId, cancellable) {
    const list = tasks ?? [];
    const found = [];
    const seen = new Set([rootId]);
    for (let queue = [rootId]; queue.length;) {
      const id = queue.shift();
      const task = list.find((item) => item.id === id);
      if (task && cancellable.has(task.status)) found.push(task);
      for (const child of list.filter((item) => item.parent_id === id && !seen.has(item.id))) {
        seen.add(child.id);
        queue.push(child.id);
      }
    }
    return found;
  }

  // workflowSteps lists the steps that a task goes through: those of its workflow, or those of the
  // parallel branch that it is. Two branches with the same label and other steps cannot be told apart.
  function workflowSteps(workflows, name) {
    const branch = branchOf({ workflow: name });
    if (!branch) return workflows?.[name]?.steps;
    const named = (workflows?.[branch.workflow]?.steps ?? []).flatMap((step) => step.branches ?? []).filter((one) => (one.label || one.name) === branch.label);
    return named.length === 1 ? named[0].steps : undefined;
  }

  // branchStates maps the steps of the branches of a task to their states: those of the tasks that do
  // them, or the one of the parallel step when the window does not know them.
  function branchStates({ steps, states, batches, taken }) {
    const inside = {};
    for (const step of (steps ?? []).filter(({ branches }) => branches)) {
      const sent = batches.find((batch) => batch.step === step.id);
      for (const [index, branch] of step.branches.entries()) {
        const task = sent?.tasks[index];
        const own = task?.status ? stepProgress(branch.steps, task.step, task.status, {}, taken(task)) : [];
        const rest = states[step.id] === "skipped" ? "skipped" : states[step.id] === "done" ? "done" : "pending";
        for (const { id } of branch.steps) inside[id] = own.find((entry) => entry.id === id)?.state ?? rest;
      }
    }
    return inside;
  }

  // sentBatches lists what the workflow steps of a task sent, the last batch of each step, with the
  // tasks that the window knows. waits says that the step goes on only when they end. A parallel step
  // sends its branches: branches has their names, in the order of the tasks.
  function sentBatches({ task, tasks, events, workflows }) {
    const steps = expandSteps(workflowSteps(workflows, task.workflow));
    const batches = new Map();
    for (const { kind, step, data } of [...(events ?? [])].sort((a, b) => a.seq - b.seq)) {
      if (kind !== "tasks_sent" || !data?.step) continue;
      const { workflow = "", branches } = steps[step] ?? {};
      batches.set(data.step, { step: data.step, target: workflow, waits: data.wait === true, ids: data.tasks ?? [], ...(branches && { branches: branches.map((branch) => branch.label || inputLabel(branch.name)) }) });
    }
    return [...batches.values()].map(({ ids, ...batch }) => {
      const sent = ids.map((id) => (tasks ?? []).find((item) => item.id === id) ?? { id });
      const ended = sent.filter(({ status }) => FINISHED.includes(status));
      return { ...batch, tasks: sent, total: sent.length, left: sent.length - ended.length, succeeded: ended.filter(({ status }) => status === "succeeded").length };
    });
  }

  // stoppedWith lists the tasks that end when a person cancels one: those that it waits for, and those
  // that they wait for in turn. batchesOf gives the batches of a task.
  function stoppedWith(task, batchesOf, cancellable) {
    return batchesOf(task).filter(({ waits }) => waits).flatMap((batch) => batch.tasks)
      .flatMap((sent) => [...(cancellable.has(sent.status) ? [sent] : []), ...(sent.workflow ? stoppedWith(sent, batchesOf, cancellable) : [])]);
  }

  // awaitedMember names who a running task waits for because they are busy: one member, or the role that
  // several have. It is "" when the task does not wait for anyone.
  function awaitedMember(task, members) {
    const busy = (members ?? []).filter(({ queued }) => queued?.includes(task.id));
    return task.status !== "running" || !busy.length ? "" : busy.length > 1 ? busy[0].role : busy[0].name;
  }

  // branchWork says where the changes of a parallel branch are, as "waiting", "joined", "deleted" or
  // "kept", or is "" when it made none. Its Git branch goes away once the task ends well with them.
  function branchWork(task, parent) {
    if (!branchOf(task) || task.status !== "succeeded" || !task.delivery?.branch || task.reason === "no changes to deliver" || !parent) return "";
    if (parent.status === "succeeded") return "deleted";
    return FINISHED.includes(parent.status) ? "kept" : parent.status === "waiting" ? "waiting" : "joined";
  }

  // childProgress counts launched tasks that finished successfully.
  function childProgress(children) {
    const list = children ?? [];
    return { done: list.filter((task) => task.status === "succeeded").length, total: list.length };
  }

  function canRequestChanges(approval) {
    if (!approval || approval.state !== "pending") return false;
    const max = Number(approval.max_revisions ?? 0);
    const used = Number(approval.revisions ?? 0);
    return max > 0 && used < max;
  }

  function filterTasks(tasks, project) {
    return project ? (tasks ?? []).filter((task) => task.project === project) : tasks ?? [];
  }

  // taskProjects lists the projects of the tasks by name.
  function taskProjects(tasks) {
    return [...new Set((tasks ?? []).map((task) => task.project).filter(Boolean))].sort((a, b) => a.localeCompare(b));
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

  function quotaCountdown(resumeAt, nowMs = Date.now()) {
    if (!resumeAt) return null;
    const targetMs = new Date(resumeAt).getTime();
    if (!Number.isFinite(targetMs)) return null;
    const diffMs = targetMs - Number(nowMs);
    if (!Number.isFinite(diffMs) || diffMs <= 0) {
      return { key: "task.countdown.soon", params: {} };
    }
    return { key: "task.countdown.in", ms: diffMs };
  }

  // taskStatus is the status to show. A paused task that waits for the
  // operator (a login, a repin, an answer, or the path of a decision) shows that instead of a usage limit.
  const operatorPauses = new Set(["login_required", "config_changed", "decision_needed", "answer_needed", "start_approval"]);
  function waitsForOperator(task) {
    return task?.status === "paused" && operatorPauses.has(task.reason);
  }
  function taskStatus(task) {
    const budget = task?.status === "paused" && task.reason === "budget";
    return waitsForOperator(task) || budget ? `paused_${task.reason}` : task?.status;
  }

  function taskStopBanner(task, nowMs = Date.now()) {
    if (!task || typeof task !== "object") return null;
    switch (taskStatus(task)) {
      case "paused_config_changed":
      case "paused_login_required":
      case "paused_decision_needed":
      case "paused_answer_needed":
      case "paused_start_approval":
        return { kind: taskStatus(task), tone: "amber" };
      case "paused_budget":
      case "paused": {
        const validResume = Boolean(task.resume_at) && Number.isFinite(new Date(task.resume_at).getTime());
        return {
          kind: taskStatus(task),
          tone: "amber",
          resumeAt: validResume ? String(task.resume_at) : null,
          countdown: validResume ? quotaCountdown(task.resume_at, nowMs) : null,
        };
      }
      case "awaiting_approval":
        return { kind: "awaiting_approval", tone: "amber" };
      case "failed":
      case "interrupted":
        return {
          kind: task.status,
          tone: "red",
          reason: typeof task.reason === "string" ? task.reason : "",
        };
      case "cancelled":
        return {
          kind: "cancelled",
          tone: "neutral",
          reason: typeof task.reason === "string" ? task.reason : "",
        };
      default:
        return null;
    }
  }

  function formatStepDuration(durationMs, translate, formatInt = String) {
    if (durationMs === null || durationMs === undefined) return "—";
    const ms = Number(durationMs);
    if (!Number.isFinite(ms) || ms < 0) return "—";
    const seconds = Math.floor(ms / 1000);
    if (seconds < 60) return translate("duration.seconds", { n: formatInt(seconds) });
    const totalMin = Math.floor(seconds / 60);
    const hours = Math.floor(totalMin / 60);
    const minutes = totalMin % 60;
    const parts = [];
    if (hours) parts.push(translate("duration.hours", { n: formatInt(hours) }));
    if (minutes) parts.push(translate("duration.minutes", { n: formatInt(minutes) }));
    return parts.join(" ");
  }

  function nullableStepNumber(value) {
    if (value === null || value === undefined || value === "") return null;
    const num = Number(value);
    return Number.isFinite(num) ? num : null;
  }

  function stepCostTable(steps) {
    if (!Array.isArray(steps) || steps.length === 0) return null;
    const rows = steps.map((raw, idx) => {
      const stepNum = Number.isInteger(raw?.step) && raw.step >= 0 ? raw.step : null;
      const rawId = typeof raw?.step_id === "string" ? raw.step_id.trim() : "";
      const step = rawId && stepNum !== null
        ? `${stepNum + 1}. ${rawId}`
        : rawId || String((stepNum ?? idx) + 1);
      const profile = typeof raw?.profile === "string" && raw.profile.trim() ? raw.profile.trim() : null;
      const rawDur = nullableStepNumber(raw?.duration_ms);
      const duration_ms = rawDur !== null && rawDur >= 0 ? rawDur : null;
      const tokens_in = nullableStepNumber(raw?.tokens_in);
      const tokens_out = nullableStepNumber(raw?.tokens_out);
      const cost_micro_usd = nullableStepNumber(raw?.cost_micro_usd);
      return { step, profile, duration_ms, tokens_in, tokens_out, cost_micro_usd };
    });
    const columns = {
      profile: rows.some((r) => r.profile !== null),
      duration: rows.some((r) => r.duration_ms !== null),
      tokensIn: rows.some((r) => r.tokens_in !== null),
      tokensOut: rows.some((r) => r.tokens_out !== null),
      cost: rows.some((r) => r.cost_micro_usd !== null),
    };
    const total = {
      duration_ms: columns.duration ? rows.reduce((sum, r) => sum + (r.duration_ms ?? 0), 0) : null,
      tokens_in: columns.tokensIn ? rows.reduce((sum, r) => sum + (r.tokens_in ?? 0), 0) : null,
      tokens_out: columns.tokensOut ? rows.reduce((sum, r) => sum + (r.tokens_out ?? 0), 0) : null,
      cost_micro_usd: columns.cost ? rows.reduce((sum, r) => sum + (r.cost_micro_usd ?? 0), 0) : null,
    };
    return { columns, rows, total };
  }

  function formatInputPreview(value, limit = 200) {
    const text = typeof value === "string" ? value : (JSON.stringify(value) ?? "");
    if (text.length <= limit) return { preview: text, full: null };
    let cut = limit;
    if (cut > 0) {
      const code = text.charCodeAt(cut - 1);
      if (code >= 0xd800 && code <= 0xdbff) cut--;
    }
    return { preview: `${text.slice(0, cut)}…`, full: text };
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

  // memberProviders lists what can run a member, in order: the adapter of its
  // profile, and then the others that share the work with it.
  function memberProviders(profile) {
    return [{ adapter: profile?.adapter ?? "", model: profile?.model ?? profile?.models?.[0] ?? "" },
      ...(profile?.alternates ?? []).map(({ adapter, model }) => ({ adapter, model: model ?? "" }))];
  }

  const efforts = ["low", "medium", "high", "xhigh", "max"];

  // memberModelList is the ordered list of models that the form saves. A member with several
  // providers has none: each provider runs its one model.
  function memberModelList(providers) {
    return providers.length > 1 ? undefined : providers[0]?.models?.filter(Boolean);
  }

  // memberModels lists every model that can run a member, each with its provider.
  function memberModels(providers) {
    const list = memberModelList(providers);
    return providers.flatMap(({ adapter, model }) => (list?.length ? list : [model]).map((id) => ({ adapter, id })));
  }

  function catalogEntry({ adapter, id }, catalogs) {
    return catalogs.get(adapter)?.find((entry) => entry.id === id);
  }

  // acceptsEffort is true for a model that is not in the catalog of its provider, or whose entry
  // does not say what it accepts.
  function acceptsEffort(model, effort, catalogs) {
    const levels = catalogEntry(model, catalogs)?.supported_reasoning_levels;
    return !levels?.length || levels.some((level) => level.effort === effort);
  }

  // memberEfforts lists the efforts that every model of a member accepts. byDefault is the one that
  // the only model uses on its own, when the catalog says so.
  function memberEfforts(providers, catalogs) {
    const models = memberModels(providers);
    const byDefault = models.length === 1 ? catalogEntry(models[0], catalogs)?.default_reasoning_level : "";
    return {
      offered: efforts.filter((effort) => models.every((model) => acceptsEffort(model, effort, catalogs))),
      byDefault: efforts.includes(byDefault) ? byDefault : "",
    };
  }

  // addsEffortConflict tells whether an edit gives a model an effort that it does not accept. A pair
  // that was already saved does not count, so the rest of that member can still be edited.
  function addsEffortConflict(providers, effort, saved, catalogs) {
    if (!effort) return false;
    const wasSaved = (model) => effort === saved.effort
      && saved.models.some(({ adapter, id }) => adapter === model.adapter && id === model.id);
    return memberModels(providers).some((model) => !acceptsEffort(model, effort, catalogs) && !wasSaved(model));
  }

  // applyMemberProviders writes who runs the profile and how they share the work.
  // Providers that take turns work at the same time, so the member gets a place
  // for each one, and the hub and the projects room for them.
  function applyMemberProviders(config, member, profile, { adapter, alternates, adapter_strategy: strategy }) {
    const places = () => (profile.adapter_strategy === "rotate" ? memberProviders(profile).length : 1);
    const before = places();
    const nextAdapter = String(adapter ?? profile.adapter ?? "");
    if (profile.adapter !== nextAdapter || alternates.length) {
      delete profile.models;
      delete profile.model_strategy;
    }
    profile.adapter = nextAdapter;
    if (alternates.length === 0) {
      delete profile.alternates;
      delete profile.adapter_strategy;
    } else {
      profile.alternates = alternates.map((other) => ({ adapter: other.adapter, ...(other.model ? { model: other.model } : {}) }));
      if (strategy === "rotate") profile.adapter_strategy = strategy;
      else delete profile.adapter_strategy;
    }
    const now = places();
    if (now === before || (member.max_parallel ?? 1) !== before) return;
    member.max_parallel = now;
    if (now < before) return;
    config.max_slots = (config.max_slots ?? 1) + now - before;
    for (const project of Object.values(config.projects ?? {})) project.max_parallel = (project.max_parallel ?? 1) + now - before;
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
      if (path === `${profPrefix}.adapter` || path.startsWith(`${profPrefix}.alternates`) || path === `${profPrefix}.adapter_strategy`) return "adapter";
      if (path === `${profPrefix}.access`) return "access";
      if (path === `${profPrefix}.network`) return "network";
      if (path === `${profPrefix}.instructions` || path === `${profPrefix}.instructions_file`) return "instructions";
      if (path === `${profPrefix}.model` || path === `${profPrefix}.models` || path.startsWith(`${profPrefix}.models[`)) return "model";
      if (path === `${profPrefix}.effort`) return "effort";
      if (path === `${profPrefix}.timeout`) return "timeout";
      if (path === `${profPrefix}.isolation`) return "isolation";
      if (path === `${profPrefix}.max_turns`) return "max_turns";
      if (path === `${profPrefix}.native.mcp` || path.startsWith(`${profPrefix}.native.mcp[`)) return "mcp";
      if (path === `${profPrefix}.skills` || path.startsWith(`${profPrefix}.skills[`)) return "skills";
      if (path === `${profPrefix}.tools` || path.startsWith(`${profPrefix}.tools[`)) {
        const suffix = path.slice(`${profPrefix}.tools`.length);
        const match = /^\[(\d+)]$/.exec(suffix);
        if (match && Number(match[1]) >= regularToolsCount) return "mcp";
        return "tools";
      }
    }
    return null;
  }

  // editedName validates an edit request and returns the original and target names; renames are not allowed.
  function editedName(config, edit, noun, label) {
    if (!config || typeof config !== "object" || Array.isArray(config)) {
      throw new Error("config must be an object");
    }
    if (!edit || typeof edit !== "object" || Array.isArray(edit)) {
      throw new Error("edit must be an object");
    }
    const rawName = typeof edit.name === "string" ? edit.name.trim() : "";
    const origName = typeof edit.originalName === "string" ? edit.originalName.trim() : "";
    if (origName && rawName && rawName !== origName) {
      throw new Error(`renaming ${noun} is not allowed`);
    }
    const name = origName || rawName;
    if (!name) {
      throw new Error(`${label} name is required`);
    }
    return { origName, name };
  }

  // copyName proposes the name of a copy: the same one with the next free number. It leaves room for
  // the number in the 32 characters of a name.
  function copyName(config, name) {
    const base = name.replace(/-\d{1,2}$/, "").slice(0, 28).replace(/-+$/, "");
    return freeId(base, new Set([base, ...Object.keys(config?.team ?? {})]));
  }

  // sharedRole says who else has the role that a copy would have, and why the copy cannot do the steps
  // that ask for it. Any free member with the role takes a step, so all of them have to be able to do it.
  // problem is "read_only", "edits", "submit", "provider", or "" when the role can be shared.
  function sharedRole(config, { role, access, adapters, tools }) {
    const team = Object.entries(config?.team ?? {}).map(([name, member]) => ({ name, role: member.role, profile: config.profiles?.[member.profile || name] }));
    const withRole = (wanted) => team.filter((member) => member.role === wanted);
    const mayEdit = (value) => ["edit", "edit_and_run"].includes(value);
    const others = withRole(role);
    const names = others.map(({ name }) => name).sort();
    const flows = Object.entries(config?.workflows ?? {}).map(([id, { steps }]) => ({ id, placed: placedSteps(steps) }));
    const asking = flows.filter(({ placed }) => placed.some(({ step }) => step.role === role)).map(({ id }) => id).sort();
    if (!names.length || !asking.length) return { names, problem: "", workflows: [] };
    const edits = mayEdit(access);
    if (!edits && others.every(({ profile }) => mayEdit(profile?.access))) return { names, problem: "read_only", workflows: asking };
    if (edits && !others.some(({ profile }) => mayEdit(profile?.access))) return { names, problem: "edits", workflows: asking };
    if (!tools.includes("task.submit") && others.every(({ profile }) => profile?.tools?.includes("task.submit"))) return { names, problem: "submit", workflows: asking };
    // A review by another provider looks back at each step that can edit before it in some task, up to
    // one that runs in every such task. Inside a parallel branch it looks only at that branch.
    const unreviewed = flows.filter(({ placed }) => placed.some((review, index) => {
      if (!review.step.cross_provider) return false;
      const reviewers = withRole(review.step.role).map(({ profile }) => memberProviders(profile).map(({ adapter }) => adapter));
      if (review.step.role === role) reviewers.push(adapters);
      if (adapters.every((adapter) => reviewers.flat().some((other) => other !== adapter))) return false;
      for (const before of placed.slice(0, index).reverse()) {
        if (before.step.type !== "agent" || branchAround(before) !== branchAround(review) || !canBefore(before, review)) continue;
        const own = before.step.role === role;
        if (!(own && edits) && !stepProfiles(config, before.step).some((id) => mayEdit(config.profiles?.[id]?.access))) continue;
        if (own) return true;
        if (alwaysBefore(before, review)) return false;
      }
      return false;
    })).map(({ id }) => id).sort();
    return { names, problem: unreviewed.length ? "provider" : "", workflows: unreviewed };
  }

  // applyMemberEdit writes what the form of a member says. A copy starts from its source, the member and
  // the profile that it copies, so it also keeps the settings that the form does not show.
  function applyMemberEdit(config, edit) {
    const { origName, name } = editedName(config, edit, "a team member", "team member");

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
      : deepClone(edit.source?.member ?? {});
    if (edit.source) member.profile = freeId(name, new Set(Object.keys(next.profiles)));
    const requestedProfile = typeof edit.profile === "string" ? edit.profile.trim() : "";
    const existingProfileId = (hasExisting || edit.source) && typeof member.profile === "string" ? member.profile : "";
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
    const profile = hasProfile ? next.profiles[targetProfileId] : deepClone(edit.source?.profile ?? {});

    if (edit.alternates !== undefined) {
      applyMemberProviders(next, member, profile, edit);
    } else if (edit.adapter !== undefined) {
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
    if (edit.models !== undefined) {
      if (edit.models.length) {
        profile.models = [...edit.models];
        delete profile.model;
      } else {
        delete profile.models;
        delete profile.model;
      }
      if (edit.models.length < 2) delete profile.model_strategy;
    } else if (edit.model !== undefined) {
      delete profile.models;
      delete profile.model_strategy;
      const model = edit.model === null ? "" : String(edit.model).trim();
      if (model === "") delete profile.model;
      else profile.model = model;
    }
    if (edit.effort !== undefined) {
      if (edit.effort) profile.effort = edit.effort;
      else delete profile.effort;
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

  const yamlReservedWords = new Set([
    "null", "~", "true", "false", "yes", "no", "on", "off", "y", "n",
    ".nan", ".inf", "+.inf", "-.inf",
  ]);

  const manifestIdRegex = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;

  function utf8ByteLength(value) {
    const text = String(value ?? "");
    if (typeof TextEncoder !== "undefined") {
      return new TextEncoder().encode(text).byteLength;
    }
    if (typeof Buffer !== "undefined") {
      return Buffer.byteLength(text, "utf8");
    }
    return text.length;
  }

  function needsYamlQuotes(str, isKey = false) {
    if (str.length === 0) return true;
    if (str.trim() !== str) return true;
    if (/[\x00-\x1f\x7f\u0085\u2028\u2029]/.test(str)) return true;
    if (yamlReservedWords.has(str.toLowerCase())) return true;
    if (/^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$/.test(str)) return true;
    if (/^[+-]?0[xXoObB][0-9a-fA-F_]+$/.test(str)) return true;
    if (/^[+-]?[\d_]+(?:\.[\d_]+)?$/.test(str)) return true;
    if (/^[+-]?[\d_]+(?::[0-5]?\d)+(?:\.[\d_]+)?$/.test(str)) return true;
    if (/^\d{4}-\d{1,2}-\d{1,2}/.test(str)) return true;
    if (/^[-?:,\[\]{}#&*!|>'"%@`]/.test(str)) return true;
    if (str.includes(": ") || str.includes(" #") || str.endsWith(":")) return true;
    if (/[\[\]{}"\\]/.test(str)) return true;
    return isKey && (str.includes(":") || str.includes("#") || str.includes(",") || /\s/.test(str));
  }

  function formatYamlKey(key) {
    const text = String(key);
    return needsYamlQuotes(text, true) ? JSON.stringify(text) : text;
  }

  function formatYamlScalar(value) {
    if (value === null || value === undefined) return "null";
    if (typeof value === "boolean") return value ? "true" : "false";
    if (typeof value === "number") {
      if (!Number.isFinite(value)) return "null";
      return Object.is(value, -0) ? "0" : String(value);
    }
    if (typeof value === "string") {
      return needsYamlQuotes(value, false) ? JSON.stringify(value) : value;
    }
    return JSON.stringify(String(value));
  }

  function definedEntries(obj) {
    return Object.entries(obj).filter(([, v]) => v !== undefined);
  }

  function isYamlLeaf(value) {
    if (value === null || value === undefined || typeof value !== "object") return true;
    if (Array.isArray(value)) return value.length === 0;
    return definedEntries(value).length === 0;
  }

  function formatYamlLeaf(value) {
    if (Array.isArray(value)) return "[]";
    if (value && typeof value === "object") return "{}";
    return formatYamlScalar(value);
  }

  function emitYamlNode(value, indent) {
    const pad = " ".repeat(indent);
    if (isYamlLeaf(value)) {
      return `${pad}${formatYamlLeaf(value)}`;
    }
    if (Array.isArray(value)) {
      return value.map((item) => {
        if (isYamlLeaf(item)) {
          return `${pad}- ${formatYamlLeaf(item)}`;
        }
        if (Array.isArray(item)) {
          return `${pad}-\n${emitYamlNode(item, indent + 2)}`;
        }
        const entries = definedEntries(item);
        const [firstKey, firstVal] = entries[0];
        const firstFmtKey = formatYamlKey(firstKey);
        const lines = [];
        if (isYamlLeaf(firstVal)) {
          lines.push(`${pad}- ${firstFmtKey}: ${formatYamlLeaf(firstVal)}`);
        } else {
          lines.push(`${pad}- ${firstFmtKey}:\n${emitYamlNode(firstVal, indent + 4)}`);
        }
        for (let i = 1; i < entries.length; i++) {
          const [k, v] = entries[i];
          const fk = formatYamlKey(k);
          if (isYamlLeaf(v)) {
            lines.push(`${pad}  ${fk}: ${formatYamlLeaf(v)}`);
          } else {
            lines.push(`${pad}  ${fk}:\n${emitYamlNode(v, indent + 4)}`);
          }
        }
        return lines.join("\n");
      }).join("\n");
    }
    return definedEntries(value).map(([k, v]) => {
      const fk = formatYamlKey(k);
      if (isYamlLeaf(v)) {
        return `${pad}${fk}: ${formatYamlLeaf(v)}`;
      }
      return `${pad}${fk}:\n${emitYamlNode(v, indent + 2)}`;
    }).join("\n");
  }

  function toYAML(value) {
    return `${emitYamlNode(value, 0)}\n`;
  }

  function nextStepId(kind, existingSteps = []) {
    const base = { agent: "agent", check: "check", approval: "review", decision: "decision", tool: "tool", action: "action", workflow: "send", parallel: "parallel" }[kind] ?? "step";
    const used = new Set();
    if (existingSteps instanceof Set) {
      for (const item of existingSteps) used.add(String(item));
    } else if (Array.isArray(existingSteps)) {
      for (const item of existingSteps) {
        const id = typeof item === "string" ? item : item?.id;
        if (id) used.add(String(id));
      }
    }
    return freeId(base, used);
  }

  function freeId(base, used) {
    if (!used.has(base)) return base;
    let n = 2;
    while (used.has(`${base}-${n}`)) n++;
    return `${base}-${n}`;
  }

  // idFromText turns the name that a person gives to something into an ID, "" when the text has no
  // letter or digit that an ID can hold. It leaves room for the number of freeId.
  function idFromText(text) {
    return plainText(text).replace(/[^a-z0-9]+/g, "-").slice(0, 60).replace(/^-|-$/g, "");
  }

  // ---- Decisions in the flow editor ----------------------------------------------
  // A decision step of the editor holds its paths in order, the else path last, and each path its
  // steps and whether it finishes the task. A parallel step holds its branches, and each one its steps.

  // lanesOf lists what a step holds: the paths of a decision, or the branches of a parallel step.
  function lanesOf(step) {
    return step.paths ?? step.branches ?? [];
  }

  // placedSteps lists the steps in the order of the daemon, where the steps of a path or of a branch
  // follow the step that holds them. branches are the paths around a step, the outermost first.
  function placedSteps(steps, branches = []) {
    return (steps ?? []).flatMap((step) => [
      { step, branches },
      ...lanesOf(step).flatMap((path) => placedSteps(path.steps, [...branches, { step, path }])),
    ]);
  }

  // branchAround is the parallel branch that holds a placed step, or null. No branch holds another one.
  function branchAround({ branches }) {
    return branches.find(({ step }) => step.branches)?.path ?? null;
  }

  // holdsParallel reports whether some of the steps, or one that they hold, has branches.
  function holdsParallel(steps) {
    return placedSteps(steps).some(({ step }) => step.type === "parallel");
  }

  // passes reports whether some task that takes the path goes on below its decision.
  function passes(path) {
    return !path.finish && path.steps.every((step) => !step.paths || step.paths.some(passes));
  }

  // leaves reports whether accepts agrees with each branch that earlier leaves on the way to later.
  // A step in another path of the same decision never runs after it, and nobody outside a parallel
  // branch reads what is inside. Nobody reads the step that it is part of.
  function leaves(earlier, later, accepts) {
    return later.branches.every(({ step }) => step !== earlier.step) && earlier.branches.every(({ step, path }, depth) => {
      const at = later.branches[depth];
      return at?.path === path || (at?.step !== step && !step.branches && accepts(step, path));
    });
  }

  // alwaysBefore reports whether every task that runs later has run earlier, which placedSteps lists
  // before it.
  function alwaysBefore(earlier, later) {
    return leaves(earlier, later, (decision, path) => decision.paths.every((other) => other === path || !passes(other)));
  }

  // canBefore reports whether some task runs earlier and then later.
  function canBefore(earlier, later) {
    return leaves(earlier, later, (_, path) => passes(path));
  }

  // reviewsWork reports whether a person sees the changes of the task at an action that takes them
  // somewhere. The configuration and the editor write such a step with other names.
  function reviewsWork({ type, action, tool, approval, ask }) {
    return type === "action" && ["merge", "open_pull_request"].includes(action ?? tool) && (ask ?? approval ?? "always") === "always";
  }

  // pushAllowed reports whether the rails let a workflow send its branch to the remote, on every project.
  function pushAllowed(config, projects, workflow) {
    return (projects ?? []).every((project) => [config?.workflows?.[workflow], config?.projects?.[project], config]
      .map((level) => level?.rails?.git?.push).find(Boolean) === "allow");
  }

  // missingReviews finds where a task can end with changes that nobody reviewed. path is the one that
  // makes them, null for the steps outside every decision, and steps is the list that ends the task.
  // branch says that the path is a parallel branch, or inside one.
  function missingReviews(steps, edits) {
    const missing = [];
    const inBranches = new Set();
    // branch is what a path that finishes leaves pending when it only ends a branch.
    const walk = (list, path, before, branch = null) => {
      let pending = before;
      for (const step of list) {
        if (step.type === "approval" || reviewsWork(step)) {
          pending = new Set();
        } else if (step.paths) {
          const after = new Set();
          for (const inner of step.paths) {
            if (branch) inBranches.add(inner);
            const left = walk(inner.steps, inner, pending, branch);
            if (inner.finish && !branch) report(left, inner.steps);
            else for (const source of left) (inner.finish ? branch : after).add(source);
          }
          pending = after;
        } else {
          const own = edits(step) ? [path] : [];
          // A review inside a branch is only for the changes of that branch.
          for (const inner of step.branches ?? []) {
            inBranches.add(inner);
            const ended = new Set();
            own.push(...walk(inner.steps, inner, new Set(), ended), ...ended);
          }
          if (own.length) pending = new Set([...pending, ...own]);
        }
      }
      return pending;
    };
    const report = (sources, end) => {
      for (const path of sources) missing.push({ path, steps: end, branch: inBranches.has(path) });
    };
    report(walk(steps, null, new Set()), steps);
    return missing;
  }

  // endsReviewed reports whether every way through the workflow ends with an approval, which a
  // workflow that a coordinator launches needs.
  function endsReviewed(steps) {
    return missingReviews([{ type: "start" }, ...steps], ({ type }) => type !== "tool" && type !== "action").length === 0;
  }

  // Comparisons that fit what a field holds, the usual one first.
  const textTests = ["contains", "not_contains", "equals", "not_equals", "starts_with", "not_starts_with", "ends_with", "not_ends_with"];
  const ruleTests = {
    text: textTests, choice: ["equals"], "yes-no": ["equals"],
    number: ["greater_than", "less_than", "equals"], decimal: ["greater_than", "less_than", "equals"],
  };
  // How many decisions can hold each other, how many paths one can have besides the last, and how
  // many rules a path can have.
  const maxDecisionDepth = 2;
  const maxPaths = 10;
  const maxPathRules = 10;
  const minBranches = 2;
  const maxBranches = 8;

  // pathNames gives each path of the editor its name in the configuration. A path that has one keeps
  // it, because tasks that run and other settings know it by that name.
  function pathNames(paths, base = "path") {
    const used = new Set([elsePath, "wait", ...paths.map((path) => path.name).filter(Boolean)]);
    return paths.map((path, index) => {
      if (path.name) return path.name;
      const name = freeId(idFromText(path.title) || `${base}-${index + 1}`, used);
      used.add(name);
      return name;
    });
  }

  // catalogProjects lists the projects of a catalog, which gives them as a list or by ID.
  function catalogProjects(catalog) {
    const projects = catalog?.projects ?? {};
    return (Array.isArray(projects) ? projects : Object.keys(projects)).map((id) => String(id).trim()).filter(Boolean);
  }

  function catalogProfileCandidates(catalog) {
    const candidates = [];
    const seen = new Set();
    const profiles = catalog?.profiles && typeof catalog.profiles === "object" && !Array.isArray(catalog.profiles)
      ? catalog.profiles
      : null;
    if (catalog?.team && typeof catalog.team === "object" && !Array.isArray(catalog.team)) {
      for (const [memberName, member] of Object.entries(catalog.team)) {
        const profileId = typeof member?.profile === "string" && member.profile.trim()
          ? member.profile.trim()
          : memberName;
        if (!profileId || seen.has(profileId)) continue;
        if (profiles && !Object.prototype.hasOwnProperty.call(profiles, profileId)) continue;
        seen.add(profileId);
        candidates.push({
          profile: profileId,
          access: profiles?.[profileId]?.access || "read_only",
          tools: Boolean(profiles?.[profileId]?.tools?.length),
        });
      }
    }
    if (profiles) {
      for (const [profileId, prof] of Object.entries(profiles)) {
        if (!profileId || seen.has(profileId)) continue;
        seen.add(profileId);
        candidates.push({
          profile: profileId,
          access: prof?.access || "read_only",
          tools: Boolean(prof?.tools?.length),
        });
      }
    }
    return candidates;
  }

  function uniqueWorkflowName(baseName, catalog) {
    const existing = catalog?.workflows && typeof catalog.workflows === "object" && !Array.isArray(catalog.workflows)
      ? catalog.workflows
      : {};
    if (!Object.prototype.hasOwnProperty.call(existing, baseName)) return baseName;
    let n = 2;
    while (Object.prototype.hasOwnProperty.call(existing, `${baseName}-${n}`)) n++;
    return `${baseName}-${n}`;
  }

  // mailTemplate is a flow outside code: an agent reads a text, a decision looks at its answer, and
  // nothing changes a file. Its names are texts of the window, because they are what a person reads
  // and edits, and say gives them in its language.
  function mailTemplate(catalog, say) {
    const id = (key) => idFromText(say(key));
    const reader = (key, fields) => ({ id: id(key), type: "agent", profile: catalogReader(catalog), prompt: say(`${key}_prompt`), ...(fields && { output: { fields } }) });
    const kinds = ["automatic", "complaint", "question"].map((key) => ({ key, label: say(`flowtpl.mail.${key}`) }));
    const field = id("flowtpl.kind");
    // A kind that the agent is not sure of stays empty, and then the task asks the person.
    const read = reader("flowtpl.mail.read", [
      { name: field, type: "string", max_bytes: 100, enum: kinds.map(({ label }) => label) },
      { name: id("flowtpl.summary"), type: "string", required: true, max_bytes: 4000 },
    ]);
    const route = {
      id: id("flowtpl.mail.route"),
      type: "decision",
      paths: kinds.map(({ key, label }) => ({
        name: idFromText(label),
        label,
        rules: [{ field: `${read.id}.${field}`, is: "equals", value: label }],
        ...(key === "automatic" ? { then: "finish" } : { steps: [reader(`flowtpl.mail.${key}_answer`)] }),
      })),
    };
    return {
      name: uniqueWorkflowName(id("flowtpl.mail.name"), catalog),
      projects: catalogProjects(catalog),
      inputs: { [id("flowtpl.mail.input")]: { type: "string", required: true, max_bytes: 64000 } },
      steps: [read, route, { id: id("flowtpl.review"), type: "approval", of: [read.id] }],
    };
  }

  // reworkTemplate has one agent do the work and another review it. What the review refuses goes back.
  function reworkTemplate(catalog, { maker, reader, check }, say) {
    const id = (key) => idFromText(say(`flowtpl.rework.${key}`));
    const make = id("make"), review = id("review");
    return {
      name: uniqueWorkflowName(id("name"), catalog),
      projects: catalogProjects(catalog),
      inputs: { [id("input")]: { type: "string", required: true, max_bytes: 8000 } },
      steps: [
        { id: make, type: "agent", profile: maker, prompt: say("flowtpl.rework.make_prompt"), ...(check && { check: true, max_fix_attempts: 2 }) },
        {
          id: review, type: "agent", profile: reader, prompt: say("flowtpl.rework.review_prompt"),
          output: {
            fields: [
              { name: "verdict", type: "string", required: true, max_bytes: 10, enum: ["approve", "changes"] },
              { name: "findings", type: "string", max_bytes: 4000 },
            ],
          },
          rework: { step: make, when: { field: "verdict", equals: "changes" }, max_rounds: 2 },
        },
        { id: id("approval"), type: "approval", of: [make, review], revise: make },
      ],
    };
  }

  // plays reports whether a member with the role has the profile.
  function plays(catalog, role, profile) {
    return Object.entries(catalog?.team ?? {}).some(([name, member]) => standardRole(member?.role) === role && (member.profile || name) === profile);
  }

  // catalogReader proposes who only has to read: a member that cannot change files, if there is one,
  // and before the one that also has tools, such as a coordinator that starts tasks.
  function catalogReader(catalog) {
    const candidates = catalogProfileCandidates(catalog);
    const readers = candidates.filter((c) => c.access === "read_only");
    return (readers.find((c) => !c.tools && !plays(catalog, "coordinator", c.profile)) ?? readers.find((c) => !c.tools) ?? readers[0] ?? candidates[0])?.profile ?? "";
  }

  // describedBy gives a ready workflow the words that the window uses for it. Without them, as when no
  // language is given, it has no description.
  function describedBy(key, workflow, say) {
    const description = say(key);
    return description === key ? workflow : { description, ...workflow };
  }

  const TEMPLATE_WORDS = {
    rework: "workflows.template.rework_desc", "review-pr": "workflows.template.pull_desc", "split-task": "workflows.template.split_desc",
    "review-angles": "workflows.template.angles_desc", mail: "workflows.template.mail_desc",
  };

  function workflowTemplate(kind, catalog, say = (key) => key) {
    const workflow = templateOf(kind, catalog, say);
    const words = TEMPLATE_WORDS[kind];
    return words ? describedBy(words, workflow, say) : workflow;
  }

  function templateOf(kind, catalog, say) {
    const rawKind = typeof kind === "string" ? kind.trim() : "";
    const projects = catalogProjects(catalog);
    const candidates = catalogProfileCandidates(catalog);
    // A step that changes files needs someone who can; the first by name may only read.
    const runners = candidates.filter((c) => c.access === "edit_and_run");
    const editorProfile = (runners.find((c) => plays(catalog, "implementer", c.profile)) ?? runners[0] ?? candidates.find((c) => c.access === "edit")
      ?? candidates[0])?.profile ?? "";
    const readOnlyProfile = catalogReader(catalog);
    // A check needs a test command. A catalog that only names its projects does not say whether they have one.
    const { projects: known = {} } = catalog ?? {};
    const check = Array.isArray(known) || Object.values(known).some((project) => project.check?.argv?.length) ? [{ id: "test", type: "check" }] : [];
    const checked = check.map(({ id }) => id);

    switch (rawKind) {
      case "rework":
        // Who launches a workflow has no step in it, so without anyone else to review, whoever did the work does.
        return reworkTemplate(catalog, { maker: editorProfile, reader: plays(catalog, "coordinator", readOnlyProfile) ? editorProfile : readOnlyProfile, check: check.length > 0 }, say);
      // The sample team has this one ready. It is not in the window's list of templates.
      case "write-tests":
        return {
          name: uniqueWorkflowName("write-tests", catalog),
          projects,
          inputs: {
            target: { type: "string", required: true, max_bytes: 4000 },
          },
          steps: [
            {
              id: "write",
              type: "agent",
              profile: editorProfile,
              prompt: "Add tests for the named target. Do not change production code.",
            },
            ...check,
            { id: "review", type: "approval", of: ["write", ...checked] },
          ],
        };
      case "review-pr":
        return { name: uniqueWorkflowName("review-pr", catalog), ...pullRequestWorkflow(projects, { profile: readOnlyProfile }) };
      case "split-task": {
        // The person chooses another workflow when there is no implement, or it cannot get the work.
        const name = uniqueWorkflowName("split-task", catalog);
        const { steps: [split] } = splitWorkflow(projects, { profile: readOnlyProfile });
        const fits = catalog?.workflows?.implement && !sendRefusal(catalog, { name, target: "implement", others: [split], projects });
        return { name, ...splitWorkflow(projects, { profile: readOnlyProfile }, fits ? "implement" : "") };
      }
      case "review-angles":
        return { name: uniqueWorkflowName(idFromText(say("flowtpl.angles.name")), catalog), ...anglesWorkflow(projects, { profile: readOnlyProfile }, say) };
      case "mail":
        return mailTemplate(catalog, say);
      case "blank":
        return {
          name: "",
          projects,
          inputs: {},
          steps: [],
        };
      default:
        throw new Error(`unknown workflow template "${rawKind}"`);
    }
  }

  function cleanEnumList(items) {
    const list = Array.isArray(items)
      ? items
      : typeof items === "string"
        ? items.split(",")
        : [];
    const out = [];
    const seen = new Set();
    for (const raw of list) {
      const value = raw === null || raw === undefined ? "" : String(raw).trim();
      if (!value || seen.has(value)) continue;
      seen.add(value);
      out.push(value);
    }
    return out;
  }

  // decimalText reads a number that a person writes with a comma or a point, as in 1000,50, and
  // returns it as the daemon takes it, or null. It never guesses: in 1.000 or 1,000 nobody can
  // tell a thousand from a one, so it takes neither.
  function decimalText(raw) {
    const text = String(raw ?? "").trim();
    if (text.length > 32 || !/^-?\d+([.,]\d+)?$/.test(text) || /^-?[1-9]\d{0,2}[.,]\d{3}$/.test(text)) return null;
    return text.replace(",", ".").replace(/^(-?)0+(?=\d)/, "$1");
  }

  function inputKindFromSchema(schema) {
    const type = schema?.type || "string";
    const hasEnum = Array.isArray(schema?.enum) && schema.enum.length > 0;
    if (type === "boolean") return "yes-no";
    if (type === "integer") return hasEnum ? "choice" : "number";
    if (type === "decimal") return "decimal";
    if (type === "list") return "list";
    if (hasEnum) return "choice";
    return "text";
  }

  function parseOptionalInt(raw) {
    if (raw === undefined || raw === null || raw === "") return undefined;
    if (typeof raw === "number") return raw;
    const text = String(raw).trim();
    if (text === "") return undefined;
    return /^-?\d+$/.test(text) ? Number(text) : text;
  }

  const inputKnownKeys = new Set([
    "name", "originalName", "kind", "type", "required",
    "max_bytes", "maxBytes", "enum", "choices", "integerEnum", "max_items", "fields",
  ]);

  function normalizeFieldDefinition(item, prevField, defaultMaxBytes = 4000) {
    const extra = {};
    if (prevField && typeof prevField === "object" && !Array.isArray(prevField)) {
      for (const [k, v] of Object.entries(prevField)) {
        if (!inputKnownKeys.has(k)) extra[k] = deepClone(v);
      }
    }
    if (item && typeof item === "object" && !Array.isArray(item)) {
      for (const [k, v] of Object.entries(item)) {
        if (!inputKnownKeys.has(k)) extra[k] = deepClone(v);
      }
    }

    const rawKind = String(item?.kind ?? item?.type ?? prevField?.type ?? "string").trim();
    const rawEnum = item?.enum !== undefined
      ? cleanEnumList(item.enum)
      : item?.choices !== undefined
        ? cleanEnumList(item.choices)
        : undefined;
    const prevEnum = Array.isArray(prevField?.enum) ? cleanEnumList(prevField.enum) : undefined;

    let manifestType;
    let enumList;
    if (rawKind === "text") {
      manifestType = "string";
      enumList = undefined;
    } else if (rawKind === "choice" || rawKind === "enum") {
      const keepInt = Boolean(item?.integerEnum) || (prevField?.type === "integer" && item?.integerEnum !== false && item?.type !== "string");
      manifestType = keepInt ? "integer" : "string";
      enumList = rawEnum ?? prevEnum ?? [];
    } else if (rawKind === "yes-no" || rawKind === "boolean") {
      manifestType = "boolean";
      enumList = undefined;
    } else if (rawKind === "number") {
      manifestType = "integer";
      enumList = undefined;
    } else if (rawKind === "decimal") {
      manifestType = "decimal";
      enumList = undefined;
    } else if (rawKind === "integer") {
      manifestType = "integer";
      const candidate = rawEnum !== undefined ? rawEnum : prevEnum;
      enumList = candidate && candidate.length > 0 ? candidate : undefined;
    } else if (rawKind === "string") {
      manifestType = "string";
      const candidate = rawEnum !== undefined ? rawEnum : prevEnum;
      enumList = candidate && candidate.length > 0 ? candidate : undefined;
    } else {
      manifestType = rawKind;
      enumList = rawEnum;
    }

    if (!extra.description) delete extra.description;
    const required = item?.required !== undefined ? Boolean(item.required) : Boolean(prevField?.required);
    if (manifestType === "list") {
      return {
        type: "list", ...(required && { required }), max_items: parseOptionalInt(item?.max_items ?? prevField?.max_items),
        fields: normalizeOutputFields(item?.fields ?? prevField?.fields ?? [], prevField?.fields), ...extra,
      };
    }
    const rawMax = item?.max_bytes !== undefined
      ? item.max_bytes
      : item?.maxBytes !== undefined
        ? item.maxBytes
        : undefined;
    const parsedMax = parseOptionalInt(rawMax);

    const out = { type: manifestType };
    if (required) out.required = true;
    if (manifestType === "string") {
      if (parsedMax !== undefined) {
        out.max_bytes = parsedMax;
      } else if (typeof prevField?.max_bytes === "number" && prevField.max_bytes > 0) {
        const minBytes = (enumList ?? []).reduce((m, v) => Math.max(m, utf8ByteLength(v)), 0);
        out.max_bytes = Math.max(prevField.max_bytes, minBytes);
      } else {
        const minBytes = (enumList ?? []).reduce((m, v) => Math.max(m, utf8ByteLength(v)), 0);
        out.max_bytes = Math.max(defaultMaxBytes, minBytes);
      }
    }
    if (enumList !== undefined && manifestType !== "boolean") {
      out.enum = enumList;
    }
    for (const [k, v] of Object.entries(extra)) {
      out[k] = v;
    }
    return out;
  }

  function normalizeWorkflowInputs(rawInputs, prevInputsMap) {
    const prev = prevInputsMap && typeof prevInputsMap === "object" && !Array.isArray(prevInputsMap)
      ? prevInputsMap
      : {};
    const entries = [];
    if (Array.isArray(rawInputs)) {
      for (const item of rawInputs) {
        if (!item || typeof item !== "object") continue;
        const name = typeof item.name === "string" ? item.name.trim() : "";
        if (!name) throw new Error("input name is required");
        entries.push([name, item]);
      }
    } else if (rawInputs && typeof rawInputs === "object") {
      for (const [rawName, item] of Object.entries(rawInputs)) {
        const name = rawName.trim();
        if (!name) throw new Error("input name is required");
        entries.push([name, item ?? {}]);
      }
    }
    const out = {};
    for (const [name, item] of entries) {
      if (Object.prototype.hasOwnProperty.call(out, name)) {
        throw new Error(`duplicate input "${name}"`);
      }
      const lookupKey = typeof item.originalName === "string" && item.originalName.trim()
        ? item.originalName.trim()
        : name;
      const prevField = Object.prototype.hasOwnProperty.call(prev, lookupKey) ? prev[lookupKey] : undefined;
      out[name] = normalizeFieldDefinition(item, prevField, 4000);
    }
    return out;
  }

  // normalizeOutputFields writes the answers of a step, or those of each item of a list.
  function normalizeOutputFields(rawFields, prevFields) {
    const prevFieldsByName = new Map();
    for (const pf of prevFields ?? []) {
      if (pf && typeof pf.name === "string" && pf.name) {
        prevFieldsByName.set(pf.name, pf);
      }
    }

    const fields = [];
    const seen = new Set();
    for (const item of rawFields) {
      if (!item || typeof item !== "object") continue;
      const name = typeof item.name === "string" ? item.name.trim() : "";
      if (!name) throw new Error("output field name is required");
      if (seen.has(name)) throw new Error(`duplicate output field "${name}"`);
      seen.add(name);
      const lookup = typeof item.originalName === "string" && item.originalName.trim()
        ? item.originalName.trim()
        : name;
      const normalized = normalizeFieldDefinition(item, prevFieldsByName.get(lookup), 2000);
      fields.push({ name, ...normalized });
    }
    return fields;
  }

  function normalizeStepOutput(rawOutput, prevOutput) {
    if (rawOutput === null || rawOutput === false) return undefined;
    const rawFields = Array.isArray(rawOutput) ? rawOutput : rawOutput?.fields;
    if (!Array.isArray(rawFields)) return undefined;
    const fields = normalizeOutputFields(rawFields, prevOutput?.fields);
    if (fields.length === 0) return undefined;

    const out = { fields };
    const rawMax = !Array.isArray(rawOutput)
      ? (rawOutput.max_bytes !== undefined ? rawOutput.max_bytes : rawOutput.maxBytes)
      : undefined;
    if (rawMax !== undefined) {
      const parsed = parseOptionalInt(rawMax);
      if (parsed !== undefined) out.max_bytes = parsed;
    } else if (typeof prevOutput?.max_bytes === "number" && prevOutput.max_bytes > 0) {
      out.max_bytes = prevOutput.max_bytes;
    }
    if (prevOutput && typeof prevOutput === "object" && !Array.isArray(prevOutput)) {
      for (const [k, v] of Object.entries(prevOutput)) {
        if (k !== "fields" && k !== "max_bytes") out[k] = deepClone(v);
      }
    }
    if (!Array.isArray(rawOutput) && rawOutput && typeof rawOutput === "object") {
      for (const [k, v] of Object.entries(rawOutput)) {
        if (k !== "fields" && k !== "max_bytes" && k !== "maxBytes") out[k] = deepClone(v);
      }
    }
    return out;
  }

  const stepKnownKeys = new Set([
    "id", "originalId", "type", "profile", "role", "member", "prompt", "from", "of", "paths", "else", "unknown",
    "output", "max_fix_attempts", "maxFixAttempts",
    "max_revisions", "maxRevisions", "fresh_session", "freshSession", "tool", "action", "approval", "ask_when", "with", "on_failure",
    "workflow", "project", "for_each", "wait", "branches",
  ]);

  // manifestSteps lists the steps of a workflow in the configuration with those inside its decisions and branches.
  function manifestSteps(steps) {
    return (Array.isArray(steps) ? steps : []).flatMap((step) => [
      step, ...[...(step?.paths ?? []), step?.else, ...(step?.branches ?? [])].flatMap((path) => manifestSteps(path?.steps)),
    ]);
  }

  function normalizeWorkflowSteps(rawSteps, prevSteps, teamMap) {
    if (!Array.isArray(rawSteps)) return [];
    const prevById = new Map();
    for (const ps of manifestSteps(prevSteps)) {
      if (ps && typeof ps.id === "string" && ps.id) {
        prevById.set(ps.id, ps);
      }
    }
    const usedIds = new Set();
    for (const item of manifestSteps(rawSteps)) {
      if (item && typeof item.id === "string" && item.id.trim()) {
        usedIds.add(item.id.trim());
      }
    }

    // normalizePath writes a path without the words that say the default.
    const normalizePath = ({ name, label, match, rules, steps, then }) => ({
      ...(name && { name }),
      ...(label && { label }),
      ...(match === "any" && { match }),
      ...(rules && { rules: rules.map(({ field, is, value }) => ({ field, is, value })) }),
      ...(steps?.length > 0 && { steps: steps.map(normalizeStep) }),
      ...(then === "finish" && { then }),
    });

    const normalizeStep = (raw) => {
      const item = raw && typeof raw === "object" ? raw : {};
      const type = typeof item.type === "string" && item.type.trim() ? item.type.trim() : "agent";
      let id = typeof item.id === "string" ? item.id.trim() : "";
      if (!id) {
        id = nextStepId(type, usedIds);
        usedIds.add(id);
      }
      // originalId is the step that this one was, or was copied from: "" for a new one.
      const prev = prevById.get(item.originalId ?? id);
      const extra = {};
      // Where the step sends the work back to: null for nowhere, and undefined for no change.
      const sent = ["rework", "revise"].filter((k) => item[k] !== undefined);
      if (prev && typeof prev === "object") {
        for (const [k, v] of Object.entries(prev)) {
          if (!stepKnownKeys.has(k)) extra[k] = deepClone(v);
        }
      }
      for (const [k, v] of Object.entries(item)) {
        if (!stepKnownKeys.has(k) && v !== undefined) extra[k] = deepClone(v);
      }
      for (const k of sent) if (item[k] === null) delete extra[k];
      if (extra.asks === false) delete extra.asks;

      const step = { id, type };

      if (type === "agent") {
        const chosen = item.role !== undefined || String(item.profile ?? item.member ?? "").trim() !== "";
        const role = chosen ? String(item.role ?? "").trim() : String(prev?.role ?? "");
        let profile = "";
        if (item.profile !== undefined) {
          profile = String(item.profile ?? "").trim();
        } else if (typeof item.member === "string" && item.member.trim()) {
          const memberName = item.member.trim();
          profile = teamMap?.[memberName]?.profile || memberName;
        } else if (typeof prev?.profile === "string") {
          profile = prev.profile;
        }
        // A step has a role or a profile, never both. cross_provider only
        // makes sense with a role, so the daemon refuses it on a profile.
        if (role) {
          step.role = role;
        } else {
          step.profile = profile;
          if (extra.cross_provider === true) delete extra.cross_provider;
        }

        const prompt = item.prompt !== undefined ? item.prompt : prev?.prompt;
        if (prompt !== undefined && prompt !== null && String(prompt) !== "") {
          step.prompt = String(prompt);
        }

        const fromVal = item.from !== undefined ? item.from : prev?.from;
        if (fromVal !== undefined) {
          const fromList = cleanStringList(fromVal);
          if (fromList.length > 0) step.from = fromList;
        }

        const outVal = item.output !== undefined
          ? normalizeStepOutput(item.output, prev?.output)
          : (prev?.output ? deepClone(prev.output) : undefined);
        if (outVal !== undefined) {
          step.output = outVal;
        }

        const rawFix = item.max_fix_attempts !== undefined
          ? item.max_fix_attempts
          : item.maxFixAttempts !== undefined
            ? item.maxFixAttempts
            : prev?.max_fix_attempts;
        const parsedFix = parseOptionalInt(rawFix);
        if (parsedFix !== undefined) {
          step.max_fix_attempts = parsedFix;
        }

        const rawFresh = item.fresh_session !== undefined
          ? item.fresh_session
          : item.freshSession !== undefined
            ? item.freshSession
            : prev?.fresh_session;
        if (rawFresh === true) {
          step.fresh_session = true;
        }
      } else if (type === "approval") {
        const ofVal = item.of !== undefined ? item.of : prev?.of;
        const ofList = cleanStringList(ofVal);
        if (ofList.length > 0) {
          step.of = ofList;
        }
        const rawRev = item.max_revisions !== undefined
          ? item.max_revisions
          : item.maxRevisions !== undefined
            ? item.maxRevisions
            : prev?.max_revisions;
        const parsedRev = parseOptionalInt(rawRev);
        if (parsedRev !== undefined) {
          step.max_revisions = parsedRev;
        }
      } else if (type === "tool") {
        step.tool = item.tool;
        if (Object.keys(item.with ?? {}).length > 0) step.with = deepClone(item.with);
        if (item.on_failure === "continue") step.on_failure = item.on_failure;
      } else if (type === "action") {
        step.action = item.action;
        if (Object.keys(item.with ?? {}).length > 0) step.with = deepClone(item.with);
        // What says the default stays when someone wrote it.
        const approval = item.approval ?? prev?.approval ?? "always";
        if (approval !== "always" || prev?.approval) step.approval = approval;
        const when = item.ask_when ?? prev?.ask_when;
        if (approval === "by_rule" && when) step.ask_when = { ...(when.match && when.match !== "all" && { match: when.match }), rules: deepClone(when.rules ?? []) };
        if (item.on_failure === "continue") step.on_failure = item.on_failure;
      } else if (type === "workflow") {
        // What says the default stays when someone wrote it.
        step.workflow = item.workflow;
        if (item.project) step.project = item.project;
        if (item.for_each) step.for_each = item.for_each;
        if (Object.keys(item.with ?? {}).length > 0) step.with = deepClone(item.with);
        if (item.wait === false || prev?.wait === true) step.wait = item.wait !== false;
        if (item.wait !== false && (item.on_failure === "continue" || prev?.on_failure === "stop")) step.on_failure = item.on_failure ?? "stop";
      } else if (type === "decision") {
        const { paths = [], else: last, unknown } = item.paths ? item : prev ?? {};
        if (unknown && unknown !== "wait") step.unknown = unknown;
        step.paths = paths.map(normalizePath);
        const otherwise = normalizePath(last ?? {});
        if (Object.keys(otherwise).length > 0) step.else = otherwise;
      } else if (type === "parallel") {
        step.branches = (item.branches ?? prev?.branches ?? []).map(({ name, label, steps }) => ({ name, ...(label && { label }), steps: (steps ?? []).map(normalizeStep) }));
        if (item.on_failure === "continue" || prev?.on_failure === "stop") step.on_failure = item.on_failure ?? "stop";
      }

      for (const [k, v] of Object.entries(extra)) {
        step[k] = v;
      }
      return step;
    };
    const out = rawSteps.map(normalizeStep);
    // The step that judges for an approval may have been removed, or moved after it or out of its branch.
    const seen = new Map();
    for (const place of placedSteps(out)) {
      const { step } = place;
      if (step.judge && seen.get(step.judge) !== branchAround(place)) delete step.judge;
      seen.set(step.id, branchAround(place));
    }
    return out;
  }

  function applyWorkflowEdit(config, edit) {
    const { origName, name } = editedName(config, edit, "a workflow", "workflow");

    const existingWorkflows = config.workflows && typeof config.workflows === "object" && !Array.isArray(config.workflows)
      ? config.workflows
      : {};
    const hasExisting = Object.prototype.hasOwnProperty.call(existingWorkflows, name);
    const isEditMode = Boolean(origName) || edit.isNew === false || edit.mode === "edit";
    const isAddMode = edit.isNew === true || edit.mode === "add";
    if (isEditMode && !hasExisting) {
      throw new Error("renaming a workflow is not allowed");
    }
    if (isAddMode && hasExisting) {
      throw new Error(`workflow "${name}" already exists`);
    }

    const next = deepClone(config);
    if (!next.workflows || typeof next.workflows !== "object" || Array.isArray(next.workflows)) {
      next.workflows = {};
    }

    const prevWf = hasExisting && next.workflows[name] && typeof next.workflows[name] === "object" && !Array.isArray(next.workflows[name])
      ? next.workflows[name]
      : {};

    const extraWf = {};
    for (const [k, v] of Object.entries(prevWf)) {
      if (!["description", "projects", "inputs", "starts_from", "steps", "fresh_session"].includes(k)) {
        extraWf[k] = v;
      }
    }

    const wf = {};
    const description = edit.description ?? prevWf.description;
    if (description) wf.description = description;
    const freshWf = edit.fresh_session !== undefined ? edit.fresh_session : prevWf.fresh_session;
    if (freshWf === true) {
      wf.fresh_session = true;
    }

    wf.projects = edit.projects !== undefined
      ? cleanStringList(edit.projects)
      : (Array.isArray(prevWf.projects) ? cleanStringList(prevWf.projects) : []);

    const nextInputs = edit.inputs !== undefined
      ? normalizeWorkflowInputs(edit.inputs, prevWf.inputs)
      : (prevWf.inputs && typeof prevWf.inputs === "object" ? prevWf.inputs : {});
    if (Object.keys(nextInputs).length > 0) {
      wf.inputs = nextInputs;
    }

    const startsFrom = edit.starts_from ?? prevWf.starts_from;
    if (startsFrom) wf.starts_from = startsFrom;

    wf.steps = edit.steps !== undefined
      ? normalizeWorkflowSteps(edit.steps, prevWf.steps, next.team)
      : (Array.isArray(prevWf.steps) ? prevWf.steps : []);

    for (const [k, v] of Object.entries(extraWf)) {
      wf[k] = v;
    }
    // A person allowed it in the editor, for the pull requests of this workflow.
    if (edit.push === true) wf.rails = { ...wf.rails, git: { ...wf.rails?.git, push: "allow" } };

    next.workflows[name] = wf;
    if (Array.isArray(edit.inputs)) followRenamedInputs(next, name, edit.inputs.filter((item) => item.originalName && item.originalName !== item.name));
    return next;
  }

  // followRenamedInputs keeps the workflows that send work to one whose inputs have new names. What
  // went by itself, because the names were the same, is now said.
  function followRenamedInputs(config, target, renamed) {
    if (!renamed.length) return;
    for (const workflow of Object.values(config.workflows)) {
      for (const step of manifestSteps(workflow.steps)) {
        if (step.type !== "workflow" || step.workflow !== target) continue;
        const given = { ...step.with };
        for (const { originalName } of renamed) delete given[originalName];
        for (const { originalName, name } of renamed) {
          const value = step.with?.[originalName] ?? (workflow.inputs?.[originalName] ? { from: `${inputField}${originalName}` } : undefined);
          if (value) given[name] = value;
        }
        if (Object.keys(given).length > 0) step.with = given;
      }
    }
  }

  // configReason is why the daemon refuses a configuration, without the code and the place that its field
  // already says. Of several reasons it is the first, the one of the path.
  function configReason({ path, message = "" } = {}) {
    return path && /^\s*[A-Z_]+ at \S+: (.*)$/m.exec(message)?.[1] || message;
  }

  function workflowFieldForPath(path, workflowName) {
    if (!path || typeof path !== "string" || !workflowName) return null;
    if (path === "workflows") return { section: "name" };
    const prefix = `workflows.${workflowName}`;
    if (path === prefix) return { section: "name" };
    if (path === `${prefix}.description`) return { section: "description" };
    if (!path.startsWith(`${prefix}.`)) return null;
    const rest = path.slice(prefix.length + 1);
    if (rest === "projects" || rest.startsWith("projects[")) {
      return { section: "projects" };
    }
    if (rest === "inputs" || rest === "starts_from") {
      return { section: "inputs" };
    }
    if (rest.startsWith("inputs.")) {
      const afterInputs = rest.slice("inputs.".length);
      const dot = afterInputs.indexOf(".");
      const inputName = dot < 0 ? afterInputs : afterInputs.slice(0, dot);
      const sub = dot < 0 ? "name" : afterInputs.slice(dot + 1);
      if (sub === "max_bytes") {
        return { section: "input", inputName, field: "max_bytes", advanced: true };
      }
      if (sub === "enum" || sub.startsWith("enum[")) {
        return { section: "input", inputName, field: "enum" };
      }
      if (sub === "description") {
        return { section: "input", inputName, field: "description", advanced: true };
      }
      if (sub === "type") {
        return { section: "input", inputName, field: "type" };
      }
      return { section: "input", inputName, field: "name" };
    }
    if (rest === "steps") {
      return { section: "steps" };
    }
    const stepMatch = /^steps\[(\d+)]((?:\.(?:(?:paths|branches)\[\d+]|else)\.steps\[\d+])*)(?:\.(.*))?$/.exec(rest);
    if (stepMatch) {
      const stepIndex = Number(stepMatch[1]);
      const sub = stepMatch[3] || "";
      // A step inside decisions and branches comes after the path and the position that hold it at each level.
      const inside = [...stepMatch[2].matchAll(/\.(?:(?:paths|branches)\[(\d+)]|else)\.steps\[(\d+)]/g)]
        .map(([, path, step]) => [path === undefined ? elsePath : Number(path), Number(step)]);
      if (inside.length > 0) {
        return { ...workflowFieldForPath(`${prefix}.steps[${stepIndex}]${sub && `.${sub}`}`, workflowName), inside };
      }
      const pathMatch = /^(?:(?:paths|branches)\[(\d+)]|else)/.exec(sub);
      if (pathMatch) {
        return { section: "step", stepIndex, field: "path", pathIndex: pathMatch[1] === undefined ? elsePath : Number(pathMatch[1]), advanced: false };
      }
      if (!sub || sub === "id" || sub === "type") {
        return { section: "step", stepIndex, field: "card", advanced: false };
      }
      if (sub === "profile") {
        return { section: "step", stepIndex, field: "profile", advanced: false };
      }
      const [part, input] = sub.split(/\.(.*)/s);
      if (["tool", "action", "approval", "with", "on_failure"].includes(part) || part.startsWith("ask_when")) {
        return { section: "step", stepIndex, field: "tool", advanced: false, ...(part === "with" && input && { input }) };
      }
      const send = { workflow: "target", for_each: "list", project: "project", wait: "wait" }[sub];
      if (send) return { section: "step", stepIndex, field: send, advanced: ["project", "wait"].includes(send) };
      if (sub === "prompt") {
        return { section: "step", stepIndex, field: "prompt", advanced: false };
      }
      if (sub === "of" || sub.startsWith("of[")) {
        return { section: "step", stepIndex, field: "of", advanced: false };
      }
      if (sub === "from" || sub.startsWith("from[")) {
        return { section: "step", stepIndex, field: "from", advanced: true };
      }
      if (sub === "output" || sub.startsWith("output.")) {
        return { section: "step", stepIndex, field: "output", advanced: true };
      }
      if (sub === "rework" || sub.startsWith("rework.") || sub === "revise") {
        return { section: "step", stepIndex, field: "loop", advanced: false };
      }
      if (sub === "max_fix_attempts") {
        return { section: "step", stepIndex, field: "max_fix_attempts", advanced: true };
      }
      if (sub === "asks") {
        return { section: "step", stepIndex, field: "asks", advanced: true };
      }
      if (sub === "fresh_session") {
        return { section: "step", stepIndex, field: "fresh_session", advanced: true };
      }
      if (sub === "max_revisions") {
        return { section: "step", stepIndex, field: "max_revisions", advanced: true };
      }
      return { section: "step", stepIndex, field: "card", advanced: false };
    }
    return null;
  }

  function isValidManifestId(value) {
    return typeof value === "string" && manifestIdRegex.test(value);
  }

  // ---- First run ---------------------------------------------------------------

  const AGENT_PROVIDERS = ["codex", "claude", "antigravity"];
  const SIMULATED_PROVIDER = "fake";

  // The command of each maker that installs its CLI on macOS and Linux.
  const INSTALL_COMMANDS = {
    claude: "curl -fsSL https://claude.ai/install.sh | bash",
    codex: "curl -fsSL https://chatgpt.com/codex/install.sh | sh",
    antigravity: "curl -fsSL https://antigravity.google/cli/install.sh | bash",
  };

  // providerChoices reads GET /providers into one row per agent CLI, in a fixed
  // order. "unchecked" is an installed CLI whose sign-in could not be checked. command
  // is what the person runs to get a CLI that is not ready.
  function providerChoices(report) {
    return AGENT_PROVIDERS.map((id) => {
      const row = (report?.providers ?? []).find((provider) => provider.id === id);
      let state = "missing";
      if (row?.installed) {
        state = { signed_in: "ready", signed_out: "signed_out" }[row.auth] ?? "unchecked";
      }
      const command = { missing: INSTALL_COMMANDS[id], signed_out: row?.login_command }[state] ?? "";
      return { id, state, command };
    });
  }

  // usableProviders prefers confirmed sign-ins and then installed CLIs whose sign-in is unknown.
  function usableProviders(choices) {
    return ["ready", "unchecked"].flatMap((state) => choices.filter((choice) => choice.state === state).map(({ id }) => id));
  }

  // coordinatorProviders are the CLIs that can launch tasks while read-only.
  // Antigravity runs no commands without write access, so it cannot.
  function coordinatorProviders(choices) {
    return usableProviders(choices).filter((id) => id !== "antigravity");
  }

  // The roles of the first-run team, with how many members each one can have. The
  // sample keeps a coordinator to take goals, and a change needs an implementer.
  const STARTER_ROLES = {
    coordinator: { name: "Coordinator", min: 1, max: 1, description: "Splits big goals into tasks and follows them." },
    implementer: { name: "Implementer", min: 1, max: 3, description: "Makes the change for each task." },
    designer: { name: "Designer", max: 1, description: "Designs and improves what people see and use." },
    reviewer: { name: "Reviewer", max: 2, description: "Reads the change and reports problems." },
  };

  // isGrantOf says whether a grant of a profile gives a tool, all of it or a part.
  function isGrantOf(grant, name) {
    return grant === name || grant.startsWith(`${name}.`);
  }

  // withTool returns the configuration with a tool added or changed. Without a definition it takes the
  // tool out, and out of the profiles that had it.
  function withTool(config, name, definition) {
    const next = deepClone(config);
    const others = next.tools ?? [];
    if (definition) {
      next.tools = others.some((tool) => tool.name === name) ? others.map((tool) => (tool.name === name ? definition : tool)) : [...others, definition];
    } else {
      next.tools = others.filter((tool) => tool.name !== name);
      if (!next.tools.length) delete next.tools;
    }
    for (const profile of Object.values(next.profiles ?? {})) {
      if (!profile.tools) continue;
      profile.tools = profile.tools.filter((grant) => !isGrantOf(grant, name) || (definition
        && (grant === name || grant === `${name}.*` || definition.expose?.includes(grant.slice(name.length + 1)))));
      if (!profile.tools.length) delete profile.tools;
    }
    return next;
  }

  // ---- Skills ------------------------------------------------------------------------

  function skillName(name) {
    return /^[a-z0-9][a-z0-9-]{0,63}$/.test(name);
  }

  // slugOf makes a name for a skill out of any text.
  function slugOf(text) {
    return text.normalize("NFD").replace(/\p{M}/gu, "").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 64).replace(/-$/, "");
  }

  function fromBase64(text) {
    return Uint8Array.from(atob(text), (char) => char.charCodeAt(0));
  }

  function toBase64(bytes) {
    let text = "";
    for (const byte of bytes) text += String.fromCharCode(byte);
    return btoa(text);
  }

  // frontText reads a text of the front matter: plain, in quotes, or in the lines below it.
  function frontText(first, below) {
    const text = [/^[|>][+-]?$/.test(first) ? "" : first, ...below.map((line) => line.trim())].filter(Boolean).join(" ");
    if (/^".*"$/.test(text)) {
      try {
        return JSON.parse(text);
      } catch {
        return text.slice(1, -1);
      }
    }
    return /^'.*'$/.test(text) ? text.slice(1, -1).replaceAll("''", "'") : text;
  }

  // readSkill takes a skill apart: what the form shows, the rest of its front matter, and its other files.
  // A file without front matter takes its description from its first line.
  function readSkill(files, fallback) {
    const own = files.find(({ path }) => path === "SKILL.md");
    const text = new TextDecoder().decode(own?.data ?? new Uint8Array()).replace(/^\uFEFF/, "").replaceAll("\r\n", "\n");
    const front = /^---\n([\s\S]*?\n)?---(?:\n|$)/.exec(text);
    const body = front ? text.slice(front[0].length).replace(/^\n+/, "") : text;
    const fields = {};
    let extra = "";
    for (const [block, key, first, below] of (front?.[1] ?? "").matchAll(/^([\w-]+):[ \t]*(.*)\n((?:(?:[ \t]+.*)?\n)*)/gm)) {
      if (["name", "description"].includes(key)) fields[key] = frontText(first.trim(), below.split("\n"));
      else extra += block;
    }
    const line = body.split("\n").map((one) => one.replace(/^#+\s*/, "").trim()).find(Boolean) ?? "";
    return {
      name: fields.name ?? slugOf(fallback), description: fields.description ?? (front ? "" : line.slice(0, 300)), body, extra,
      files: files.filter((file) => file !== own),
    };
  }

  // skillsIn finds the skills among some files: each folder with a SKILL.md, and each .md that is not in one.
  function skillsIn(files) {
    const folders = files.filter(({ path }) => /(^|\/)SKILL\.md$/.test(path)).map(({ path }) => path.slice(0, -"SKILL.md".length));
    // A skill inside another one is one of its files.
    const roots = folders.filter((folder) => !folders.some((other) => other !== folder && folder.startsWith(other)));
    const inside = roots.map((root) => readSkill(files.filter(({ path }) => path.startsWith(root)).map((file) => ({ ...file, path: file.path.slice(root.length) })), root.split("/").at(-2) ?? ""));
    const loose = files.filter(({ path }) => /\.(md|markdown)$/i.test(path) && !roots.some((root) => path.startsWith(root)));
    return [...inside, ...loose.map(({ path, data }) => readSkill([{ path: "SKILL.md", data }], path.split("/").at(-1).replace(/\.\w+$/, "")))];
  }

  // skillFiles writes a skill as the files that the agents read.
  function skillFiles({ name, description, extra, body, files }) {
    const text = `---\nname: ${name}\ndescription: ${JSON.stringify(description)}\n${extra}---\n${body.trimEnd()}\n`;
    return [{ path: "SKILL.md", data: new TextEncoder().encode(text) }, ...files];
  }

  // withSkill puts a skill in the configuration, in place of the previous one, or takes it out. The
  // members that had it follow.
  function withSkill(config, previous, skill) {
    const next = deepClone(config);
    next.skills = { ...next.skills };
    if (previous) delete next.skills[previous];
    if (skill) next.skills[skill.name] = { description: skill.description, files: skillFiles(skill).map(({ path, data }) => ({ path, data: toBase64(data) })) };
    if (!Object.keys(next.skills).length) delete next.skills;
    for (const profile of Object.values(next.profiles ?? {})) {
      if (!previous || !profile.skills?.includes(previous)) continue;
      profile.skills = profile.skills.flatMap((name) => (name !== previous ? [name] : skill ? [skill.name] : []));
      if (!profile.skills.length) delete profile.skills;
    }
    return next;
  }

  const STANDARD_ROLES = Object.keys(STARTER_ROLES);

  // standardRole returns the key of a usual role by its name in the configuration, or "".
  function standardRole(name) {
    const text = String(name ?? "").trim().toLowerCase();
    return STANDARD_ROLES.find((key) => STARTER_ROLES[key].name.toLowerCase() === text) ?? "";
  }

  function roleName(role) {
    return STARTER_ROLES[role].name;
  }

  // What each role that makes changes does in its workflow.
  const MAKERS = {
    implementer: { id: "implement", prompt: "Do the task with the smallest correct change. Say which files you changed." },
    designer: {
      id: "design",
      prompt: "Do the task as the designer of what people see and use. Look at the screens and styles that the project has and keep to them. "
        + "Care for clear words, contrast, keyboard use and small windows. Say which files you changed and what to look at.",
    },
  };

  function makerStep(role, { check, simulated }) {
    return {
      ...MAKERS[role], type: "agent", role: STARTER_ROLES[role].name,
      ...(check && { check: true, max_fix_attempts: 2 }),
      // The simulated agent edits no files.
      ...(simulated && { allow_empty: true }),
    };
  }

  // roleWorkflow is the workflow that gives work to a role, or null when the team has one already.
  function roleWorkflow(config, role, say = (key) => key) {
    const workflows = config?.workflows ?? {};
    const name = STARTER_ROLES[role].name;
    const asked = Object.values(workflows).some(({ steps }) => placedSteps(steps).some(({ step }) => step.role === name));
    if (asked || !Object.keys(config?.projects ?? {}).length) return null;
    const projects = Object.keys(config.projects).sort();
    const members = Object.values(config.team ?? {});
    const has = (key) => members.some((member) => standardRole(member.role) === key);
    if (role === "coordinator") {
      if (!has("implementer") || !Object.hasOwn(workflows, "implement")) return null;
      return { id: freeId("big-goal", new Set(Object.keys(workflows))), workflow: describedBy("onboarding.workflow.big-goal_desc", bigGoalWorkflow(projects, Object.hasOwn(workflows, "design")), say) };
    }
    if (role === "reviewer") return { id: freeId("review-pr", new Set(Object.keys(workflows))), workflow: describedBy("onboarding.workflow.review-pr_desc", pullRequestWorkflow(projects, { role: name }), say) };
    const step = makerStep(role, {
      check: projects.some((id) => config.projects[id].check),
      simulated: members.some((member) => member.role === name && config.profiles?.[member.profile]?.adapter === SIMULATED_PROVIDER),
    });
    return { id: freeId(step.id, new Set(Object.keys(workflows))), workflow: describedBy(`onboarding.workflow.${step.id}_desc`, changeWorkflow(projects, step, has("reviewer")), say) };
  }

  // submitTool lets a coordinator launch the workflows, in any of the projects.
  function submitTool(workflows, projects) {
    return { name: "task.submit", kind: "hub", workflows, ...(projects.length > 1 && { projects: [...projects] }), max_children: 3 };
  }

  // addRoleWorkflow adds the workflow of a role. The coordinator can launch that of a role that makes changes.
  function addRoleWorkflow(config, role, say) {
    const own = roleWorkflow(config, role, say);
    if (!own) return config;
    const next = deepClone(config);
    next.workflows = { ...next.workflows, [own.id]: own.workflow };
    const launch = next.tools?.find((tool) => tool.name === "task.submit" && tool.kind === "hub");
    if (role === "coordinator" && !launch) {
      next.tools = [...(next.tools ?? []), submitTool(["implement", "design"].filter((id) => Object.hasOwn(next.workflows, id)), own.workflow.projects)];
    } else if (launch && Object.hasOwn(MAKERS, role) && !launch.workflows?.includes(own.id)) {
      launch.workflows = [...(launch.workflows ?? []), own.id];
    }
    // The coordinator of the first run hears of the designer, unless someone wrote its words.
    const goal = next.workflows["big-goal"]?.steps?.[0];
    if (own.id === "design" && goal?.prompt === bigGoalWorkflow([], false).steps[0].prompt) goal.prompt = bigGoalWorkflow([], true).steps[0].prompt;
    return next;
  }

  // workflowUses lists what names a workflow: the workflows with a step that sends work to it, the
  // triggers that start it, those of other workflows that wait for it, and whether someone can launch it.
  function workflowUses(config, name) {
    const triggers = Object.entries(config?.triggers ?? {});
    const starts = triggers.filter(([, { target }]) => target?.workflow === name);
    return {
      senders: Object.entries(config?.workflows ?? {}).filter(([, { steps }]) => manifestSteps(steps).some((step) => step.workflow === name)).map(([id]) => id).sort(),
      triggers: starts.map(([id]) => id),
      waiting: triggers.filter((entry) => entry[1].after === name && !starts.includes(entry)).map(([id]) => id),
      launches: launchable(config, name),
    };
  }

  // renameWorkflow gives a workflow of the configuration another name, in its place and in all that names it.
  function renameWorkflow(config, from, to) {
    if (from === to) return config;
    const next = deepClone(config);
    next.workflows = Object.fromEntries(Object.entries(next.workflows).map(([id, workflow]) => [id === from ? to : id, workflow]));
    for (const { steps } of Object.values(next.workflows)) {
      for (const step of manifestSteps(steps)) if (step.workflow === from) step.workflow = to;
    }
    for (const trigger of Object.values(next.triggers ?? {})) {
      if (trigger.target?.workflow === from) trigger.target.workflow = to;
      if (trigger.after === from) trigger.after = to;
    }
    const launch = launchTool(next);
    if (launch?.workflows) launch.workflows = launch.workflows.map((id) => (id === from ? to : id));
    return next;
  }

  // withoutWorkflow takes a workflow out, with the triggers that start it or wait for it and with the
  // permission to launch it. The steps that send work to it stay, so nobody uses it in one of those.
  function withoutWorkflow(config, name) {
    const { triggers, waiting } = workflowUses(config, name);
    let next = launchable(config, name) ? withoutLaunch(config, name) : config;
    for (const id of [...triggers, ...waiting]) next = withTrigger(next, id, null);
    next = deepClone(next);
    delete next.workflows[name];
    return next;
  }

  // unfinishedOf lists the tasks of a workflow that still have work to do. A branch goes with its task.
  function unfinishedOf(tasks, name) {
    return (tasks ?? []).filter(({ workflow, status }) => workflow === name && !FINISHED.includes(status));
  }

  const maxLaunchable = 16;

  // launchTool is the tool that launches tasks, if the team has it.
  function launchTool(config) {
    return config?.tools?.find(({ name }) => name === "task.submit");
  }

  function launchable(config, name) {
    return launchTool(config)?.workflows?.includes(name) === true;
  }

  // launchHolders names the members who launch tasks.
  function launchHolders(config) {
    return Object.entries(config?.team ?? {}).filter(([, { profile }]) => config.profiles?.[profile]?.tools?.includes("task.submit")).map(([name]) => name).sort((a, b) => a.localeCompare(b));
  }

  // workflowLaunchers names who could launch a workflow of the editor: the members who launch tasks, or
  // the coordinator while nobody does. Who launches a workflow cannot do one of its steps, and the
  // workflow cannot send work to another one. Those who can launch it already are always there.
  function workflowLaunchers(config, steps, name = "") {
    const launch = launchTool(config), holders = launchHolders(config);
    if (launchable(config, name)) return holders;
    if (launch && !(launch.workflows?.length < maxLaunchable)) return [];
    const placed = placedSteps(steps).map(({ step }) => step);
    if (placed.some(({ type }) => type === "workflow") || !endsReviewed(steps)) return [];
    const busy = new Set(placed.flatMap((step) => stepProfiles(config, step)));
    if (launch) return holders.some((member) => busy.has(config.team[member].profile)) ? [] : holders;
    const team = Object.entries(config.team ?? {}).sort(([a], [b]) => a.localeCompare(b));
    return team.filter(([, { role, profile }]) => standardRole(role) === "coordinator" && !busy.has(profile)).slice(0, 1).map(([member]) => member);
  }

  // takesTurns says what makes the branches of a parallel step run one after another, as {slots,
  // projects}, or gives null when they can run together. Without a number, the daemon runs one at a time.
  function takesTurns(config, projects) {
    const slots = (config?.max_slots ?? 1) <= 1;
    const single = projects.filter((id) => (config?.projects?.[id]?.max_parallel ?? 1) <= 1);
    return slots || single.length ? { slots, projects: single } : null;
  }

  const maxSends = 3;

  // launchedBy lists the workflows that some steps start: those that they send work to, and those that
  // a member who does a step can launch.
  function launchedBy(config, steps) {
    const grants = (config.tools ?? []).filter(({ kind, name }) => kind === "hub" && name === "task.submit").flatMap(({ workflows }) => workflows ?? []);
    return steps.flatMap((step) => {
      if (step.type === "workflow") return [step.workflow];
      return stepProfiles(config, step).some((profile) => config.profiles?.[profile]?.tools?.includes("task.submit")) ? grants : [];
    });
  }

  // sendRefusal says why the daemon refuses to send work from a workflow to a target, as {key, params},
  // or null. others are the rest of the steps of the workflow, and projects where the work would go.
  function sendRefusal(config, { name, target, others, projects }) {
    const workflows = config.workflows ?? {};
    if (target === name) return { key: "send_step.refused.self", params: {} };
    if (config.tools?.some((tool) => tool.name === "task.submit" && tool.workflows?.includes(name))) return { key: "send_step.refused.launched", params: {} };
    const missing = projects.find((project) => !workflows[target]?.projects?.includes(project));
    if (missing) return { key: "send_step.refused.project", params: { project: missing } };
    const routes = new Map(Object.entries(workflows).map(([id, { steps }]) => [id, launchedBy(config, manifestSteps(steps))]));
    routes.set(name, [...launchedBy(config, others), target]);
    // longest is the longest line of workflows from one of them, null when the line comes back to name.
    const longest = (id, next) => {
      let deepest = 0;
      for (const other of next(id)) {
        const depth = other === name ? null : longest(other, next);
        if (depth === null) return null;
        deepest = Math.max(deepest, depth);
      }
      return deepest + 1;
    };
    const after = longest(target, (id) => routes.get(id) ?? []);
    if (after === null) return { key: "send_step.refused.cycle", params: {} };
    const before = longest(name, (id) => [...routes].filter(([, starts]) => starts.includes(id)).map(([other]) => other));
    return after + before - 1 > maxSends ? { key: "send_step.refused.deep", params: { max: maxSends } } : null;
  }

  // withLauncher lets whoever launches tasks launch a workflow, or a member if nobody does yet.
  function withLauncher(config, member, workflow) {
    const next = deepClone(config);
    const launch = launchTool(next);
    if (launch) {
      launch.workflows = [...launch.workflows, workflow];
      return next;
    }
    const profile = next.profiles[next.team[member].profile];
    next.tools = [...(next.tools ?? []), submitTool([workflow], next.workflows[workflow].projects ?? [])];
    profile.tools = [...(profile.tools ?? []), "task.submit"];
    return next;
  }

  // withoutLaunch takes a workflow out of those that someone can launch. The tool needs one, so it goes
  // with the last.
  function withoutLaunch(config, workflow) {
    const next = deepClone(config);
    const launch = launchTool(next);
    launch.workflows = launch.workflows.filter((id) => id !== workflow);
    if (launch.workflows.length) {
      const projects = launch.projects?.filter((id) => launch.workflows.some((one) => next.workflows[one]?.projects?.includes(id)));
      if (projects?.length) launch.projects = projects;
      else delete launch.projects;
      return next;
    }
    next.tools = next.tools.filter((tool) => tool !== launch);
    for (const profile of Object.values(next.profiles)) {
      if (profile.tools) profile.tools = profile.tools.filter((tool) => tool !== "task.submit");
    }
    return next;
  }

  // recommendedTeam is what the first run starts from. A member is a role and,
  // once the person chose one, a provider.
  function recommendedTeam() {
    return STANDARD_ROLES.map((role) => ({ role }));
  }

  // starterProviders lists who can do a role, the simulated agent last.
  function starterProviders(choices, role) {
    return [...(role === "coordinator" ? coordinatorProviders(choices) : usableProviders(choices)), SIMULATED_PROVIDER];
  }

  // addableRoles lists the roles that have room for one more member.
  function addableRoles(members) {
    return Object.keys(STARTER_ROLES).filter((role) => members.filter((member) => member.role === role).length < STARTER_ROLES[role].max);
  }

  function canRemoveMember(members, index) {
    const { role } = members[index];
    return members.filter((member) => member.role === role).length > (STARTER_ROLES[role].min ?? 0);
  }

  // proposeTeam gives every member a provider: the one the person chose while it
  // is still usable, else a proposal. It puts the reviewer on a second provider
  // when there is one, and the coordinator with the reviewer. A member that
  // shares its work has every other provider that can do its role as a partner.
  function proposeTeam(choices, members = recommendedTeam()) {
    const usable = usableProviders(choices);
    const team = members.map(({ role, provider, share }) => ({ role, share, provider: starterProviders(choices, role).includes(provider) ? provider : "" }));
    const fill = (role, propose) => team.filter((member) => member.role === role)
      .forEach((member, n) => { member.provider ||= propose(n); });
    const first = (role) => team.find((member) => member.role === role)?.provider;
    fill("implementer", (n) => usable[n % usable.length] ?? SIMULATED_PROVIDER);
    fill("designer", () => first("implementer"));
    fill("reviewer", () => usable.find((id) => id !== first("implementer")) ?? usable[0] ?? SIMULATED_PROVIDER);
    const coordinating = coordinatorProviders(choices);
    fill("coordinator", () => [first("reviewer"), coordinating[0]].find((id) => id === SIMULATED_PROVIDER || coordinating.includes(id)) ?? SIMULATED_PROVIDER);
    return team.map(({ role, provider, share }) => {
      const partners = share && provider !== SIMULATED_PROVIDER
        ? starterProviders(choices, role).filter((id) => ![provider, SIMULATED_PROVIDER].includes(id)) : [];
      return { role, provider, ...(partners.length > 0 && { share, partners }) };
    });
  }

  // checkArgv turns the test command field into an argv, or null when it is
  // empty. A command that needs a shell runs through sh, and so does a script
  // of the project, which the daemon does not take as a program.
  function checkArgv(text, detected) {
    const command = String(text ?? "").trim();
    if (!command) return null;
    if (detected && command === detected.join(" ")) return detected;
    const plain = /^[A-Za-z0-9_./:@%+,=-]+( +[A-Za-z0-9_./:@%+,=-]+)*$/.test(command)
      && !command.split(" ")[0].includes("=") && !/^[^/ ]+\//.test(command);
    return plain ? command.split(/ +/) : ["sh", "-c", command];
  }

  // commandText shows an argv as a person types it, the way checkArgv reads it.
  function commandText(argv) {
    if (!argv?.length) return "";
    if (argv.length === 3 && argv[0] === "sh" && argv[1] === "-c") return argv[2];
    return argv.map((word) => (/^[A-Za-z0-9_./:@%+,=-]+$/.test(word) ? word : `'${word.replaceAll("'", "'\\''")}'`)).join(" ");
  }

  // commandMinutes reads a timeout of the configuration, such as 10m0s, in minutes.
  function commandMinutes(timeout) {
    const [, hours, minutes, seconds] = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(timeout || "10m") ?? [];
    return Number(hours ?? 0) * 60 + Number(minutes ?? 0) + Number(seconds ?? 0) / 60;
  }

  // projectTests tells which workflows of a project run its tests, which of them do it in a step of
  // its own, and which make changes and could run them.
  function projectTests(config, id) {
    const found = { run: [], own: [], could: [] };
    for (const [name, workflow] of Object.entries(config.workflows ?? {}).sort(([a], [b]) => a.localeCompare(b))) {
      if (!workflow.projects?.includes(id)) continue;
      const steps = placedSteps(workflow.steps).map(({ step }) => step);
      if (steps.some((step) => step.type === "check")) found.own.push(name);
      else if (steps.some((step) => step.check)) found.run.push(name);
      else if (steps.some((step) => canEdit(config, step))) found.could.push(name);
    }
    return found;
  }

  // testsOnly reports whether the project is the only one of a workflow that has tests to run.
  function testsOnly(config, workflow, id) {
    return !config.workflows[workflow].projects.some((other) => other !== id && config.projects[other]?.check?.argv?.length);
  }

  // stepProfiles lists the profiles that can take a step.
  function stepProfiles(config, step) {
    if (step.type !== "agent") return [];
    return step.profile ? [step.profile] : Object.values(config.team ?? {}).filter(({ role }) => role === step.role).map(({ profile }) => profile);
  }

  // canEdit reports whether everyone who can take a step may change files.
  function canEdit(config, step) {
    const profiles = stepProfiles(config, step);
    return profiles.length > 0 && profiles.every((profile) => ["edit", "edit_and_run"].includes(config.profiles?.[profile]?.access));
  }

  // withProjectCommands returns the configuration with the commands that a person typed for a
  // project. A command that did not change stays as it was. With start, the workflows that make
  // changes run the new tests; without tests, the ones that ran them stop.
  function withProjectCommands(config, id, { setup, check, lint, minutes }, start) {
    const next = deepClone(config);
    const project = next.projects[id];
    const change = (previous, text) => {
      if (previous && text.trim() === commandText(previous.argv)) return previous;
      const argv = checkArgv(text);
      return argv && { timeout: "10m", ...previous, argv };
    };
    const place = (owner, key, command) => {
      if (command) owner[key] = command;
      else delete owner[key];
    };
    const tests = projectTests(config, id);
    place(project, "setup", change(project.setup, setup));
    place(project, "check", change(project.check, check));
    if (project.check) {
      place(project.check, "lint", change(project.check.lint, lint));
      if (Number(minutes) !== commandMinutes(project.check.timeout)) project.check.timeout = `${Number(minutes)}m`;
    }
    if (!project.check) stopTests(next, tests.run.filter((name) => testsOnly(config, name, id)));
    else if (start) startTests(next, tests.could);
    return next;
  }

  function startTests(config, workflows) {
    for (const { step } of workflows.flatMap((name) => placedSteps(config.workflows[name].steps))) {
      if (canEdit(config, step)) Object.assign(step, { check: true, max_fix_attempts: 2 });
    }
  }

  function stopTests(config, workflows) {
    for (const { step } of workflows.flatMap((name) => placedSteps(config.workflows[name].steps))) {
      if (!step.check) continue;
      delete step.check;
      delete step.max_fix_attempts;
    }
  }

  // projectOf is a project of the configuration, from what the person chose.
  function projectOf({ root, setup, check }, places) {
    return {
      root, ...(places !== undefined && { max_parallel: places }),
      ...(setup && { setup: { argv: setup, timeout: "10m" } }),
      ...(check && { check: { argv: check, timeout: "10m" } }),
    };
  }

  // withProjects adds projects to the team: every workflow runs on them, the ones that make changes
  // run their tests, and a coordinator that worked everywhere can launch tasks there too.
  function withProjects(config, added) {
    const next = deepClone(config);
    const before = Object.keys(config.projects ?? {});
    next.projects ??= {};
    for (const { name, ...project } of added) {
      if (!isValidManifestId(name) || Object.hasOwn(next.projects, name)) throw new Error(`invalid project name "${name}"`);
      next.projects[name] = projectOf(project, next.max_slots ?? 1);
    }
    const names = added.map(({ name }) => name);
    for (const workflow of Object.values(next.workflows ?? {})) workflow.projects = [...(workflow.projects ?? []), ...names];
    for (const tool of next.tools ?? []) {
      if (tool.name !== "task.submit" || !tool.workflows?.length) continue;
      if (tool.projects || (before.length <= 1 && before.length + names.length > 1)) tool.projects = [...(tool.projects ?? before), ...names];
    }
    for (const { name, check } of added) {
      if (check) startTests(next, projectTests(next, name).could);
    }
    return next;
  }

  // projectUses lists the workflows and triggers that need a project, so it cannot leave the team
  // before they change.
  function projectUses(config, id) {
    const { own } = projectTests(config, id);
    const workflows = Object.entries(config.workflows ?? {})
      .filter(([name, { projects, steps }]) => projects?.includes(id) && (projects.length === 1 || own.includes(name) && testsOnly(config, name, id))
        || manifestSteps(steps).some(({ project }) => project === id))
      .map(([name]) => name);
    const triggers = Object.entries(config.triggers ?? {}).filter(([, { target }]) => target?.project === id).map(([name]) => name);
    return [...workflows, ...triggers].sort((a, b) => a.localeCompare(b));
  }

  // withoutProject takes a project that nothing needs out of the team. Its folder stays as it is.
  function withoutProject(config, id) {
    const next = deepClone(config);
    stopTests(next, projectTests(config, id).run.filter((name) => testsOnly(config, name, id)));
    delete next.projects[id];
    for (const workflow of Object.values(next.workflows ?? {})) workflow.projects = workflow.projects.filter((name) => name !== id);
    for (const tool of next.tools ?? []) {
      if (!tool.projects) continue;
      tool.projects = tool.projects.filter((name) => name !== id);
      if (!tool.projects.length || Object.keys(next.projects).length === 1) delete tool.projects;
    }
    return next;
  }

  function starterProfile({ provider: adapter, partners = [], share }, access) {
    for (const id of [adapter, ...partners]) {
      if (![...AGENT_PROVIDERS, SIMULATED_PROVIDER].includes(id)) throw new Error(`unsupported adapter "${id}"`);
    }
    const simulated = adapter === SIMULATED_PROVIDER;
    return {
      adapter,
      instructions: simulated ? "Simulated run for trying GoWorkerAI." : "Work only inside the assigned workspace. Keep changes minimal.",
      isolation: "none",
      timeout: simulated ? "5m" : "20m",
      access,
      // Antigravity cannot turn its web search off, so it refuses network false.
      network: [adapter, ...partners].includes("antigravity"),
      ...(partners.length > 0 && { alternates: partners.map((id) => ({ adapter: id })) }),
      ...(partners.length > 0 && share === "rotate" && { adapter_strategy: share }),
    };
  }

  // bigGoalWorkflow splits a goal into tasks and follows them.
  function bigGoalWorkflow(projects, hasDesigner) {
    return {
      projects: [...projects],
      inputs: { goal: { type: "string", required: true, max_bytes: 8000 } },
      steps: [{
        id: "coordinate",
        type: "agent",
        role: "Coordinator",
        prompt: (hasDesigner
          ? "Reach the goal by launching tasks: design for a change of what people see and use, and implement for any other. "
          : "Reach the goal by launching implement tasks. ")
          + "Split it only when that helps: one focused change is one task. "
          + "Write each task so it stands alone, because whoever does it sees nothing else. Say only what the goal says or what you read in the code, never guess how something works today. Launch with the task.submit tool: "
          + `goworker agent call task.submit --json '{"workflow":"implement","inputs":{"task":"...","summary":"..."}}'. `
          + "When a task builds on the work of an earlier one, pass its ID as base_task, next to workflow, once that one has succeeded. "
          + "Never approve or reject anything, and do not edit files. Return next wait while tasks are open. "
          + "When the goal is met or cannot be, return next done with a short summary of what was done and what is left. Finished work stays on its branch until a person delivers it.",
        wake: { on: ["child_finished", "child_failed", "out_of_scope", "approval_decided"], batch: "2m", max_wakes: 12 },
        output: {
          fields: [
            { name: "next", type: "string", required: true, max_bytes: 8, enum: ["wait", "done"] },
            { name: "notes", type: "string", max_bytes: 8000 },
            { name: "summary", type: "string", max_bytes: 4000 },
          ],
        },
      }],
    };
  }

  // isBigGoalWorkflow tells the workflow the first run created from one the
  // user wrote under the same name.
  function isBigGoalWorkflow(id, workflow) {
    return id === "big-goal" && String(workflow?.steps?.[0]?.role ?? "") === "Coordinator";
  }

  // A short text, such as a title, gets one line.
  function isLongInput(schema) {
    return (schema?.max_bytes ?? Infinity) > 256;
  }

  // inputRoom returns how much still fits in a text field, negative when it is
  // too long, or null while the limit is far away. The limit counts bytes, which
  // is close to characters for people.
  function inputRoom(value, maxBytes) {
    const left = maxBytes - utf8ByteLength(value);
    return left > maxBytes / 10 ? null : left;
  }

  // changeWorkflow takes one change from the member who makes it to the person.
  function changeWorkflow(projects, maker, reviewed) {
    const steps = [maker];
    if (reviewed) {
      steps.push({
        id: "review",
        type: "agent",
        role: STARTER_ROLES.reviewer.name,
        prompt: "Review the change made for the task. Do not edit files. `git diff HEAD` leaves out new files, "
          + "so also find and read the untracked ones. Set verdict to changes only for problems that must be fixed, "
          + "and list them in findings. Set needs_human to true when a person should decide, and say why in risk_reasons.",
        output: {
          fields: [
            { name: "verdict", type: "string", required: true, max_bytes: 10, enum: ["approve", "changes"] },
            { name: "findings", type: "string", max_bytes: 4000 },
            { name: "needs_human", type: "boolean" },
            { name: "risk_reasons", type: "string", max_bytes: 1000 },
          ],
        },
        rework: { step: maker.id, when: { field: "verdict", equals: "changes" }, max_rounds: 2 },
      });
    }
    steps.push({
      id: "approval", type: "approval", of: steps.map(({ id }) => id), revise: maker.id, ...(reviewed && { judge: "review" }),
    });
    return {
      projects: [...projects],
      inputs: {
        task: { type: "string", required: true, max_bytes: 8000 },
        summary: { type: "string", max_bytes: 200 },
      },
      steps,
    };
  }

  // splitWorkflow has someone divide a request into tasks, and sends each one to another workflow.
  function splitWorkflow(projects, splitter, target) {
    return {
      projects: [...projects],
      inputs: { task: { type: "string", required: true, max_bytes: 8000 } },
      steps: [
        {
          id: "split", type: "agent", ...splitter,
          prompt: "Split the request into as few independent tasks as make sense. One is fine.\n"
            + "The tasks must be possible to do at the same time, with no overlap in the files they change.\n"
            + "Make every task complete on its own because the person or agent doing it sees nothing else.\n"
            + "Read the project if needed. Do not edit files or launch tasks. The next step sends them.\n",
          output: {
            max_bytes: 65536,
            fields: [{
              name: "tasks", type: "list", required: true, max_items: 20,
              fields: [{ name: "title", type: "string", required: true, max_bytes: 200 }, { name: "task", type: "string", required: true, max_bytes: 8000 }],
            }],
          },
        },
        { id: "send", type: "workflow", workflow: target, for_each: "split.tasks", with: { task: { from: "item.task" }, summary: { from: "item.title" } } },
      ],
    };
  }

  // pullRequestWorkflow has someone read the changes of a pull request or of a
  // branch and hands what they found to the person. It changes nothing.
  function pullRequestWorkflow(projects, reader) {
    return {
      projects: [...projects],
      inputs: {
        pull_request: { type: "string", required: true, max_bytes: 300 },
        summary: { type: "string", max_bytes: 200 },
      },
      starts_from: "pull_request",
      steps: [
        {
          id: "review",
          type: "agent",
          ...reader,
          prompt: "Review the changes that the task started with. Do not edit files. Look for errors, risks and missing tests, and read the code around each change to be sure. "
            + "Set verdict to changes only for problems that must be fixed. List each finding with its file and line, the most serious first, and leave out matters of taste.",
          output: {
            fields: [
              { name: "verdict", type: "string", required: true, max_bytes: 10, enum: ["approve", "changes"] },
              { name: "findings", type: "string", max_bytes: 8000 },
            ],
          },
        },
        { id: "approval", type: "approval", of: ["review"] },
      ],
    };
  }

  // anglesWorkflow has someone read the changes of a pull request or of a branch from several angles at
  // the same time, and then put together what was found for the person. It changes nothing. Its names
  // are what a person reads and edits, and say gives them in the language of the window.
  function anglesWorkflow(projects, reader, say) {
    const { inputs, starts_from, steps: [{ output }] } = pullRequestWorkflow(projects, reader);
    const id = (key) => idFromText(say(`flowtpl.angles.${key}`));
    const branch = (angle) => ({
      name: id(angle), label: say(`flowtpl.angles.${angle}`),
      steps: [{ id: id(`${angle}_step`), type: "agent", ...reader, prompt: `${say(`flowtpl.angles.${angle}_prompt`)}\n${say("flowtpl.angles.how")}`, output }],
    });
    const reviews = id("reviews"), summary = id("summary");
    return {
      projects: [...projects], inputs, starts_from,
      steps: [
        { id: reviews, type: "parallel", branches: ["correctness", "security", "tests"].map(branch) },
        { id: summary, type: "agent", ...reader, prompt: say("flowtpl.angles.summary_prompt"), from: [reviews], output },
        { id: id("approval"), type: "approval", of: [reviews, summary] },
      ],
    };
  }

  // Add a ready workflow here. The same entries drive the checklist and publication.
  const starterWorkflows = {
    implement: ({ names, maker, reviewed }) => changeWorkflow(names, maker("implementer"), reviewed),
    design: ({ names, maker, reviewed, of }) => of("designer").length ? changeWorkflow(names, maker("designer"), reviewed) : null,
    "review-pr": ({ names, reviewed }) => reviewed ? pullRequestWorkflow(names, { role: STARTER_ROLES.reviewer.name }) : null,
    "big-goal": ({ names, of, workflows }) => of("coordinator")[0].provider !== SIMULATED_PROVIDER
      ? bigGoalWorkflow(names, Object.hasOwn(workflows, "design")) : null,
    // The reviewer divides the work: whoever launches tasks does not do it.
    "split-task": ({ names, reviewed }) => reviewed ? splitWorkflow(names, { role: STARTER_ROLES.reviewer.name }, "implement") : null,
    "review-angles": ({ names, reviewed, say }) => reviewed ? anglesWorkflow(names, { role: STARTER_ROLES.reviewer.name }, say) : null,
    "write-tests": ({ config, checked }) => {
      const { projects, inputs, steps } = workflowTemplate("write-tests", config);
      const [writer, approval] = [steps[0], steps.at(-1)];
      // Use the project check so the flow follows later changes to test commands in Settings.
      if (checked) Object.assign(writer, { check: true, max_fix_attempts: 2 });
      if (config.profiles[writer.profile].adapter === SIMULATED_PROVIDER) writer.allow_empty = true;
      return { projects, inputs, steps: [writer, { ...approval, of: [writer.id] }] };
    },
  };

  // The ready workflows that come only when the person asks for them.
  const extraStarters = ["review-angles"];

  // starterManifest is the first published configuration: the projects,
  // the team, and a workflow for each thing that the team can do in any of them.
  // When no project has a check command no workflow has a check step.
  function starterManifest({ projects, members, start = "sample", excluded = new Set(extraStarters), say = (key) => key }) {
    const names = projects.map(({ name }) => name);
    for (const name of names) {
      if (!isValidManifestId(name)) throw new Error(`invalid project name "${name}"`);
    }
    if (start === "empty") {
      return {
        apiVersion: "goworker/v1",
        ...(projects.length && { projects: Object.fromEntries(projects.map((project) => [project.name, projectOf(project)])) }),
      };
    }
    const of = (role) => members.filter((member) => member.role === role);
    for (const role of ["coordinator", "implementer"]) {
      if (of(role).length === 0) throw new Error(`the team has no ${role}`);
    }
    if (of("coordinator")[0].provider === "antigravity") {
      throw new Error("antigravity cannot coordinate");
    }
    // One place per member, and per provider that takes turns, so none stays idle.
    const placesOf = ({ share, partners = [] }) => (share === "rotate" ? 1 + partners.length : 1);
    const places = members.reduce((sum, member) => sum + placesOf(member), 0);

    const profiles = {};
    const team = {};
    const counts = {};
    for (const member of members) {
      const { role } = member;
      counts[role] = (counts[role] ?? 0) + 1;
      const id = counts[role] === 1 ? role : `${role}-${counts[role]}`;
      profiles[id] = starterProfile(member, role === "implementer" || role === "designer" ? "edit_and_run" : "read_only");
      if (role === "coordinator") profiles[id].tools = ["task.submit"];
      team[id] = { profile: id, role: STARTER_ROLES[role].name, description: STARTER_ROLES[role].description };
      if (placesOf(member) > 1) team[id].max_parallel = placesOf(member);
    }

    const checked = projects.some(({ check }) => check);
    const maker = (role) => makerStep(role, { check: checked, simulated: of(role).some(({ provider }) => provider === SIMULATED_PROVIDER) });
    const workflows = {};
    const config = {
      apiVersion: "goworker/v1", max_slots: places,
      projects: Object.fromEntries(projects.map((project) => [project.name, projectOf(project, places)])),
      profiles, team, workflows, approvals: { timeout: "24h" },
    };
    for (const [id, build] of Object.entries(starterWorkflows)) {
      if (id !== "implement" && excluded.has(id)) continue;
      const workflow = build({ config, names, maker, checked, reviewed: of("reviewer").length > 0, of, workflows, say });
      if (workflow) workflows[id] = describedBy(`onboarding.workflow.${id}_desc`, workflow, say);
    }
    config.tools = [submitTool(["implement", "design"].filter((id) => Object.hasOwn(workflows, id)), names)];
    return config;
  }

  const WEBHOOK_CHANGES = {
    "webhooks/computer": "authority.change.webhooks.computer",
    "webhooks/network": "authority.change.webhooks.network",
    "webhooks/outside": "authority.change.webhooks.outside",
  };

  function authorityChangeItems(changes) {
    if (!Array.isArray(changes)) return [];
    const items = [];
    for (const raw of changes) {
      if (typeof raw !== "string" || raw === "") continue;
      const parts = raw.split("/");
      if (parts.length === 2 && parts[0] === "project" && parts[1]) {
        items.push({ key: "authority.change.project", params: { id: parts[1] } });
      } else if (parts.length === 2 && parts[0] === "profile" && parts[1]) {
        items.push({ key: "authority.change.profile", params: { id: parts[1] } });
      } else if (parts.length === 3 && parts[0] === "workflow" && parts[1] && parts[2]) {
        // A workflow says once in which projects it changes.
        const same = items.find(({ key, params }) => key === "authority.change.workflow" && params.workflow === parts[1]);
        if (same) same.params.project += `”, “${parts[2]}`;
        else items.push({ key: "authority.change.workflow", params: { workflow: parts[1], project: parts[2] } });
      } else if (parts.length === 2 && parts[0] === "trigger" && parts[1]) {
        items.push({ key: "authority.change.trigger", params: { id: parts[1] } });
      } else if (Object.hasOwn(WEBHOOK_CHANGES, raw)) {
        items.push({ key: WEBHOOK_CHANGES[raw], params: {} });
      } else if (raw === "dispatch/max_slots") {
        items.push({ key: "authority.change.max_slots", params: {} });
      } else if (parts.length === 3 && parts[0] === "dispatch" && parts[1] === "project" && parts[2]) {
        items.push({ key: "authority.change.max_parallel", params: { id: parts[2] } });
      } else {
        items.push({ key: "authority.change.other", params: { value: raw } });
      }
    }
    return items;
  }


  // ---- Autonomy visibility -----------------------------------------------------

  // An entry is {key, params} naming a catalog text, or {text} shown as written. A param
  // may itself be an entry, so words inside a sentence are translated too.
  function autonomyText(entry, translate, formatDate = String) {
    if (entry.text !== undefined) return entry.text;
    if (entry.date !== undefined) return formatDate(entry.date);
    const params = Object.fromEntries(Object.entries(entry.params ?? {})
      .map(([name, value]) => [name, typeof value === "object" && value !== null ? autonomyText(value, translate, formatDate) : value]));
    return translate(entry.key, params);
  }

  const RISK_LEVELS = { block: "autonomy.level.block", require: "autonomy.level.require", elevated: "autonomy.level.elevated" };
  const RISK_RULES = {
    "paths.deny": "autonomy.rule.paths_deny",
    "paths.require_approval": "autonomy.rule.paths_require",
    secrets: "autonomy.rule.secrets",
    "diff.max_lines": "autonomy.rule.max_lines",
    "diff.max_deleted_files": "autonomy.rule.max_deleted",
    "diff.require_approval_over_lines": "autonomy.rule.over_lines",
    diff: "autonomy.rule.diff",
    dependencies: "autonomy.rule.dependencies",
  };
  const RISK_DETAILS = [
    [/^(\d+) changed lines, more than (\d+)$/, "autonomy.detail.lines", ["count", "limit"]],
    [/^(\d+) deleted files, more than (\d+)$/, "autonomy.detail.deleted", ["count", "limit"]],
    [/^the change is empty$/, "autonomy.detail.empty", []],
    [/^the change could not be read as a patch$/, "autonomy.detail.unread", []],
    [/^(.+) matches (.+)$/, "autonomy.detail.matches", ["path", "pattern"]],
    [/^(.+) in (.+)$/, "autonomy.detail.in", ["what", "path"]],
  ];
  function riskDetail(text) {
    for (const [pattern, key, names] of RISK_DETAILS) {
      const found = pattern.exec(text);
      if (found) return { key, params: Object.fromEntries(names.map((name, i) => [name, found[i + 1]])) };
    }
    return { text };
  }

  // factEntry puts one rail fact ("block secrets: …") into words; anything else is shown as written.
  function factEntry(fact) {
    const text = String(fact ?? "");
    const [, level, rule, detail] = /^(block|require|elevated) ([a-z_.]+)(?:: (.*))?$/s.exec(text) ?? [];
    if (!level || !Object.hasOwn(RISK_RULES, rule)) return { text };
    const params = { level: { key: RISK_LEVELS[level] }, rule: { key: RISK_RULES[rule] } };
    return detail ? { key: "autonomy.fact", params: { ...params, detail: riskDetail(detail) } } : { key: "autonomy.fact_short", params };
  }

  // One wording per reason code of the risk gate. The daemon's text supplies the
  // details: the rail fact, the judge's own words after the colon, or the quoted verdict.
  const REASON_CODES = {
    rail_blocked: factEntry,
    rails_require: factEntry,
    elevated_risk: factEntry,
    judge_needs_human: (text) => {
      const colon = text.indexOf(": ");
      return colon < 0 ? { key: "autonomy.why.judge_asks" } : { key: "autonomy.why.judge_asks_because", params: { reasons: text.slice(colon + 2) } };
    },
    judge_verdict: (text) => {
      const verdict = /"(.*)"/s.exec(text);
      return verdict ? { key: "autonomy.why.verdict", params: verdictFact(verdict[1]).params } : { key: "autonomy.why.no_verdict" };
    },
    policy_always: () => ({ key: "autonomy.why.always" }),
    check_not_passed: () => ({ key: "autonomy.why.no_check" }),
    unconfined: () => ({ key: "autonomy.why.unconfined" }),
    autonomy_paused: () => ({ key: "autonomy.why.paused" }),
  };

  // riskEntries words why an approval needs a person. A reason without a known code
  // is shown as the daemon wrote it.
  function riskEntries(risk) {
    const reasons = risk?.reasons ?? [];
    // An empty change that no check looked at is one matter, not two.
    const empty = reasons.findIndex((reason) => /: the change is empty$/.test(reason));
    const unchecked = empty < 0 ? -1 : (risk.codes ?? []).indexOf("check_not_passed");
    return reasons.flatMap((reason, i) => {
      if (unchecked >= 0 && i === empty) return [];
      if (i === unchecked) return { key: "autonomy.why.unchecked" };
      const code = risk.codes?.[i];
      return Object.hasOwn(REASON_CODES, code) ? REASON_CODES[code](String(reason)) : { text: String(reason) };
    });
  }

  const SKIP_REASONS = {
    duplicate: "autonomy.skip.duplicate",
    max_per_hour: "autonomy.skip.max_per_hour",
    max_per_day: "autonomy.skip.max_per_day",
    max_open: "autonomy.skip.max_open",
    "catch_up: skip": "autonomy.skip.catch_up",
    "catch_up: once": "autonomy.skip.catch_up",
    "schedule changed": "autonomy.skip.schedule_changed",
    conditions: "autonomy.skip.conditions",
    sender_not_verified: "autonomy.skip.sender_not_verified",
    own_chain: "autonomy.skip.own_chain",
  };

  // triggerHistory lists what a trigger did, newest first. Equal errors in a row, as those of
  // a server that is down, are one entry with their count. A start is left out: what came of it follows.
  function triggerHistory(trigger) {
    const entries = [];
    for (const event of [...(trigger?.events ?? [])].sort((a, b) => b.seq - a.seq)) {
      const { title = "", reason = "", task_id: taskId = "" } = event.data ?? {};
      if (event.kind === "trigger_fired") continue;
      const last = entries.at(-1);
      if (event.kind === "trigger_error" && last?.kind === event.kind && last.reason === reason && last.title === title) {
        last.count++;
        continue;
      }
      entries.push({ kind: event.kind, title, reason, taskId, at: event.at, count: 1, skipKey: SKIP_REASONS[reason] ?? null });
    }
    return entries;
  }

  const ACTORS = { token: "actor.token", agent: "actor.agent", auto: "actor.auto" };

  // who names an event's actor {kind, name}, or the plain name in an autonomy
  // pause; the daemon calls the person at the desktop "operator".
  function who(actor) {
    const kind = actor?.kind ?? actor;
    if (!kind || kind === "operator") return { key: "autonomy.you" };
    return Object.hasOwn(ACTORS, kind) ? { key: ACTORS[kind], params: { name: actor.name ?? "" } } : { text: String(kind) };
  }

  // verdictFact words what the reviewer answered; a flow may define other verdicts, shown as they are.
  function verdictFact(verdict) {
    const words = { approve: "autonomy.verdict.approve", changes: "autonomy.verdict.changes" };
    const known = Object.hasOwn(words, verdict ?? "");
    return { key: "autonomy.verdict", params: { verdict: known ? { key: words[verdict] } : verdict || "—" } };
  }

  // ---- Pilot cockpit (Home) ----------------------------------------------------
  // Pure helpers over data the desktop already receives: the snapshot, the event
  // feed, /usage, /providers and /team. They never invent numbers: unknown stays null.

  const COCKPIT_DEFAULT_BUDGET_MS = 30 * 60 * 1000; // agent profile default timeout (docs/CONFIGURATION.md)
  const COCKPIT_CHECK_BUDGET_MS = 10 * 60 * 1000;

  // parseDurationMs reads a Go duration such as "45s", "1h30m" or "500ms". Anything else is null.
  function parseDurationMs(text) {
    if (typeof text !== "string" || !text.trim()) return null;
    const unit = { ns: 1e-6, us: 1e-3, "µs": 1e-3, ms: 1, s: 1000, m: 60000, h: 3600000 };
    const pattern = /(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)/g;
    let total = 0;
    let consumed = 0;
    for (const match of text.trim().matchAll(pattern)) {
      total += Number(match[1]) * unit[match[2]];
      consumed += match[0].length;
    }
    return consumed === text.trim().length && consumed > 0 ? Math.round(total) : null;
  }

  // expandSteps mirrors stepProgress: a check:true agent step is followed by its own check step,
  // which belongs to the same profile.
  function expandSteps(steps) {
    if (!Array.isArray(steps)) return [];
    return steps.flatMap((step) => step.type === "agent" && step.check === true
      ? [step, { id: `${step.id}.check`, type: "check", profile: step.profile, parent: step }] : [step]);
  }

  // memberOfTask finds the roster member whose running list holds the task.
  function memberOfTask(task, members) {
    return (members ?? []).find((member) => (member.running ?? []).includes(task?.id)) ?? null;
  }

  // profileAt names the agent profile that owns a step of a task: the recorded step first,
  // then the workflow definition, scanning back so approvals and checks inherit the previous agent.
  function profileAt(task, index, workflows, members) {
    if (index === task?.step) {
      const member = memberOfTask(task, members);
      if (member) return member.profile;
    }
    const done = (task?.steps ?? []).find((step) => step.step === index && step.profile);
    if (done) return done.profile;
    const steps = expandSteps(workflowSteps(workflows, task?.workflow));
    for (let i = Math.min(index, steps.length - 1); i >= 0; i--) {
      if (steps[i].profile) return steps[i].profile;
    }
    return null;
  }

  function stepBudgetMs(task, index, workflows) {
    const step = expandSteps(workflowSteps(workflows, task?.workflow))[index];
    if (!step) return null;
    if (step.type === "check") return COCKPIT_CHECK_BUDGET_MS;
    if (step.type !== "agent") return null;
    return parseDurationMs(step.timeout) ?? COCKPIT_DEFAULT_BUDGET_MS;
  }

  // The daemon's zero time ("0001-01-01") and anything before 2000 means the event has no real time.
  const EARLIEST_EVENT_MS = Date.UTC(2000, 0, 1);

  function eventTime(event) {
    const time = new Date(event?.at).getTime();
    return Number.isFinite(time) && time >= EARLIEST_EVENT_MS ? time : null;
  }

  // memberAt names who worked a step: the member the usage row recorded, the member the hub
  // assigned for it, or, for the step the task is on now, the roster member running it. An
  // approval or check step inherits the previous agent step's member. When nothing names a
  // member, the only roster member on the step's profile stands in. Otherwise it is null.
  function memberAt(task, index, events, workflows, members) {
    if (index === task?.step) {
      const running = memberOfTask(task, members);
      if (running) return running.name;
    }
    const assigned = new Map();
    for (const event of events ?? []) {
      if (event.kind === "member_assigned" && event.data?.member) assigned.set(event.step, event.data.member);
    }
    const steps = expandSteps(workflowSteps(workflows, task?.workflow));
    for (let i = index; i >= 0; i--) {
      const name = (task?.steps ?? []).find((item) => item.step === i && item.member)?.member ?? assigned.get(i);
      if (name) return name;
      if (steps[i]?.type === "agent") break; // an agent step has its own member; only approvals and checks inherit
    }
    const profile = profileAt(task, index, workflows);
    const sameProfile = (members ?? []).filter((member) => member.profile === profile);
    return profile && sameProfile.length === 1 ? sameProfile[0].name : null;
  }

  const matterEvents = new Set(["failed", "interrupted", "succeeded", "delivery_failed", "paused", "awaiting_approval"]);
  const dayMs = 86400000;

  // Optional empty fields (no conflicts, no reason for ready work) are omitted on the wire.
  // Without an identity or a run timestamp we must never hide the row.
  function matterPrint(item, task, at) {
    if (item.kind === "approval") return item.approval_id && item.hash ? JSON.stringify([item.approval_id, item.hash]) : "";
    const status = item.status || task?.status;
    const step = item.step ?? task?.step;
    const reason = item.reason ?? task?.reason ?? "";
    if (!status || step == null || !Number.isFinite(Date.parse(at))) return "";
    if (!reason && ["failure", "delivery", "paused"].includes(item.kind)) return "";
    return JSON.stringify([item.kind, status, reason, step, item.conflicts ?? [], at]);
  }

  // resolvedTask is the task whose delivery conflicts this one was started to resolve, if any.
  function resolvedTask(task, events) {
    return task?.resolves ?? events.find((event) => event.data?.resolve)?.data.resolve.of ?? "";
  }

  // attention keeps the full board independent of browser-only choices. Decisions include
  // postponed ones, so no local action can reduce the number of outstanding decisions.
  function attention({ inbox, tasks, eventsByTask, stored = {}, nowMs }) {
    const byId = new Map((tasks ?? []).map((task) => [task.id, task]));
    const decisions = [], later = [], notices = [], dismissed = [];
    // A delivery that conflicts and the task that failed to resolve it are one problem, shown on the first.
    const undelivered = new Set((inbox?.items ?? []).filter(({ kind }) => kind === "delivery").map((item) => item.task_id));
    const unresolved = new Map((inbox?.items ?? []).filter(({ kind }) => kind === "failure")
      .map(({ task_id }) => [resolvedTask(byId.get(task_id), eventsOf(eventsByTask, task_id)), task_id]).filter(([of]) => undelivered.has(of)));
    const repeated = new Set(unresolved.values());
    for (const item of [...(inbox?.items ?? []), ...(inbox?.ready ?? [])]) {
      if (repeated.has(item.task_id) && !needsRecovery(item)) continue;
      const task = byId.get(item.task_id);
      if (["autonomy_paused", "disk"].includes(item.kind)) continue;
      if (["paused", "budget"].includes(item.kind) && (item.resume_at || task?.resume_at)) continue;
      const kind = inboxAlertKind(item);
      const decision = !["failed", "interrupted", "trigger", "delivery", "ready"].includes(kind) || (kind === "interrupted" && needsRecovery(item));
      const id = item.task_id || item.trigger_id;
      const key = item.kind + "/" + id;
      const event = eventsOf(eventsByTask, item.task_id).findLast((entry) => matterEvents.has(entry.kind));
      const known = id ? matterPrint(item, task, event?.at) : "";
      // A new failure to resolve it brings back a delivery that was dismissed.
      const print = known && item.kind === "delivery" && unresolved.has(id) ? known + unresolved.get(id) : known;
      const saved = stored?.[key];
      const valid = typeof saved?.print === "string" && saved.print && Number.isFinite(saved.at) && saved.at >= 0 && saved.at <= nowMs;
      const match = valid && saved.print === print && !saved.gone;
      const changed = !!(valid && print && !match && ["later", "dismiss"].includes(saved.action));
      const title = task ? taskTitle(task) : item.summary || item.workflow || id;
      const row = { key, print, kind, item, title, decision, changed, since: eventTime(event), taskId: item.task_id };
      if (decision) decisions.push(row);
      if (match && saved.action === "later" && Number.isFinite(saved.until) && saved.until > saved.at && saved.until <= saved.at + dayMs) {
        if (saved.until > nowMs) {
          row.until = saved.until;
          later.push(row);
          continue;
        }
        row.returned = true;
      }
      if (!decision) {
        if (match && saved.action === "dismiss" && saved.until == null) dismissed.push({ ...row, at: saved.at });
        else notices.push(row);
      }
    }
    decisions.sort((a, b) => (a.since ?? Infinity) - (b.since ?? Infinity));
    later.sort((a, b) => a.until - b.until);
    return { decisions, later, notices, dismissed };
  }

  function returnTime(hours, nowMs) {
    if (hours) return nowMs + hours * 3600000;
    const morning = new Date(nowMs);
    morning.setDate(morning.getDate() + 1);
    morning.setHours(9, 0, 0, 0);
    return Math.min(morning.getTime(), nowMs + dayMs);
  }

  // cabinStatus says who is out of quota and what comes next.
  function cabinStatus({ tasks, members, gauges, nowMs }) {
    const used = gauges.filter((gauge) => gauge.members.length);
    const out = used.filter((gauge) => gauge.exhausted);
    const upcoming = (rows) => rows.filter(({ at }) => at > nowMs).sort((a, b) => a.at - b.at);
    const renewals = upcoming(out.map(({ id, renewsAt }) => ({ provider: id, at: typeof renewsAt === "number" ? renewsAt : Date.parse(renewsAt) })));
    const resumes = tasks.filter((task) => task.status === "paused").map((task) => ({ task, at: Date.parse(task.resume_at) }));
    const queued = tasks.filter((task) => ["queued", "ready"].includes(task.status)).sort((a, b) => a.seq - b.seq)[0];
    const owner = queued && members?.find((member) => member.queued?.includes(queued.id));
    return {
      out, allOut: out.length > 0 && out.length === used.length, first: renewals[0],
      next: upcoming([...renewals, ...resumes])[0] ?? (queued && { task: queued, member: owner?.name }),
    };
  }

  // waitingByMember gives each task that needs the person to one member: the last one who could change
  // files, or else the last one who worked on it. The task that has waited longest comes first.
  function waitingByMember({ ids, tasks, eventsByTask, members }) {
    const access = new Map((members ?? []).map((member) => [member.name, member.access]));
    const waiting = new Map();
    for (const task of tasks ?? []) {
      if (!ids?.has(task.id)) continue;
      const events = eventsOf(eventsByTask, task.id);
      const names = events.filter((event) => event.kind === "member_assigned" && access.has(event.data?.member)).map((event) => event.data.member);
      const owner = names.findLast((name) => access.get(name) !== "read_only") ?? names.at(-1);
      if (!owner) continue;
      if (!waiting.has(owner)) waiting.set(owner, []);
      waiting.get(owner).push({ id: task.id, since: eventTime(events.findLast((event) => !event.kind.startsWith("agent_"))) ?? 0 });
    }
    for (const list of waiting.values()) list.sort((a, b) => a.since - b.since);
    return waiting;
  }

  function eventsOf(eventsByTask, id) {
    return (eventsByTask?.get ? eventsByTask.get(id) : eventsByTask?.[id]) ?? [];
  }

  // taskRuns tells the story of a task as turns, in order: who had it, how long, and how the turn ended.
  // who is a member, a tool, a workflow, a parallel step, or "you" or "rules", which kind tells apart. state
  // is one of done, back, failed, ok, stopped, live, held, need, and todo for the steps that are still to come.
  function taskRuns({ task, events, workflows, members, nowMs }) {
    const workflow = workflowSteps(workflows, task?.workflow);
    const steps = expandSteps(workflow);
    // A step that sends tasks, or branches, is a turn of its own.
    const sends = (type) => type === "workflow" || type === "parallel";
    const targetOf = (step) => step.workflow ?? step.id;
    const runs = [];
    let round = 1;
    let open = null;
    let since = null;
    const bank = (time) => {
      if (open && since !== null && time !== null) open.ms += Math.max(0, time - since);
      since = null;
    };
    const close = (time, state) => {
      if (!open) return;
      bank(time);
      open.end = time ?? open.end;
      open.state = state;
      open = null;
    };
    const start = (run, time) => {
      close(time, "done");
      open = { kind: "member", round, ms: 0, fixes: 0, reason: "", state: "live", start: time, end: null, ...run };
      since = time;
      runs.push(open);
    };
    const lastOf = (step) => runs.findLast((run) => run.kind === "member" && run.step === step);
    const noteProviders = (run, ...providers) => {
      if (!run) return;
      for (const provider of providers) {
        if (provider && run.providers?.at(-1) !== provider) (run.providers ??= []).push(provider);
      }
    };
    const back = (run, reason = "") => {
      if (!run || run.state === "back") return;
      run.state = "back";
      run.reason = firstSentence(reason);
      round += 1;
    };
    for (const event of [...(events ?? [])].sort((a, b) => a.seq - b.seq)) {
      const time = eventTime(event);
      const data = event.data ?? {};
      const gate = runs.findLast((run) => ["you", "rules"].includes(run.kind));
      const { type } = steps[event.step] ?? {};
      const tool = type === "tool" ? steps[event.step].tool : type === "action" ? steps[event.step].action : "";
      switch (event.kind) {
        case "member_assigned":
          if (open?.kind === "member" && open.step === event.step) {
            // The same turn goes on, after a pause or a restart.
            Object.assign(open, { who: data.member, state: "live" });
            since = time;
          } else start({ who: data.member, step: event.step }, time);
          noteProviders(open, data.provider);
          break;
        case "model_selected":
          noteProviders(lastOf(event.step), data.provider);
          if (data.model && lastOf(event.step)) lastOf(event.step).model = data.model;
          break;
        case "model_fallback":
          noteProviders(lastOf(event.step), data.from_provider, data.to_provider);
          if (data.to && lastOf(event.step)) lastOf(event.step).model = data.to;
          break;
        case "workflow_sending": case "tasks_sent":
          if (sends(type) && !(open?.kind === type && open.step === event.step)) start({ who: targetOf(steps[event.step]), kind: type, step: event.step }, time);
          break;
        case "paused": case "waiting":
          bank(time);
          if (open?.kind === "member") open.state = "held";
          break;
        case "ready":
          // A daemon that stopped lost the turn: the next one begins again.
          if (data.orphaned && open) open.ms = 0;
          else bank(time);
          since = null;
          break;
        case "running":
          if (open?.kind === "member" && since === null) {
            since = time;
            open.state = "live";
          }
          break;
        case "fix_attempt_started": {
          const run = lastOf(event.step);
          if (!run) break;
          if (open !== run) close(time, "done");
          open = run;
          open.state = "live";
          open.fixes += 1;
          since ??= time;
          break;
        }
        case "step_completed": case "fix_attempt_completed":
          if (open?.kind === "member" && open.step === event.step) close(time, "done");
          if (sends(type)) {
            const run = runs.findLast((one) => one.kind === type && one.step === event.step);
            close(time, parsedObject(data.output).ok === false ? "failed" : "done");
            if (run) run.text = data.output ?? "";
          }
          if (tool) {
            // A tool step that goes on after a failure says so in what it hands over.
            const { ok, error } = parsedObject(data.output);
            start({ who: tool, kind: "tool", step: event.step, reason: firstSentence(error), text: data.output ?? "" }, time);
            close(time, data.skipped ? "stopped" : ok === false && steps[event.step].on_failure === "continue" ? "failed" : "done");
          }
          break;
        case "review_revise":
          back(lastOf(event.step), data.findings);
          break;
        case "awaiting_approval":
          start({ who: "you", kind: "you", step: event.step, state: "need" }, time);
          break;
        case "approval_auto":
          if (!gate || !["approve", "request_changes"].includes(data.outcome)) break;
          Object.assign(gate, { who: "rules", kind: "rules" });
          if (open === gate) close(time, "ok");
          if (data.outcome === "request_changes") back(gate, (data.facts ?? []).join(". "));
          break;
        case "approval_approved":
          if (open && open === gate) close(time, "ok");
          break;
        case "approval_changes_requested":
          if (open && open === gate) close(time, "ok");
          back(gate, data.feedback);
          break;
        case "approval_rejected": case "approval_expired":
          if (open && open === gate) close(time, "failed");
          if (gate) gate.reason = firstSentence(data.reason);
          break;
        case "approval_superseded": case "approval_cancelled":
          if (open && open === gate) {
            runs.splice(runs.indexOf(gate), 1);
            open = null;
            since = null;
          }
          break;
        case "failed": case "interrupted": {
          if (tool && !open) start({ who: tool, kind: "tool", step: event.step }, time);
          const run = open ?? runs.at(-1);
          close(time, "failed");
          if (["member", "tool", "workflow", "parallel"].includes(run?.kind)) {
            run.state = "failed";
            run.reason = firstSentence(data.reason);
          }
          break;
        }
        case "cancelled":
          close(time, "stopped");
          break;
        default:
      }
    }
    if (FINISHED.includes(task?.status)) {
      close(null, "done");
      return runs;
    }
    if (open && since !== null && open.state === "live") open.ms += Math.max(0, nowMs - since);
    // A question or a login waits for the person in the middle of a step.
    const asks = waitsForOperator(task) || (task?.status === "waiting" && task.reason === "coordinator_budget_spent");
    if (asks && open?.kind !== "you") {
      close(null, "held");
      runs.push({ who: "you", kind: "you", step: task.step, round, ms: 0, fixes: 0, reason: "", state: "need", start: null, end: null });
    }
    const taken = knownPaths(Array.isArray(workflow) ? workflow : [], task?.step ?? 0, takenPaths({ events }));
    // An action still has to happen after a person approves it.
    const next = (task?.step ?? 0) + (open && !(open.kind === "you" && steps[task?.step]?.type === "action") ? 1 : 0);
    let at = 0;
    for (const [i, step] of (Array.isArray(workflow) ? workflow : []).entries()) {
      const index = at;
      at += step.type === "agent" && step.check === true ? 2 : 1;
      if (index < next || !["agent", "approval", "tool", "action", "workflow", "parallel"].includes(step.type) || stepRoute(workflow, i, taken) !== "runs") continue;
      const you = step.type === "approval";
      if (["tool", "action", "workflow", "parallel"].includes(step.type)) {
        runs.push({ who: step.tool ?? step.action ?? targetOf(step), kind: step.type === "action" ? "tool" : step.type, step: index, round, ms: 0, fixes: 0, reason: "", state: task.status === "running" && index === task.step ? "live" : "todo", start: null, end: null });
        continue;
      }
      runs.push({
        who: you ? "you" : stepMember(steps[index], members), kind: you ? "you" : "member",
        step: index, round, ms: 0, fixes: 0, reason: "", state: "todo", start: null, end: null,
      });
    }
    return runs;
  }

  // stepMember names who will take a step: the only member with its role or profile, or else that role.
  function stepMember(step, members) {
    const role = String(step.role ?? "").toLowerCase();
    const fits = (members ?? []).filter((member) => step.profile ? member.profile === step.profile : role && String(member.role ?? "").toLowerCase() === role);
    return fits.length === 1 ? fits[0].name : step.role || step.profile || step.id;
  }

  // parsedObject reads a JSON object, or an empty one from anything else.
  function parsedObject(text) {
    try {
      return Object(JSON.parse(text || "{}"));
    } catch {
      return {};
    }
  }

  function firstSentence(text, max = 160) {
    return firstLine(String(text ?? "").replace(/([.!?])\s[\s\S]*$/, "$1"), max);
  }

  // foldRuns keeps the last rounds of a long story and says how many came before.
  function foldRuns(runs, keep = 2) {
    const rounds = [...new Set(runs.map((run) => run.round))];
    const shown = new Set(rounds.slice(-keep));
    return { hidden: rounds.length - shown.size, runs: runs.filter((run) => shown.has(run.round)) };
  }

  // taskOutcome says in one word how a task stands, for the person who looks at a list of them.
  function taskOutcome(task, { needs, ready } = {}) {
    if (ready?.has(task.id)) return "to_deliver";
    if (needs?.has(task.id)) return "needs_you";
    if (["running", "cancelling", "waiting"].includes(task.status)) return "working";
    if (["queued", "ready"].includes(task.status)) return "queued";
    if (task.status === "succeeded") return task.integration?.state === "delivered" ? "delivered" : "done";
    if (task.status === "interrupted") return "failed";
    return ["paused", "awaiting_approval", "rejected", "failed", "cancelled"].includes(task.status) ? { awaiting_approval: "needs_you" }[task.status] ?? task.status : "done";
  }

  const flightFailures = new Set(["failed", "interrupted", "delivery_failed"]);
  const flightResults = new Set(["done", "to_deliver", "delivered"]);
  const hourMs = 3600000;

  function flightCounts(rows) {
    const counts = { done: 0, failed: 0, paused: 0, needs_you: 0, delivery_failed: 0, approved: 0 };
    for (const { outcome, approved } of rows) {
      const kind = flightResults.has(outcome) ? "done" : outcome;
      counts[kind] += 1;
      if (approved) counts.approved += 1;
    }
    return counts;
  }

  // whoWorked picks the latest significant state for each known task. Keep the event's
  // time, even when the inbox arrives later or someone marks a failure as handled.
  function whoWorked({ tasks = [], eventsByTask, ready, nowMs }) {
    const rows = [];
    for (const task of tasks) {
      const events = eventsOf(eventsByTask, task.id);
      let outcome, event;
      if (task.status === "succeeded") {
        const sent = events.findLast(({ kind }) => kind === "delivered" || kind === "delivery_failed");
        const integration = task.integration;
        const current = ["failed", "delivered"].includes(integration?.state) && eventTime(integration) !== null &&
          (eventTime(sent) === null || eventTime(integration) >= eventTime(sent));
        outcome = current ? integration.state === "failed" ? "delivery_failed" : "delivered"
          : sent?.kind === "delivery_failed" ? "delivery_failed" : sent?.kind === "delivered" ? "delivered" : taskOutcome(task, { ready });
        event = (current ? integration : sent) ??
          events.findLast(({ kind }) => kind === "succeeded");
      } else {
        if (flightFailures.has(task.status)) outcome = "failed";
        if (task.status === "paused" && task.reason === "provider_limit") outcome = "paused";
        if (task.status === "awaiting_approval" || waitsForOperator(task) ||
            (task.status === "waiting" && task.reason === "coordinator_budget_spent")) outcome = "needs_you";
        if (!outcome) continue;
        event = events.findLast(({ kind }) => kind === task.status);
      }
      const at = eventTime(event);
      if (at === null || at > nowMs) continue;
      const auto = events.findLast(({ kind, data }) => kind === "approval_auto" && data?.outcome === "approve");
      const approval = events.findLast(({ kind }) => kind === "approval_approved");
      const approved = flightResults.has(outcome) && (approval
        ? approval.data?.actor?.kind === "auto" || String(approval.data?.reason ?? "").startsWith("auto:")
        : !!auto);
      rows.push({
        task, title: taskTitle(task), outcome, at, seq: event.seq ?? task.seq ?? 0, approved,
        failedBefore: flightResults.has(outcome) && events.some((prior) => flightFailures.has(prior.kind) &&
          (event.seq != null ? prior.seq < event.seq : eventTime(prior) !== null && eventTime(prior) < at)),
        reason: event.data?.reason || event.reason || task.reason || "",
        into: event.data?.into || task.integration?.into || "",
        conflicts: event.data?.conflicts ?? task.integration?.conflicts,
      });
    }
    rows.sort((a, b) => b.at - a.at || b.seq - a.seq);
    // A recovery or a delivered conflict resolution absorbs the earlier failure.
    const solved = new Map();
    const matching = new Map();
    const signature = (task) => JSON.stringify([task.workflow, task.project, task.parent_id || "", task.base_task_id || "",
      task.acceptance || "", Object.entries(task.inputs ?? {}).sort(([a], [b]) => a.localeCompare(b))]);
    for (const row of rows) {
      if (!flightResults.has(row.outcome)) continue;
      const { task } = row;
      const events = eventsOf(eventsByTask, task.id);
      const previous = (isRetry(task) ? task.parent_id : null) ||
        (row.outcome === "delivered" ? resolvedTask(task, events) : "");
      if (previous && !solved.has(previous)) solved.set(previous, row);
      const key = signature(task);
      if (!matching.has(key)) matching.set(key, []);
      matching.get(key).push(row);
    }
    return rows.filter((row) => {
      if (!flightFailures.has(row.outcome)) return true;
      const result = solved.get(row.task.id) ?? (row.task.superseded &&
        matching.get(signature(row.task))?.find(({ task }) => task.seq > row.task.seq));
      if (!result || result.at < row.at) return true;
      result.failedBefore = true;
      return false;
    });
  }

  // Local calendar days label the stretches, including on a 23- or 25-hour day.
  function flightDay(at, nowMs) {
    const date = new Date(at);
    const today = new Date(nowMs);
    if (date.toDateString() === today.toDateString()) return "today";
    today.setDate(today.getDate() - 1);
    return date.toDateString() === today.toDateString() ? "yesterday" : "date";
  }

  function flightHour(at) {
    const date = new Date(at);
    return at - (date.getMinutes() * 60000 + date.getSeconds() * 1000 + date.getMilliseconds());
  }

  function flightLog(input, hours) {
    const { nowMs, eventsByTask, workflows, members } = input;
    const history = whoWorked(input);
    const from = nowMs - hours * hourMs;
    const rows = history.filter(({ at }) => at >= from);
    const counts = flightCounts(rows);
    const working = [...memberActivity(input)].filter(([, activity]) => activity.state === "working");
    // One or two older rows are shorter in full than behind a stretch.
    const detailed = rows.length > 8 ? 6 : rows.length;
    const recent = rows.slice(0, detailed);
    const last = rows.length ? null : history[0] ?? null;
    const stretches = [];
    const buckets = new Map();
    for (const row of rows.slice(detailed)) {
      const hour = flightHour(row.at);
      if (!buckets.has(hour)) buckets.set(hour, []);
      buckets.get(hour).push(row);
    }
    if (buckets.size) {
      const first = Math.max(buckets.keys().next().value, flightHour(flightHour(recent.at(-1).at) - 1));
      for (let hour = first; hour >= flightHour(from); hour = flightHour(hour - 1)) {
        const bucket = buckets.get(hour) ?? [];
        // A quiet stretch only says something over a whole day.
        if (!bucket.length && hours < 24) continue;
        const day = new Date(hour).toDateString();
        const stretch = stretches.at(-1);
        if (stretch?.day === day && !!stretch.rows.length === !!bucket.length) {
          stretch.hours.push(hour);
          stretch.rows.push(...bucket);
        } else {
          stretches.push({ day, hours: [hour], rows: [...bucket] });
        }
      }
    }
    for (const stretch of stretches) stretch.counts = flightCounts(stretch.rows);
    for (const row of rows.length ? rows : last ? [last] : []) {
      const events = eventsOf(eventsByTask, row.task.id);
      const worked = new Map();
      for (const run of taskRuns({ task: row.task, events, workflows, members, nowMs })) {
        if (run.kind === "member" && run.who && run.start !== null) worked.set(run.who, (worked.get(run.who) ?? 0) + run.ms);
      }
      row.worked = [...worked];
    }
    return { counts, working, recent, stretches, last };
  }

  // taskStepStart is when the current step began: the last boundary event of the task.
  function taskStepStart(events) {
    const boundaries = new Set(["running", "step_completed", "fix_attempt_started", "fix_attempt_completed", "step_continued",
      "approval_approved", "approval_changes_requested"]);
    let latest = null;
    let seq = -1;
    for (const event of events ?? []) {
      const time = eventTime(event);
      if (boundaries.has(event.kind) && time !== null && event.seq > seq) { latest = time; seq = event.seq; }
    }
    return latest;
  }

  // awaitingSince is when the task last asked for approval, or null when the feed has not shown it.
  function awaitingSince(events) {
    let latest = null;
    let seq = -1;
    for (const event of events ?? []) {
      const time = eventTime(event);
      if (event.kind === "awaiting_approval" && time !== null && event.seq > seq) { latest = time; seq = event.seq; }
    }
    return latest;
  }

  // cockpitLanes derives one lane per running task from its step profile. Real member
  // queues arrive with the team load endpoint; until then this is what the data supports.
  function cockpitLanes({ tasks, eventsByTask, workflows, members, nowMs }) {
    const lanes = [];
    for (const task of tasks ?? []) {
      if (task.status !== "running" && task.status !== "cancelling") continue;
      const events = eventsByTask?.get ? eventsByTask.get(task.id) : eventsByTask?.[task.id];
      const steps = expandSteps(workflowSteps(workflows, task.workflow));
      const since = taskStepStart(events);
      const budget = stepBudgetMs(task, task.step, workflows);
      const position = stepPosition(workflowSteps(workflows, task.workflow), task.step, takenPaths({ events }));
      const elapsed = since === null ? null : Math.max(0, nowMs - since);
      const step = Math.min(task.step, Math.max(steps.length - 1, 0));
      lanes.push({
        taskId: task.id, title: taskTitle(task), project: task.project,
        profile: profileAt(task, task.step, workflows, members), member: memberAt(task, step, events, workflows, members),
        stepId: steps[task.step]?.id ?? null, stepType: steps[task.step]?.type ?? null,
        // Without the workflow, the counter of the daemon is all there is.
        stepNumber: steps.length ? position.n : task.step + 1, stepTotal: position.total || null,
        // Past its last step, the daemon saves the work and closes the task.
        finishing: position.past,
        elapsedMs: elapsed, budgetMs: budget,
        overBudget: elapsed !== null && budget !== null && elapsed > budget,
      });
    }
    return lanes;
  }

  // memberActivity says what each roster member is doing now, for the Team cards.
  // The owner of a task's current step is, in order: the member whose running list
  // holds the task, the member a member_assigned event named for that step, or the
  // only member on the step's profile. A member shows its most urgent task: working,
  // then paused by quota, then coordinating (a waiting coordinator holds no slot).
  // With none it is queued when tasks wait for it, else idle. A task that waits for the
  // person keeps nobody busy: waitingByMember tells whose work it is.
  function memberActivity({ members, tasks, workflows, eventsByTask, nowMs }) {
    const roster = members ?? [];
    const rank = { working: 3, paused: 2, coordinating: 1 };
    const stateOf = { running: "working", cancelling: "working", paused: "paused", waiting: "coordinating" };
    const byName = new Map(roster.map((member) => [member.name, []]));
    const byProfile = new Map();
    for (const member of roster) {
      if (!byProfile.has(member.profile)) byProfile.set(member.profile, []);
      byProfile.get(member.profile).push(member.name);
    }
    for (const task of tasks ?? []) {
      // A task that waits for the person has no member working on it.
      // Nor has one that waits for the tasks that a workflow step sent.
      const sends = ["workflow", "parallel"].includes(expandSteps(workflowSteps(workflows, task.workflow))[task.step]?.type);
      const state = task.status === "waiting" && (sends || task.reason === "coordinator_budget_spent") ? null : stateOf[taskStatus(task)];
      if (!state) continue;
      let owner = roster.find((member) => (member.running ?? []).includes(task.id))?.name ?? null;
      if (!owner) {
        const owns = (event) => event.kind === "member_assigned" && event.step === task.step && byName.has(event.data?.member);
        owner = eventsOf(eventsByTask, task.id).filter(owns).reduce((last, event) => !last || event.seq > last.seq ? event : last, null)?.data.member ?? null;
      }
      if (!owner) {
        const names = byProfile.get(profileAt(task, task.step, workflows)) ?? [];
        if (names.length === 1) owner = names[0];
      }
      if (owner) byName.get(owner).push({ task, state });
    }
    const result = new Map();
    for (const member of roster) {
      const items = byName.get(member.name).sort((a, b) => (rank[b.state] - rank[a.state]) || ((a.task.seq ?? 0) - (b.task.seq ?? 0)));
      const queued = (member.queued ?? []).length;
      const top = items[0];
      if (!top) {
        result.set(member.name, { state: queued > 0 ? "queued" : "idle", queued, others: 0 });
        continue;
      }
      const task = top.task;
      const steps = expandSteps(workflowSteps(workflows, task.workflow));
      const position = stepPosition(workflowSteps(workflows, task.workflow), task.step, takenPaths({ events: eventsOf(eventsByTask, task.id) }));
      const since = top.state === "working" ? taskStepStart(eventsOf(eventsByTask, task.id)) : null;
      result.set(member.name, {
        state: top.state, taskId: task.id, title: taskTitle(task),
        stepNumber: position.n ?? task.step + 1,
        stepTotal: steps.length > task.step && position.n !== null ? position.total : null,
        elapsedMs: since === null ? null : Math.max(0, nowMs - since),
        resumeAt: top.state === "paused" ? task.resume_at ?? null : null,
        queued, others: items.length - 1,
      });
    }
    return result;
  }

  // quotaOrder puts the most limited provider first.
  function quotaOrder(gauges) {
    const used = (row) => Math.max(0, ...row.windows.map((window) => window.percent ?? 0));
    return gauges.toSorted((a, b) => b.level - a.level || used(b) - used(a));
  }

  function compactQuotaWindows(windows) {
    const ranked = windows.filter(({ percent }) => percent != null)
      .sort((a, b) => b.percent - a.percent || a.minutes - b.minutes);
    return ranked.slice(0, ranked[1]?.percent >= 75 ? 2 : 1);
  }

  // A reset invalidates the percentage. Only the provider can supply a new one.
  function quotaWindow(window, nowMs, old) {
    const at = Date.parse(window.resets_at);
    const expired = at <= nowMs;
    const percent = expired ? null : window.used_percent;
    const level = old || expired ? 0 : percent >= 100 ? 3 : percent >= 90 ? 2 : percent >= 75 ? 1 : 0;
    return { group: window.group, minutes: window.minutes, at, percent, expired, level };
  }

  function providerGauges({ report, limits, members, nowMs }) {
    const rows = [];
    for (const id of ["claude", "codex", "antigravity"]) {
      const provider = report?.providers?.find((entry) => entry.id === id);
      const reading = limits?.providers?.find((entry) => entry.id === id);
      const users = (members ?? []).filter((member) => memberProviders(member).some((entry) => entry.adapter === id));
      if (provider?.installed === false || reading?.state === "not_installed") continue;
      const installed = provider?.installed === true || Boolean(reading);
      if (!users.length && !installed) continue;
      const state = reading?.state ?? (limits ? "unreadable" : "pending");
      const read = Date.parse(reading?.read_at);
      const old = state === "unreadable" || !Number.isFinite(read) || nowMs - read > 900000;
      const windows = ["ok", "unreadable"].includes(state)
        ? (reading?.windows ?? []).map((window) => quotaWindow(window, nowMs, old)) : [];
      const refusedUntil = Date.parse(provider?.quota?.renews_at);
      const refused = provider?.quota?.state === "exhausted" && !(refusedUntil <= nowMs);
      const level = refused ? 3 : Math.max(0, ...windows.map((window) => window.level));
      const renewsAt = refused ? refusedUntil : windows.filter((window) => window.level === 3 && window.at > nowMs)
        .sort((a, b) => a.at - b.at)[0]?.at;
      const models = new Map();
      for (const member of users) {
        const configured = memberProviders(member).filter(({ adapter }) => adapter === id).map(({ model }) => model);
        if (member.adapter === id) configured.push(...(member.models ?? []));
        for (const model of new Set(configured)) {
          if (!models.has(model)) models.set(model, []);
          models.get(model).push(member.name);
        }
      }
      rows.push({ id, installed, signedIn: provider?.auth === "signed_in" || state === "ok", members: users.map((member) => member.name),
        users, models, state: state === "pending" && provider?.auth === "signed_out" ? "signed_out" : state, windows, read, old, level,
        plan: reading?.plan, exhausted: level === 3, renewsAt });
    }
    for (const row of rows) {
      row.stops = [];
      if (!row.exhausted) continue;
      for (const member of row.users) {
        if (member.adapter !== row.id) continue;
        const alternative = member.alternates?.find(({ adapter }) => rows.some((other) =>
          other.id === adapter && other.state === "ok" && !other.exhausted && !other.old));
        if (!alternative && (!member.alternates?.length || member.alternates.every(({ adapter }) => {
          const other = rows.find((entry) => entry.id === adapter);
          return report?.providers?.some((entry) => entry.id === adapter && entry.installed === false)
            || other?.exhausted || other?.state === "signed_out";
        }))) row.stops.push(member.name);
      }
    }
    return rows;
  }

  function providerState(row, nowMs) {
    const at = typeof row.renewsAt === "number" ? row.renewsAt : Date.parse(row.renewsAt);
    if (row.exhausted) return { key: at > nowMs ? "providers.out_until" : "providers.out", tone: "red", at };
    if (row.level) return { key: "quota.low", tone: "amber" };
    if (row.state === "signed_out") return { key: "providers.signed_out", tone: "neutral" };
    const available = row.state === "ok" && !row.old && row.windows.some(({ percent }) => percent != null);
    return { key: available ? "providers.available" : "providers.limits_unknown", tone: "neutral" };
  }

  const providerPeriods = [1, 7, 30];

  function providerDays(period, nowMs) {
    const count = providerPeriods.includes(period) ? period : 1;
    const today = Date.parse(new Date(nowMs).toISOString().slice(0, 10));
    return Array.from({ length: count }, (_, index) => new Date(today - (count - index - 1) * 86400000).toISOString().slice(0, 10));
  }

  function providerTokenCount(rows) {
    let value = null;
    let partial = false;
    for (const row of rows) {
      const inputMissing = row.unknown_attempts ?? 0;
      const outputMissing = row.unknown_output_attempts ?? inputMissing;
      if (row.attempts > inputMissing || row.attempts > outputMissing) value = (value ?? 0) + row.tokens_in + row.tokens_out;
      partial ||= inputMissing > 0 || outputMissing > 0;
    }
    return { value, partial };
  }

  function providerUsage(report, period, nowMs) {
    const days = providerDays(period, nowMs);
    const supported = Array.isArray(report?.models);
    const rows = (supported ? report.models : report?.totals ?? []).filter(({ day }) => days.includes(day));
    const today = rows.filter(({ day }) => day === days.at(-1));
    return { supported, rows, days, today: providerTokenCount(today), total: providerTokenCount(rows) };
  }

  function providerModels(rows, configured) {
    const byModel = new Map();
    for (const row of rows) {
      if (!byModel.has(row.model)) byModel.set(row.model, []);
      byModel.get(row.model).push(row);
    }
    const total = providerTokenCount(rows).value;
    const models = [...byModel].map(([model, runs]) => {
      const members = [...new Set([...(configured.get(model) ?? []), ...runs.flatMap((row) => row.members ?? [])])].sort();
      const attempts = runs.reduce((sum, row) => sum + row.attempts, 0);
      const metric = (field, missing, get = (row) => row[field]) => {
        const known = runs.filter((row) => (row[missing] ?? 0) < row.attempts);
        return {
          value: known.length ? known.reduce((sum, row) => sum + get(row), 0) : null,
          partial: runs.some((row) => row[missing] > 0),
        };
      };
      const tokens = providerTokenCount(runs);
      const fresh = metric("tokens_in", "unknown_cache_attempts", (row) => row.tokens_in - row.tokens_cached);
      // The fresh split is only exact when both sides were reported for every run.
      if (fresh.partial || runs.some((row) => row.unknown_attempts)) fresh.value = null;
      return {
        model, members, attempts, tokens, fresh,
        cached: metric("tokens_cached", "unknown_cache_attempts"),
        out: metric("tokens_out", "unknown_output_attempts"),
        cost: metric("cost_micro_usd", "unknown_cost_attempts"),
        share: total > 0 && tokens.value != null ? tokens.value / total * 100 : null,
      };
    }).sort((a, b) => (b.tokens.value ?? -1) - (a.tokens.value ?? -1) || a.model.localeCompare(b.model));
    return { models, unused: [...configured].filter(([model]) => !byModel.has(model)) };
  }

  function cockpitSectionOpen(saved, defaultOpen) {
    return saved === "open" || (saved !== "closed" && defaultOpen);
  }

  function hiddenProviderStatus(rows) {
    return quotaOrder(rows).find(({ exhausted }) => exhausted) ?? null;
  }

  // readyIds is the set of the finished tasks whose work waits for a delivery.
  function readyIds(inbox) {
    return new Set((inbox?.ready ?? []).map((item) => item.task_id));
  }

  // canHandle is true for a task that ended without success, or whose delivery failed, and that
  // nobody has marked handled yet.
  function canHandle(task) {
    if (!task) return false;
    return (["failed", "interrupted", "cancelled"].includes(task.status) && !isClosed(task)) || task.integration?.state === "failed";
  }

  // loginCommand is the command that signs in to the provider of the last step that ran.
  function loginCommand(steps, report) {
    const provider = steps?.at(-1)?.provider;
    return report?.providers?.find((item) => item.id === provider)?.login_command ?? "";
  }

  // canRetry is true for a task that ended without its work and that no newer one replaced.
  // A branch starts again only with its task.
  function canRetry(task) {
    return !task?.resolves && !branchOf(task) && ["failed", "rejected", "cancelled"].includes(task?.status) && !task.superseded;
  }

  // boundedText trims what a person typed and counts its bytes, the unit of the daemon's limits.
  function boundedText(text, max) {
    const value = String(text ?? "").trim();
    const bytes = new TextEncoder().encode(value).length;
    return { value, bytes, max, over: bytes > max };
  }

  // approvalKind names why an approval needs a person: a rails block, a judge that asked
  // for one, or the plain review the policy calls for.
  function approvalKind(item) {
    if (item.reason === "rail_blocked") return "rail_blocked";
    if (item.risk?.codes?.includes("judge_needs_human")) return "needs_human";
    return "approval";
  }

  const INBOX_KINDS = new Set(["ready", "failed", "interrupted", "approval", "coordinator", "rail_blocked", "needs_human", "budget", "autonomy_paused", "delivery", "trigger"]);

  // integrationView says where the work of a succeeded task stands and, while a person can
  // deliver it, into which branch. protectedKey explains a protected branch, whose name the
  // person must type. It is null for a task without work or without its detail.
  function integrationView(task) {
    const state = task?.integration;
    if (!task?.delivery || !state) return null;
    const branch = state.into ?? "";
    if (state.state === "delivered") {
      return { textKey: "deliver.delivered", params: { branch, commit: (state.commit ?? "").slice(0, 7) }, branchDeleted: !state.keep_branch };
    }
    if (state.state === "running") return { textKey: "deliver.running", params: { branch } };
    const protectedKey = state.protected ? (state.untested ? "deliver.protected_untested" : "deliver.protected") : null;
    if (state.state !== "failed") return { into: branch, protectedKey };
    const failed = { into: branch, protectedKey, method: state.method, keepBranch: state.keep_branch };
    const files = (state.conflicts ?? []).join(", ");
    return files
      ? { ...failed, textKey: "deliver.conflict", params: { files, branch, work: task.delivery.branch } }
      : { ...failed, textKey: "deliver.failed", params: { reason: state.reason ?? "" } };
  }

  // deliverRequest is the delivery the pilot confirmed, or null until typed is exactly the
  // name of a protected branch.
  function deliverRequest(view, typed) {
    const request = { into: view.into, method: view.method, keep_branch: view.keepBranch };
    if (!view.protectedKey) return request;
    return typed === view.into ? { ...request, confirm_protected: typed } : null;
  }

  function inboxAlertKind(item) {
    if (item.kind === "failure") return item.status === "interrupted" ? "interrupted" : "failed";
    // A paused item's reason is a code; the alert kind says it in words.
    if (item.kind === "paused") return operatorPauses.has(item.reason) || ["rail_blocked", "needs_human"].includes(item.reason) ? item.reason : "quota";
    if (item.kind === "approval") return approvalKind(item);
    return INBOX_KINDS.has(item.kind) ? item.kind : "other";
  }

  // pendingApprovals lists tasks waiting for a decision, oldest wait first. A task whose
  // wait the feed has not shown yet sorts after the known ones, in snapshot order.
  function pendingApprovals({ tasks, approvals, eventsByTask, nowMs }) {
    const byTask = new Map((tasks ?? []).map((task) => [task.id, task]));
    const rows = [];
    for (const approval of approvals ?? []) {
      if (approval.state !== "pending" || !byTask.has(approval.task_id)) continue;
      const events = eventsByTask?.get ? eventsByTask.get(approval.task_id) : eventsByTask?.[approval.task_id];
      const since = awaitingSince(events);
      rows.push({ task: byTask.get(approval.task_id), approval, since, ageMs: since === null ? null : Math.max(0, nowMs - since), order: rows.length });
    }
    return rows.sort((a, b) => (a.since === null) - (b.since === null) || (a.since ?? 0) - (b.since ?? 0) || a.order - b.order);
  }

  // tailLines keeps the last `count` lines of a log and says whether anything was cut.
  function tailLines(text, count = 20) {
    const lines = String(text ?? "").replace(/\s+$/, "").split("\n");
    if (lines.length === 1 && lines[0] === "") return { text: "", total: 0, cut: false };
    return { text: lines.slice(-count).join("\n"), total: lines.length, cut: lines.length > count };
  }

  // Failure reasons that the daemon words for its log, as the window says them.
  const FAILURES = [
    ["rails_left_nothing", /^no_changes: nothing is left without what the rails block; step ([^;\s]+)/],
    ["no_changes", /^no_changes: .*?; step ([^;\s]+)/],
    ["read_only_changed", /^read_only_changed: step (\S+) changed files with read-only access: (?<files>.+)$/],
    ["nothing_to_deliver", /^no changes to deliver$/],
    ["changed_after_review", /^workspace changed after the last reviewed step/],
    ["incomplete", /^incomplete: step (\S+) is still incomplete/],
    ["check_out_of_scope", /^check_failed_out_of_scope: step ([^;\s]+)/],
    ["check_failed", /^check_failed: step (\S+) failed with exit status -?\d+/],
    ["report", /^handoff (?:invalid|exceeds)/],
    ["setup", /^setup_failed: .+ failed with exit status -?\d+/],
    ["project_missing", /^the project folder is not there/],
    ["project_not_allowed", /^the daemon is not allowed to read the project folder/],
    ["project_no_repository", /^the project folder is not a Git repository/],
    ["project_empty", /^the project has no commit yet/],
    ["project_no_branch", /^the project has no branch /],
    ["workspace_gone", /^the workspace of the task is gone/],
    ["killed", /^the daemon was killed \d+ times during this step/],
    ["delivery_conflict", /^the merge into .+ has conflicts$/],
    ["delivery_check", /^.+ failed on the merged work with exit status -?\d+/],
    ["delivery_moved", /^branch .+ moved \d+ times during the delivery/],
    ["delivery_uncommitted", /^branch .+ is checked out in .+ with uncommitted changes/],
    ["delivery_stopped", /^the daemon stopped (?:before the delivery finished|\d+ times during this delivery)/],
    ["send_paused", /^waiting to resume sending work$/],
    ["send_waiting", /^waiting for workflow tasks /],
    ["send_failed", /^sent_task_failed: (?<failed>\d+) of (?<total>\d+) tasks failed/],
    ["branch_conflict", /^branch_conflict: (?<first>\S+) \([^)]*\) and (?<second>\S+) \([^)]*\) changed (?<files>.+); branch work: (?<works>.+)$/],
    ["branch_blocked", /^the workspace changed since the works started: (?!it has only)(?<files>.+)$/],
    ["branch_submodule", /^the works change the submodule (?<file>.+), which cannot be combined$/],
    ["partial_work_retained", /^preserve failed workspace: unable to save partial work; partial work is still in the workspace,/],
    ["step", /^step (\S+) failed with exit status -?\d+/],
  ];

  // failureReason is the code and params of a reason that the window can word, or null for one it does
  // not know. What the provider said, on the lines after the first, is worth more than a code.
  function failureReason(reason) {
    const [head, ...rest] = String(reason ?? "").split("\n");
    for (const [code, pattern] of FAILURES) {
      const match = pattern.exec(head);
      if (!match) continue;
      if (code === "partial_work_retained") return { code, params: { reason: rest.join("\n") } };
      const why = code === "step" ? rest.join(" ").trim() : "";
      const params = { step: match[1] ?? "", why, ...match.groups };
      // The daemon names each branch and, in brackets, the Git branch that keeps its work.
      for (const key of ["first", "second"]) if (params[key]) params[key] = inputLabel(params[key]);
      if (params.works) params.works = params.works.replace(/(\S+) \(([^)]*)\)/g, "$2");
      return { code: why ? `${code}_because` : code, params };
    }
    return null;
  }

  // ERROR_LINES match a line that says by itself what is wrong: one that starts with its place, such as
  // `./greet.go:7:6: message` or `app.ts(3,1): message`, or with the word error, such as `TypeError: message`.
  const ERROR_LINES = [
    /^\s*\S*\.[a-z]\w*(?::\d+(?::\d+)?|\(\d+(?:,\d+)?\)):(?!\s*(?:(?:\w*warning|note|info)\s*:|\d+:))\s*\S/i,
    /^\s*(?:\S+:\s+)?(?:\w*(?:error|exception)|fatal|panic)(?:\[\w+\]|\s+\w+)?:\s*\S/i,
  ];

  // checkErrorLine is the first line of the output in a check_failed reason that says what is wrong, or ""
  // when none does: a guess would mislead more than no line.
  function checkErrorLine(reason) {
    const start = reason.indexOf("\n");
    if (start < 0) return "";
    const output = reason.slice(start + 1);
    // The excerpt can contain both the failure lines and the end of the output in that order.
    // The daemon puts "…" where it cuts a line.
    const line = output.replace(/\x1b\[[\d;]*m/g, "").split("\n")
      .find((part) => !part.startsWith("…") && !part.endsWith("…") && ERROR_LINES.some((pattern) => pattern.test(part)));
    return firstLine(line?.trim());
  }

  // checkFailure gives the short reason of a failed check, and the line of its output that explains it
  // when no test has a name.
  function checkFailure(reason) {
    const text = String(reason ?? "");
    if (!/^(?:check_failed(?:_out_of_scope|_timeout)?(?=[:\s]|$)|(?:step \S+: )?checks? (?:failed|timed out)\b)/.test(text)) return null;
    const tests = [...new Set(Array.from(text.matchAll(/(?:^|\n\s*|checks? failed:\s*)--- FAIL: (\S+)/g), (match) => match[1]))];
    if (!tests.length) return { key: "cockpit.why.check", line: checkErrorLine(text) };
    return { key: tests.length === 1 ? "cockpit.why.test" : "cockpit.why.tests", params: { tests } };
  }

  // approvalReviewer names the assigned judge from the round that reached this approval.
  function approvalReviewer(task, approval, workflows, events) {
    if (!task || !approval) return "";
    const steps = expandSteps(workflowSteps(workflows, task.workflow));
    const gate = approval.step ?? task.step;
    const judge = steps[gate]?.judge;
    const waiting = events.findLastIndex(({ kind, step }) => kind === "awaiting_approval" && step === gate);
    const prior = waiting < 0 ? events : events.slice(0, waiting);
    const completed = prior.findLast(({ kind, step }) => kind === "step_completed" && step < gate &&
      (judge ? steps[step]?.id === judge : /review/i.test(`${steps[step]?.id ?? ""} ${steps[step]?.role ?? ""}`)));
    if (!completed) return "";
    return prior.findLast(({ kind, step, data, seq }) => kind === "member_assigned" && step === completed.step &&
      data?.member && (seq == null || completed.seq == null || seq < completed.seq))?.data.member ?? "";
  }

  // failedLines is the text between the headings "Lines that report a failure:" and "End of the output:"
  // of a check_failed reason, or "" when the reason has no such lines. The daemon words the headings, so
  // they are never shown.
  function failedLines(reason) {
    const [head, heading, ...rest] = String(reason ?? "").split("\n");
    if (!/^check_failed: step \S+ failed with exit status -?\d+/.test(head) || heading !== "Lines that report a failure:") return "";
    const end = rest.indexOf("End of the output:");
    return (end < 0 ? rest : rest.slice(0, end)).join("\n").trim();
  }

  // firstLine is the one-line reason shown by default; the rest stays behind "Show log".
  function firstLine(text, max = 200) {
    const line = String(text ?? "").split("\n").find((part) => part.trim()) ?? "";
    return line.length > max ? `${line.slice(0, max - 1)}…` : line.trim();
  }

  const BRIEF_KEYS = ["brief", "request", "issue", "task", "summary", "description", "prompt", "goal"];

  // inputLabel turns an input key such as board_id into "Board id" when the catalog has no name for it.
  function inputLabel(key) {
    const text = String(key ?? "").replace(/[_-]+/g, " ").trim();
    return text ? text[0].toUpperCase() + text.slice(1) : "";
  }

  // sortInputs puts the brief first, then the rest by name.
  function sortInputs(entries) {
    const rank = (key) => { const i = BRIEF_KEYS.indexOf(key); return i < 0 ? BRIEF_KEYS.length : i; };
    return [...entries].sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b));
  }

  // briefInput names the one text input an "Ask the team" brief fills, or null when the
  // workflow also needs other required inputs that a single brief cannot supply.
  function briefInput(inputs) {
    const entries = Object.entries(inputs ?? {});
    const strings = entries.filter(([, schema]) => schema.type === "string" && !(schema.enum?.length));
    const key = BRIEF_KEYS.find((name) => strings.some(([n]) => n === name))
      ?? strings.find(([, schema]) => schema.required)?.[0]
      ?? strings[0]?.[0];
    if (!key) return null;
    return entries.some(([name, schema]) => name !== key && schema.required) ? null : key;
  }

  // coordinatorFlow finds the workflow that takes a brief for the team: its first agent step
  // runs a member or profile with the coordinator role, or its name matches a coordinator's.
  // A coordinator that cannot launch tasks has nobody to pass the brief on to.
  function coordinatorFlow(workflows, members) {
    const coordinators = (members ?? []).filter((member) => String(member.role ?? "").toLowerCase() === "coordinator"
      && member.tools?.includes("task.submit"));
    if (!coordinators.length) return null;
    const names = new Set(coordinators.flatMap((member) => [member.name, member.profile]).filter(Boolean));
    const ids = Object.keys(workflows ?? {}).sort();
    const pick = (id) => {
      const input = briefInput(workflows[id].inputs);
      return input === null ? null : { workflow: id, input };
    };
    for (const id of ids) {
      const first = (workflows[id].steps ?? []).find((step) => step.type === "agent");
      const byRole = String(first?.role ?? "").toLowerCase() === "coordinator";
      if (first && (byRole || names.has(first.profile) || names.has(first.member))) {
        const found = pick(id);
        if (found) return found;
      }
    }
    for (const id of ids) {
      if ([...names].some((name) => id.toLowerCase().includes(String(name).toLowerCase()))) {
        const found = pick(id);
        if (found) return found;
      }
    }
    return null;
  }

  // usageBreakdown groups the loaded usage report per member (profile) and per workflow.
  function usageBreakdown(report, tasks, members) {
    const memberOf = new Map((members ?? []).map((member) => [member.profile, member.name]));
    const workflowOf = new Map((tasks ?? []).map((task) => [task.id, task.workflow]));
    const add = (map, key, tokensIn, tokensOut, attempts) => {
      const row = map.get(key) ?? { key, attempts: 0, tokens_in: null, tokens_out: null };
      row.attempts += attempts;
      if (tokensIn != null) row.tokens_in = (row.tokens_in ?? 0) + tokensIn;
      if (tokensOut != null) row.tokens_out = (row.tokens_out ?? 0) + tokensOut;
      map.set(key, row);
    };
    const profiles = new Map();
    for (const row of report?.totals ?? []) {
      const known = row.attempts > row.unknown_attempts;
      add(profiles, memberOf.get(row.profile) ?? row.profile ?? "—", known ? row.tokens_in : null, known ? row.tokens_out : null, row.attempts);
    }
    const flows = new Map();
    for (const attempt of report?.attempts ?? []) add(flows, workflowOf.get(attempt.task_id) ?? "—", attempt.tokens_in, attempt.tokens_out, 1);
    const sorted = (map) => [...map.values()].sort((a, b) => (b.tokens_in + b.tokens_out) - (a.tokens_in + a.tokens_out) || a.key.localeCompare(b.key));
    return { members: sorted(profiles), workflows: sorted(flows) };
  }

  // notifySwitches lists the notification kinds the settings drawer can turn off.
  const notifySwitches = ["approval", "failure", "pause", "mission"];

  // notifyPrefs reads the stored switches. A kind is on unless it was turned off,
  // so a missing or damaged value leaves every notification on.
  function notifyPrefs(stored) {
    let saved = null;
    try {
      saved = JSON.parse(stored);
    } catch {
      // A damaged value counts as nothing stored.
    }
    return Object.fromEntries(notifySwitches.map((kind) => [kind, saved?.[kind] !== false]));
  }

  // ---- Map of a flow -----------------------------------------------------------
  // flowTree reads the steps of a workflow as a tree: those of the configuration, those of the
  // editor (paths with their own steps) or the flat list of the snapshot (steps that say what they are in).
  // The branches of a parallel step are paths that a task takes together, so nothing ends the line in them.
  function flowTree(steps) {
    const list = Array.isArray(steps) ? steps : [];
    const node = (step, stepsOf) => ({
      id: step.id, key: step.uid ?? step.id, type: step.type ?? "agent", check: step.check === true, step,
      ...(step.type === "parallel" && { together: true, paths: (step.branches ?? []).map((path) => ({ key: path.uid ?? `${step.id}/${path.name}`, name: path.name, path, finish: false, steps: flowTree(path.steps) })) }),
      ...((step.paths || step.type === "decision") && { paths: [
        ...(step.paths ?? []), ...(step.uid || (step.paths ?? []).some((path) => path.name === elsePath) ? [] : [{ ...step.else, name: elsePath }]),
      ].map((path) => ({ key: path.uid ?? path.name, name: path.name, path, finish: path.finish === true || path.then === "finish", steps: stepsOf(path) })) }),
    });
    const nested = (some) => (some ?? []).map((step) => node(step, (path) => nested(path.steps)));
    if (!list.some((step) => step.in?.length)) return nested(list);
    const inside = (place) => list
      .filter((step) => (step.in ?? []).length === place.length && place.every((at, i) => step.in[i].decision === at.decision && step.in[i].path === at.path))
      .map((step) => node(step, (path) => inside([...place, { decision: step.id, path: path.name }])));
    return inside([]);
  }

  // countOnRoutes counts the steps of a flowTree that matches accepts, on the route with the fewest
  // and on the one with the most. A route takes one path of each decision and every parallel branch.
  function countOnRoutes(tree, matches) {
    const plus = (a, b) => ({ min: a.min + b.min, max: a.max + b.max });
    const either = (counts) => ({ min: Math.min(...counts.map(({ min }) => min)), max: Math.max(...counts.map(({ max }) => max)) });
    // walk keeps the routes that finish the task apart from those that go on, null when none does.
    const walk = (items) => {
      let onward = { min: 0, max: 0 };
      const finished = [];
      for (const item of items) {
        if (!onward) break;
        const own = Number(matches(item.step));
        onward = plus(onward, { min: own, max: own });
        if (item.together) {
          onward = item.paths.map((path) => countOnRoutes(path.steps, matches)).reduce(plus, onward);
        } else if (item.paths) {
          const before = onward;
          const goingOn = [];
          for (const path of item.paths) {
            const inside = walk(path.steps);
            finished.push(...inside.finished.map((count) => plus(before, count)));
            if (inside.onward) (path.finish ? finished : goingOn).push(plus(before, inside.onward));
          }
          onward = goingOn.length ? either(goingOn) : null;
        }
      }
      return { onward, finished };
    };
    const { onward, finished } = walk(tree);
    return either(onward ? [...finished, onward] : finished);
  }

  // flowLayout places the map: nodes, names of the paths, and the lines between them, in pixels.
  // named leaves room for a name under the steps: "all" of them, or those of the "trunk" only.
  // text(path) gives the name of a path. states maps the ID of a step to its state in a task, and
  // taken a decision to its path; without them the map only shows the workflow.
  function flowLayout(steps, { named = "", text = (path) => path.name, states = null, taken = {} } = {}) {
    const HALF = 14, R = 14, FAN = named ? 24 : 18, CAP = 12, space = 10;
    const wide = (deep) => (named === "all" || (named && !deep));
    const col = (deep) => wide(deep) ? 104 : HALF * 2;
    const under = (deep) => wide(deep) ? 36 : 0;
    const gapOf = (deep) => wide(deep) ? 12 : 16;
    const out = { nodes: [], labels: [], edges: [], caps: [] };
    const pill = (path) => pillWidth(text(path.path));
    const sizeSeq = (seq, deep) => seq.reduce((sum, item, i) => {
      const own = size(item, deep);
      return { w: sum.w + own.w + (i ? gapOf(deep) : 0), up: Math.max(sum.up, own.up), down: Math.max(sum.down, own.down) };
    }, { w: 0, up: R, down: R });
    const size = (item, deep) => {
      if (!item.paths) return { w: col(deep), up: R, down: R + under(deep) };
      const lanes = item.paths.map((path) => {
        const inner = sizeSeq(path.steps, true);
        return { ...inner, w: FAN + pill(path) + (path.steps.length ? gapOf(true) + inner.w : 0) + FAN };
      });
      const tall = lanes.reduce((sum, lane) => sum + lane.up + lane.down, 0) + space * (lanes.length - 1);
      return { w: col(deep) + Math.max(...lanes.map((lane) => lane.w)), up: Math.max(tall / 2, R), down: Math.max(tall / 2, R + under(deep)), lanes, tall };
    };
    const line = (x1, y1, x2, y2) => {
      if (y1 === y2) return `M${x1} ${y1}H${x2}`;
      const mid = (x1 + x2) / 2;
      return `M${x1} ${y1}C${mid} ${y1} ${mid} ${y2} ${x2} ${y2}`;
    };
    const stateOf = (item) => (states ? states[item.id] ?? "pending" : "");
    const into = { done: "done", current: "active", waiting: "done", failed: "failed", pending: "pending", skipped: "skipped", "": "" };
    // draw returns where the line goes on, or null when no path goes on.
    const draw = (seq, x, y, from, off, deep) => {
      let at = from;
      for (const [i, item] of seq.entries()) {
        const own = size(item, deep);
        const cx = x + col(deep) / 2;
        const state = off ? "skipped" : stateOf(item);
        // The branches start together, and the line goes on when all of them ended.
        const begun = ["pending", "skipped", ""].includes(state) ? state : "done";
        if (at !== null) out.edges.push({ d: line(at, y, cx - HALF, y), state: into[state] });
        out.nodes.push({ id: item.id, key: item.key, type: item.type, check: item.check, step: item.step, x: cx, y, state, deep });
        at = cx + HALF;
        if (item.paths) {
          let top = y - own.tall / 2;
          const right = x + own.w;
          let goes = false;
          const chosen = taken[item.id];
          for (const [n, path] of item.paths.entries()) {
            const lane = own.lanes[n];
            const ly = top + lane.up;
            top += lane.up + lane.down + space;
            const other = off || (chosen !== undefined && chosen !== path.name);
            const mark = !states ? "" : other ? "skipped" : item.together ? begun : chosen === path.name ? "done" : "pending";
            const w = pill(path);
            const start = x + col(deep) + FAN;
            out.edges.push({ d: line(at, y, start, ly), state: mark });
            out.labels.push({ key: path.key, path: path.path, decision: item.id, x: start, y: ly, w, state: mark, last: !item.together && path.name === elsePath });
            const end = path.steps.length ? draw(path.steps, start + w + gapOf(true), ly, start + w, other, true) : start + w;
            if (path.finish) {
              out.edges.push({ d: line(end, ly, end + CAP, ly), state: mark });
              out.caps.push({ x: end + CAP, y: ly, state: mark, kind: "end" });
            } else if (end !== null) {
              goes = true;
              const next = seq[i + 1];
              const after = item.together && states && !off ? (state === "done" ? "done" : "pending") : !states || mark !== "done" ? mark : next && ["pending", undefined].includes(states[next.id]) ? "pending" : "done";
              out.edges.push({ d: `${line(end, ly, right - FAN, ly)}${line(right - FAN, ly, right, y).replace(/^M[^CH]+/, "")}`, state: after });
            }
          }
          at = goes || item.together ? right : null;
        }
        x += own.w + gapOf(deep);
      }
      return at;
    };
    const tree = flowTree(steps);
    if (!tree.length) return { ...out, width: 0, height: 0 };
    const all = sizeSeq(tree, false);
    const pad = 4, y = all.up + pad;
    const end = draw(tree, CAP + pad, y, pad + 3, false, false);
    out.caps.unshift({ x: pad + 3, y, state: states ? "done" : "", kind: "start" });
    if (end !== null) {
      const state = !states ? "" : Object.values(states).every((one) => ["done", "skipped"].includes(one)) ? "done" : "pending";
      out.edges.push({ d: line(end, y, end + CAP, y), state });
      out.caps.push({ x: end + CAP, y, state, kind: "end" });
    }
    const right = Math.max(...out.nodes.map((n) => n.x + HALF), ...out.caps.map((cap) => cap.x + 5), ...out.labels.map((l) => l.x + l.w));
    return { ...out, width: Math.ceil(right + pad), height: Math.ceil(all.up + all.down + pad * 2) };
  }

  // pillWidth is the room of the name of a path.
  function pillWidth(text) {
    return Math.min(Math.max(Math.round(text.length * 7.4) + 24, 48), 156);
  }

  // graphLayout places the graph of the editor, from top to bottom and in pixels: each step is a card of
  // that size, and the paths of a decision go side by side. So do the branches of a parallel step, or one
  // under another when they are wider than room; adds is where it takes one more. slots are the places of
  // the lines where a step fits, and last says that it is the end of a branch. loops are the lines that go
  // back, beside the steps: loopsOf(step) lists where a step sends the work back to, each with the id of an
  // earlier step.
  function graphLayout(steps, { card, text = (path) => path.name, loopsOf = () => [], room = Infinity }) {
    const HALF = card.w / 2, R = card.h / 2, GAP = 46, FAN = 40, PILL = 24, TAIL = 34, space = 28, pad = 6, bend = 10;
    // The room of the menu of a branch, of the lines beside branches that go down, and of one more branch.
    const MENU = 28, RAIL = 22, MORE = 96;
    const out = { nodes: [], labels: [], edges: [], caps: [], slots: [], loops: [], adds: [] };
    const loopWidth = (loop) => Math.round(loop.text.length * 6.4) + 34;
    // near lists the loops inside one list of steps, the shortest first: that is the order from the steps out.
    const near = (seq) => seq.flatMap((item, i) => loopsOf(item.step).flatMap((loop) => {
      const to = seq.findIndex(({ id }) => id === loop.id);
      return to >= 0 && to < i ? [{ ...loop, from: item.id, span: i - to }] : [];
    })).sort((a, b) => a.span - b.span);
    // A size is what something needs at the left and at the right of its line, and its height.
    const sizeSeq = (seq) => {
      const all = seq.reduce((sum, item, i) => {
        const own = size(item);
        return { left: Math.max(sum.left, own.left), right: Math.max(sum.right, own.right), h: sum.h + own.h + (i ? GAP : 0) };
      }, { left: 0, right: 0, h: 0 });
      return { ...all, steps: all.right, right: all.right + near(seq).reduce((sum, loop) => sum + loopWidth(loop), 0) };
    };
    const size = (item) => {
      if (!item.paths) return { left: HALF, right: HALF, h: card.h };
      const lanes = item.paths.map((path) => {
        const inner = sizeSeq(path.steps), w = pillWidth(text(path.path)) + (item.together ? MENU : 0);
        return { w, left: Math.max(inner.left, w / 2), right: Math.max(inner.right, w / 2), h: PILL + (path.steps.length ? GAP + inner.h : 0) + TAIL };
      });
      const wide = lanes.reduce((sum, lane) => sum + lane.left + lane.right, 0) + space * (lanes.length - 1);
      const more = item.together ? HALF + MORE : HALF;
      if (item.together && wide > room) {
        const left = Math.max(...lanes.map((lane) => lane.left)), right = Math.max(...lanes.map((lane) => lane.right));
        return { left: left + RAIL, right: Math.max(right + RAIL, more), h: card.h + FAN + lanes.reduce((sum, { h }) => sum + h, 0) + space * (lanes.length - 1) + FAN, lanes, rails: [left + RAIL / 2, right + RAIL / 2] };
      }
      return { left: Math.max(wide / 2, HALF), right: Math.max(wide / 2, more), h: card.h + FAN + Math.max(...lanes.map(({ h }) => h)) + FAN, lanes, wide };
    };
    const line = (x1, y1, x2, y2) => x1 === x2 ? `M${x1} ${y1}V${y2}` : `M${x1} ${y1}C${x1} ${(y1 + y2) / 2} ${x2} ${(y1 + y2) / 2} ${x2} ${y2}`;
    // drawDown puts the branches one under another: the line opens at their left and closes at their right.
    const drawDown = (item, own, x, at, bottom) => {
      const [west, east] = [x - own.rails[0], x + own.rails[1]], turn = Math.min(bend, RAIL / 2);
      let top = at + FAN;
      for (const [n, path] of item.paths.entries()) {
        const { w, h } = own.lanes[n], ly = top + PILL / 2;
        out.edges.push({ d: `M${x} ${at}V${at + turn}Q${x} ${at + 2 * turn} ${x - turn} ${at + 2 * turn}H${west + turn}Q${west} ${at + 2 * turn} ${west} ${at + 3 * turn}V${ly - turn}Q${west} ${ly} ${west + turn} ${ly}H${x - w / 2}` });
        out.labels.push({ key: path.key, path: path.path, x: x - w / 2, y: ly, w, last: false });
        const end = path.steps.length ? draw(path.steps, x, top + PILL + GAP, top + PILL, path.key) : top + PILL;
        top += h;
        if (end !== null) {
          out.slots.push({ list: path.key, index: path.steps.length, x, y: end + TAIL / 2, last: true });
          out.edges.push({ d: `M${x} ${end}V${top - turn}Q${x} ${top} ${x + turn} ${top}H${east - turn}Q${east} ${top} ${east} ${top + turn}V${bottom - 3 * turn}Q${east} ${bottom - 2 * turn} ${east - turn} ${bottom - 2 * turn}H${x + turn}Q${x} ${bottom - 2 * turn} ${x} ${bottom - turn}V${bottom}` });
        }
        top += space;
      }
    };
    // draw puts a list under y. It returns where the line goes on, or null when no path goes on.
    const draw = (seq, x, y, from, key) => {
      let at = from, beside = x + sizeSeq(seq).steps;
      for (const loop of near(seq)) {
        out.loops.push({ ...loop, x: beside + loopWidth(loop) / 2, side: 1 });
        beside += loopWidth(loop);
      }
      for (const [i, item] of seq.entries()) {
        const own = size(item);
        if (at !== null) {
          out.edges.push({ d: line(x, at, x, y) });
          out.slots.push({ list: key, index: i, x, y: (at + y) / 2 });
        }
        out.nodes.push({ id: item.id, key: item.key, type: item.type, step: item.step, x, y: y + R });
        at = y + card.h;
        if (item.together) out.adds.push({ key: item.key, x: x + HALF + 12, y: y + R });
        if (own.rails) {
          drawDown(item, own, x, at, y + own.h);
          at = y + own.h;
        } else if (item.paths) {
          const top = at + FAN, bottom = y + own.h;
          let left = x - own.wide / 2, goes = false;
          for (const [n, path] of item.paths.entries()) {
            const lane = own.lanes[n], lx = left + lane.left;
            left += lane.left + lane.right + space;
            out.edges.push({ d: line(x, at, lx, top) });
            out.labels.push({ key: path.key, path: path.path, x: lx - lane.w / 2, y: top + PILL / 2, w: lane.w, last: !item.together && path.name === elsePath });
            const end = path.steps.length ? draw(path.steps, lx, top + PILL + GAP, top + PILL, path.key) : top + PILL;
            if (end === null) continue;
            out.slots.push({ list: path.key, index: path.steps.length, x: lx, y: end + TAIL / 2, last: item.together === true });
            if (path.finish) {
              out.edges.push({ d: line(lx, end, lx, end + TAIL) });
              out.caps.push({ x: lx, y: end + TAIL });
            } else {
              goes = true;
              out.edges.push({ d: line(lx, end, lx, bottom - FAN) + line(lx, bottom - FAN, x, bottom).replace(/^M\S+ [\d.-]+/, "") });
            }
          }
          at = goes || item.together ? bottom : null;
        }
        y += own.h + GAP;
      }
      return at;
    };
    const tree = flowTree(steps);
    const all = sizeSeq(tree), x = Math.max(all.left, HALF), first = card.h + GAP;
    out.nodes.push({ id: "", key: "start", type: "start", step: null, x, y: R });
    const end = draw(tree, x, first, card.h, "");
    if (end !== null) {
      out.slots.push({ list: "", index: tree.length, x, y: end + TAIL / 2 });
      out.edges.push({ d: line(x, end, x, end + TAIL) });
      out.caps.push({ x, y: end + TAIL });
    }
    // A loop that leaves its list goes outside everything, on the side where it crosses less.
    const boxes = [...out.nodes.map((node) => ({ x: node.x, y: node.y })), ...out.labels.map((label) => ({ x: label.x + label.w / 2, y: label.y }))];
    let west = 0, east = Math.max(x + HALF, x + all.right);
    for (const node of out.nodes.slice()) {
      for (const loop of node.step ? loopsOf(node.step) : []) {
        const to = out.nodes.find(({ id }) => id === loop.id);
        if (!to || out.loops.some((known) => known.from === node.id && known.id === loop.id)) continue;
        const crossed = (side) => [node, to].reduce((sum, end) => sum + boxes.filter((box) => Math.abs(box.y - end.y) < R && (box.x - end.x) * side > 0).length, 0);
        const side = crossed(-1) < crossed(1) ? -1 : 1, w = loopWidth(loop);
        out.loops.push({ ...loop, from: node.id, side, x: side > 0 ? east + w / 2 : west - w / 2 });
        if (side > 0) east += w; else west -= w;
      }
    }
    const into = new Map();
    out.loops = out.loops.map((loop) => {
      const from = out.nodes.find(({ id }) => id === loop.from), to = out.nodes.find(({ id }) => id === loop.id);
      // The loops that reach one step from the same side go in one under the other.
      const known = `${to.key} ${loop.side}`, n = into.get(known) ?? 0;
      into.set(known, n + 1);
      const y1 = from.y + 12, y2 = to.y - 14 + (n % 4) * 9, edge = HALF * loop.side, turn = bend * loop.side;
      return { ...loop, key: from.key, y: (y1 + y2) / 2,
        d: `M${from.x + edge} ${y1}H${loop.x - turn}Q${loop.x} ${y1} ${loop.x} ${y1 - bend}V${y2 + bend}Q${loop.x} ${y2} ${loop.x - turn} ${y2}H${to.x + edge + 7 * loop.side}` };
    });
    const height = Math.max(...out.nodes.map((node) => node.y + R), ...out.caps.map((cap) => cap.y + 6));
    return { ...out, left: pad - west, top: pad, width: Math.ceil(east - west + pad * 2), height: Math.ceil(height + pad * 2) };
  }

  // firstSteps shows the next action from project setup through the first approval.
  function firstSteps({ projects, workflows, tasks, approvals }) {
    const list = tasks ?? [];
    const configured = Object.keys(projects ?? {}).length > 0;
    const ready = Object.values(workflows ?? {}).some((workflow) => workflow.projects?.length || projects === undefined);
    return [
      { id: "project", done: configured || ready || list.length > 0 },
      ...(configured && !ready && !list.length ? [{ id: "workflow", done: false }] : []),
      { id: "task", done: list.length > 0 },
      { id: "approve", done: list.some(({ status }) => status === "succeeded") || (approvals ?? []).some(({ state }) => state === "approved") },
    ];
  }

  // splitAnswer parts what an agent said from the values that it handed over in a last block of JSON.
  // A list of things keeps its items; any other value is text.
  // A number keeps the digits that the agent wrote, such as the cents of 1850.00.
  function splitAnswer(summary) {
    const whole = { text: String(summary ?? "").trim(), values: [] };
    const found = whole.text.match(/(?:^|\n)```json[ \t]*\n([\s\S]*?)\n?```$/);
    if (!found) return whole;
    let answer;
    try {
      JSON.parse(found[1]);
      answer = JSON.parse(found[1].replace(/"(?:[^"\\]|\\.)*"|-?\d[\d.eE+-]*/g, (token) => (token[0] === '"' ? token : JSON.stringify(token))));
    } catch {
      return whole;
    }
    if (!answer || typeof answer !== "object" || Array.isArray(answer)) return whole;
    const values = Object.entries(answer).filter(([, value]) => value !== null)
      .map(([name, value]) => [name, typeof value !== "object" ? value
        : !Array.isArray(value) ? JSON.stringify(value) : value.every((item) => typeof item !== "object") ? value.join(", ") : value]);
    return { text: whole.text.slice(0, found.index).trim(), values };
  }

  // plainText is text to compare: small letters without accents.
  function plainText(text) {
    return String(text ?? "").normalize("NFKD").replace(/\p{M}/gu, "").toLowerCase();
  }

  // minCompared is how many tasks a side needs before its share says something.
  const minCompared = 10;

  // wilson is the range where a share probably is, at 95 %, with n tasks seen.
  function wilson(part, n) {
    if (!n) return [0, 1];
    const z = 1.96;
    const p = part / n;
    const d = 1 + z * z / n;
    const middle = (p + z * z / (2 * n)) / d;
    const half = z * Math.sqrt(p * (1 - p) / n + z * z / (4 * n * n)) / d;
    return [Math.max(0, middle - half), Math.min(1, middle + half)];
  }

  // workResult is how the work of a member on a task ended: accepted at first, after more
  // rounds, not accepted, or not counted. A review ends with what the reviewer asked for.
  function workResult(row) {
    if (row.kind === "review") return row.reviews_sent_back ? "sent_back" : "passed";
    if (row.outcome !== "accepted") return row.outcome;
    const { review, person, rules } = row.sent_back;
    return review + person + rules ? "more" : "first";
  }

  // median of some numbers is null without any.
  function median(values) {
    if (!values.length) return null;
    const sorted = values.toSorted((a, b) => a - b);
    const half = sorted.length >> 1;
    return sorted.length % 2 ? sorted[half] : (sorted[half - 1] + sorted[half]) / 2;
  }

  // sumWork reduces the rows of GET /team/work of one member or model.
  function sumWork(rows) {
    const results = rows.map(workResult);
    const many = (result) => results.filter((item) => item === result).length;
    const total = (field) => rows.reduce((sum, row) => sum + row[field], 0);
    const [first, more, not] = [many("first"), many("more"), many("not_accepted")];
    const counted = first + more + not;
    const costs = rows.map((row) => row.cost_micro_usd).filter((cost) => cost !== null);
    const checked = rows.filter((row) => row.checked);
    const [low, high] = wilson(first, counted);
    return {
      rows, tasks: rows.length, counted, first, more, not, low, high, share: counted ? first / counted : 0,
      rounds: rows.length ? total("rounds") / rows.length : 0,
      durationMs: median(rows.map((row) => row.duration_ms)), cost: median(costs), costKnown: costs.length,
      checked: checked.length, checksFirst: checked.filter((row) => !row.check_failures).length,
      reviews: total("rounds"), reviewsBack: total("reviews_sent_back"), decided: total("person_decided"), disagreed: total("person_disagreed"),
    };
  }

  // memberWork sums what a member did, of the kind of work that it does most.
  function memberWork(rows, name) {
    const own = rows.filter((row) => row.member === name);
    const count = (kind) => own.filter((row) => row.kind === kind).length;
    const kind = ["work", "review", "coordinate"].reduce((best, next) => count(next) > count(best) ? next : best);
    return { kind, ...sumWork(own.filter((row) => row.kind === kind)) };
  }

  // workGroups lists the roles and workflows with work to compare, the ones with more tasks first.
  function workGroups(rows) {
    const groups = new Map();
    for (const { kind, outcome, role, workflow } of rows) {
      if (kind !== "work" || outcome === "not_counted") continue;
      const key = JSON.stringify([role, workflow]);
      const group = groups.get(key) ?? { role, workflow, count: 0 };
      group.count++;
      groups.set(key, group);
    }
    return [...groups.values()].sort((a, b) => b.count - a.count || a.role.localeCompare(b.role) || a.workflow.localeCompare(b.workflow));
  }

  // compareWork puts members or models side by side, the best first, for one role in one workflow. The
  // difference is clear only when the range of the best is over the range of each other one.
  function compareWork(rows, { by, role, workflow }) {
    const sides = new Map();
    let mixed = 0;
    for (const row of rows) {
      if (row.kind !== "work" || row.outcome === "not_counted" || row.role !== role || row.workflow !== workflow) continue;
      if (by === "model" && row.runs.length !== 1) {
        mixed++;
        continue;
      }
      const side = by === "model" ? { provider: row.runs[0].provider, model: row.runs[0].model } : { member: row.member };
      const key = JSON.stringify(side);
      if (!sides.has(key)) sides.set(key, { ...side, rows: [] });
      sides.get(key).rows.push(row);
    }
    const enough = ({ counted }) => counted >= minCompared;
    const list = [...sides.values()].map((side) => ({ ...side, ...sumWork(side.rows) }))
      .sort((a, b) => Number(enough(b)) - Number(enough(a)) || b.share - a.share || b.counted - a.counted);
    const [best, ...others] = list.filter(enough);
    let verdict = "close";
    if (list.length < 2) verdict = "alone";
    else if (!others.length) verdict = "few";
    else if (others.every(({ high }) => best.low > high)) verdict = "clear";
    return { sides: list, mixed, verdict };
  }

  const api = {
    plainText,
    firstSteps,
    splitAnswer,
    flowTree,
    countOnRoutes,
    flowLayout,
    graphLayout,
    pendingApprovals,
    tailLines,
    failureReason,
    checkFailure,
    approvalReviewer,
    failedLines,
    firstLine,
    inputLabel,
    sortInputs,
    briefInput,
    decimalText,
    coordinatorFlow,
    usageBreakdown,
    parseDurationMs,
    expandSteps,
    profileAt,
    memberAt,
    stepBudgetMs,
    cockpitLanes,
    memberActivity,
    providerGauges,
    quotaOrder,
    compactQuotaWindows,
    providerState,
    providerPeriods,
    providerDays,
    providerUsage,
    providerTokenCount,
    providerModels,
    cockpitSectionOpen,
    hiddenProviderStatus,
    canHandle,
    readyIds,
    canRetry,
    loginCommand,
    boundedText,
    integrationView,
    deliverRequest,
    autonomyText,
    verdictFact,
    who,
    factEntry,
    riskEntries,
    authorityChangeItems,
    taskTitle,
    stepProgress,
    stepPosition,
    autoApprovals,
    toolCallText,
    elsePath,
    filesField,
    inputField,
    ruleField,
    stepRoute,
    takenPaths,
    taskDecisions,
    stepOwners,
    memberOfTask,
    isClosed,
    withOlderTasks,
    reloadOlderTasks,
    mergeEvents,
    pruneEvents,
    parseDiff,
    statusSummary,
    activeSlots,
    newestTask,
    usedReferences,
    boardColumns,
    boardMoves,
    boardRowPresentation,
    taskPips,
    stepCount,
    timelineRows,
    attention,
    returnTime,
    cabinStatus,
    inboxAlertKind,
    waitingByMember,
    taskRuns,
    fromBase64,
    readSkill,
    skillFiles,
    skillName,
    skillsIn,
    slugOf,
    withSkill,
    foldRuns,
    taskOutcome,
    flightDay,
    flightLog,
    firstInputLine,
    taskFamilies,
    taskFamily,
    awaitedMember,
    branchWork,
    isRetry,
    parentLink,
    missionTasks,
    sentBatches,
    stoppedWith,
    taskOrigin,
    workflowTriggers,
    readCron,
    writeCron,
    newTriggerID,
    buildTrigger,
    readSample,
    sampleValues,
    webhookExample,
    withWebhooks,
    needsMailServer,
    withTrigger,
    triggerLastEvent,
    triggerHistory,
    reportFacts,
    reportCut,
    childProgress,
    canRequestChanges,
    filterTasks,
    taskProjects,
    formatCost,
    formatTokenPair,
    quotaCountdown,
    taskStatus,
    taskStopBanner,
    formatStepDuration,
    stepCostTable,
    formatInputPreview,
    permissionLabelKey,
    providerLabelKey,
    splitProfileGrants,
    memberProviders,
    memberModels,
    memberEfforts,
    addsEffortConflict,
    memberModelList,
    memberFieldForPath,
    applyMemberEdit,
    copyName,
    sharedRole,
    toYAML,
    nextStepId,
    freeId,
    idFromText,
    extraStarters,
    lanesOf,
    placedSteps,
    branchAround,
    holdsParallel,
    branchOf,
    workflowSteps,
    branchStates,
    alwaysBefore,
    canBefore,
    missingReviews,
    pushAllowed,
    ruleTests,
    maxDecisionDepth,
    maxPaths,
    maxPathRules,
    minBranches,
    maxBranches,
    takesTurns,
    pathNames,
    manifestSteps,
    workflowTemplate,
    inputKindFromSchema,
    applyWorkflowEdit,
    isGrantOf,
    withTool,
    STANDARD_ROLES,
    standardRole,
    roleName,
    roleWorkflow,
    addRoleWorkflow,
    workflowLaunchers,
    launchTool,
    launchable,
    launchHolders,
    withoutLaunch,
    workflowUses,
    renameWorkflow,
    withoutWorkflow,
    unfinishedOf,
    withLauncher,
    sendRefusal,
    workflowFieldForPath,
    configReason,
    utf8ByteLength,
    isValidManifestId,
    providerChoices,
    usableProviders,
    coordinatorProviders,
    isBigGoalWorkflow,
    proposeTeam,
    recommendedTeam,
    starterProviders,
    addableRoles,
    canRemoveMember,
    checkArgv,
    commandText,
    commandMinutes,
    projectTests,
    testsOnly,
    withProjectCommands,
    withProjects,
    projectUses,
    withoutProject,
    starterManifest,
    isLongInput,
    inputRoom,
    notifyPrefs,
    minCompared,
    wilson,
    workResult,
    memberWork,
    workGroups,
    compareWork,
  };

  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  } else {
    root.GoWorkerLogic = api;
  }
})(typeof globalThis !== "undefined" ? globalThis : this);
