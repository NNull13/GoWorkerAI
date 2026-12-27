"use strict";

// How a task went: its turns, round by round. A click on a turn opens what was said and done in it.

let storyTask = "";
let storyRun = null; // the number of the open turn
let storyAll = false; // the first rounds are shown too

function renderTaskStory(task) {
  if (storyTask !== task.id) {
    storyTask = task.id;
    storyRun = null;
    storyAll = false;
  }
  const active = ["queued", "ready", "running"].includes(task.status);
  const runs = GoWorkerLogic.taskRuns({ task, events: taskEvents.get(task.id), workflows: currentSnapshot.workflows, members: currentMembers, nowMs: Date.now() });
  $("story-section").hidden = runs.length === 0;
  $("story-heading").textContent = t(active ? "story.progress" : "story.heading");
  // While the task goes on, its progress is the first thing to read.
  $("task-detail").classList.toggle("is-running", task.status === "running");
  const rounds = [...new Set(runs.map(({ round }) => round))];
  const hidden = storyAll ? [] : rounds.slice(0, -2);
  const rows = rounds.filter((round) => !hidden.includes(round)).map((round) => storyRound(task, runs, round, rounds.length > 1));
  patchChildren($("task-story"), rows);
  const more = $("story-more");
  more.hidden = hidden.length === 0;
  more.textContent = tn("story.more", { count: hidden.length });
  more.onclick = () => {
    storyAll = true;
    renderTaskStory(task);
  };
  const live = $("story-live");
  const said = active ? (taskEvents.get(task.id) ?? []).findLast((event) => event.kind === "agent_message")?.data?.text : "";
  live.hidden = !said;
  live.textContent = said ? GoWorkerLogic.firstLine(GoWorkerLogic.splitAnswer(said).text || said) : "";
}

function storyRound(task, runs, round, numbered) {
  const row = element("li", "story-round");
  row.dataset.key = round;
  if (numbered) row.append(element("span", "story-number", t("story.round", { n: formatNumber(round) })));
  const line = element("div", "relay");
  for (const [index, run] of runs.entries()) {
    if (run.round !== round) continue;
    const block = runBlock(run, { showProviders: true });
    if (!(run.kind === "member" || run.text) || run.state === "todo") {
      block.append(element("span", "sr-only", t(`relay.state.${run.state}`)));
      line.append(block);
      continue;
    }
    const button = element("button", block.className);
    button.type = "button";
    button.title = block.title;
    button.setAttribute("aria-label", block.title);
    button.setAttribute("aria-expanded", String(storyRun === index));
    button.append(...block.childNodes);
    button.onclick = () => {
      storyRun = storyRun === index ? null : index;
      renderTaskStory(task);
    };
    line.append(button);
  }
  row.append(line);
  const back = runs.findLast((run) => run.round === round && run.reason
    && (run.state === "back" || (run.state === "failed" && !["failed", "interrupted"].includes(task.status))));
  if (back) {
    const why = element("p", `story-why tone-${back.state === "back" ? "amber" : "red"}`);
    why.append(icon(back.state), proseNode(reasonText(back.reason, task)));
    row.append(why);
  }
  if (runs[storyRun]?.round === round) row.append(storyActivity(task, runs[storyRun]));
  return row;
}

// storyActivity shows the words of a turn, and folds what its tools did.
function storyActivity(task, run) {
  const box = element("div", "story-activity");
  if (run.kind === "tool") {
    box.append(element("p", "", t("story.handed")), element("pre", "", JSON.stringify(JSON.parse(run.text), null, 2)));
    return box;
  }
  if (run.kind === "workflow" || run.kind === "parallel") {
    box.append(element("p", "", t(run.kind === "parallel" ? "story.branches" : "story.sent")), sentResults(run.text));
    return box;
  }
  const inside = (taskEvents.get(task.id) ?? []).filter((event) => {
    const at = Date.parse(event.at);
    return transcriptKinds.has(event.kind) && event.kind !== "agent_usage" && at >= run.start && (!run.end || at <= run.end);
  });
  const words = inside.filter((event) => event.kind === "agent_message");
  const tools = inside.filter((event) => event.kind !== "agent_message");
  for (const event of words) box.append(...answerNodes(event.data?.text ?? ""));
  if (tools.length) {
    const fold = element("details");
    fold.dataset.key = "tools";
    const list = element("ol", "transcript");
    for (const event of tools) appendTranscript(list, event);
    fold.append(element("summary", "", tn("story.tools", { count: tools.length })), list);
    // The person's own choice stays when the task is drawn again.
    fold.open = Boolean(document.querySelector("#task-story .story-activity details[open]"));
    box.append(fold);
  }
  if (!inside.length) box.append(element("p", "empty", t("story.quiet")));
  return box;
}

// sentResults shows what came back from the tasks that a workflow step sent, or from the branches of a
// parallel step: how each one ended, and what it says.
// An answer with fields comes as JSON alone, and reads as the ones of an agent.
function sentResults(output) {
  const list = element("ol", "sent-results");
  for (const { id, title, branch_name: branch, status, reason, result } of JSON.parse(output).tasks ?? []) {
    const row = element("li");
    const known = currentSnapshot.tasks.find((task) => task.id === id);
    const head = element("div", "task-child");
    head.append(...(status ? [badge(status)] : []), known ? taskLinkButton(known, branch && title) : element("strong", "", title || id), element("code", "", id));
    row.append(head, ...(reason && status !== "succeeded" ? [proseNode(reasonText(reason))] : []), ...(result ? answerNodes(/^\{[^]*\}$/.test(result) ? `\`\`\`json\n${result}\n\`\`\`` : result) : []));
    list.append(row);
  }
  return list;
}

// Three tiles say what the person needs to know before a decision. A click opens the evidence of one.
function signalTile(name, tone, glyph, title, detail, evidence) {
  const tile = element(evidence ? "button" : "div", `signal tone-${tone}`);
  if (evidence) {
    tile.type = "button";
    tile.setAttribute("aria-expanded", "false");
    tile.setAttribute("aria-controls", "signal-evidence");
    tile.onclick = () => {
      const open = tile.getAttribute("aria-expanded") !== "true";
      for (const other of document.querySelectorAll("#decision-signals .signal[aria-expanded]")) other.setAttribute("aria-expanded", "false");
      tile.setAttribute("aria-expanded", String(open));
      $("signal-evidence").replaceChildren(...(open ? [evidence] : []));
      $("signal-evidence").hidden = !open;
    };
  }
  tile.dataset.signal = name;
  const disc = element("span", "decision-disc");
  disc.append(icon(glyph));
  const words = element("span", "signal-words");
  words.append(element("strong", "", title));
  if (detail) words.append(element("small", "", detail));
  tile.append(disc, words);
  if (evidence) tile.append(icon("chevron"));
  return tile;
}

function reviewerSignal(approval) {
  if (!approval.verdict) return signalTile("reviewer", "neutral", "approval", t("signal.no_reviewer"));
  const approves = approval.verdict === "approve";
  const evidence = approval.findings ? proseNode(approval.findings) : null;
  return signalTile("reviewer", approves ? "green" : "amber", approves ? "done" : "back", t(approves ? "signal.reviewer_approves" : "signal.reviewer_changes"),
    approval.findings ? GoWorkerLogic.firstLine(approval.findings) : "", evidence);
}

function rulesSignal(approval) {
  const risk = approval.risk;
  const reasons = GoWorkerLogic.riskEntries(risk);
  const entries = reasons.map((entry) => GoWorkerLogic.autonomyText(entry, t));
  if (!entries.length) return signalTile("rules", "neutral", "rules", t("signal.rules_quiet"));
  const list = element("ul", "decision-risk");
  for (const text of entries) list.append(element("li", "", text));
  const title = t(risk.blocked ? "signal.rules_block" : "signal.rules_ask");
  const reason = reasons[0];
  const detail = reason?.key === "autonomy.why.judge_asks" ? "" : reason?.params?.reasons ?? entries[0];
  return signalTile("rules", risk.blocked ? "red" : "amber", "rules", title, detail === title ? "" : detail, list);
}

function checksSignal(checks) {
  if (!checks) return signalTile("checks", "neutral", "check", t("decision.checks_loading"));
  if (!checks.length) return signalTile("checks", "neutral", "check", t("decision.checks_none"));
  const failed = checks.some(({ status }) => status === "failed");
  const evidence = element("div");
  for (const check of checks) renderCheck(evidence, check);
  return signalTile("checks", failed ? "red" : "green", failed ? "failed" : "done", t(failed ? "decision.checks_failed" : "decision.checks_passed"), checks.map(({ step }) => step).join(" · "), evidence);
}

const changedFiles = 6;

// changedFile is a row for one file: its name, how much changed, and the change itself behind a click.
function changedFile(file, open) {
  const parsed = GoWorkerLogic.parseDiff(file.patch);
  const head = parsed.lines.find(({ kind }) => kind === "file");
  const row = element("details", "changed-file");
  row.open = open;
  const summary = element("summary");
  const size = element("span", "change-size");
  size.setAttribute("aria-hidden", "true");
  const total = parsed.added + parsed.removed;
  const plus = total ? Math.round(5 * parsed.added / total) : 0;
  for (let i = 0; i < 5; i++) size.append(element("i", !total ? "" : i < plus ? "is-plus" : "is-minus"));
  summary.append(icon("chevron"), element("span", "file-name", head ? diffLineText(head) : file.path ?? ""),
    element("span", "numeric change-plus", `+${formatNumber(parsed.added)}`), element("span", "numeric change-minus", `−${formatNumber(parsed.removed)}`), size);
  const pre = element("pre", "diff");
  for (const line of parsed.lines) if (line.kind !== "file") pre.append(element("span", `diff-line diff-${line.kind}`, diffLineText(line) + "\n"));
  row.append(summary, pre);
  return row;
}

// renderChanges lists the files of a change. A short one is already open.
function renderChanges(parent, files, summary = "task-diff-summary") {
  const parsed = GoWorkerLogic.parseDiff(files.map(({ patch }) => patch).join("\n"));
  $(summary).textContent = tn("review.files", { count: parsed.files, added: parsed.added, removed: parsed.removed });
  const open = parsed.lines.length <= 40;
  const rows = files.map((file) => changedFile(file, open));
  parent.append(...rows.slice(0, changedFiles));
  if (rows.length <= changedFiles) return;
  const more = element("button", "text-button", tn("cockpit.log.more", { count: rows.length - changedFiles }));
  more.type = "button";
  more.onclick = () => more.replaceWith(...rows.slice(changedFiles));
  parent.append(more);
}

// renderWords shows what the agent says of its work: the first lines, and all of it behind a button.
function renderWords(text) {
  const words = $("task-words");
  words.replaceChildren(...(text ? answerNodes(text) : []));
  $("words-section").hidden = !words.childElementCount;
  words.classList.remove("is-whole");
  const all = $("words-all");
  all.hidden = words.scrollHeight <= words.clientHeight + 4;
  all.onclick = () => {
    words.classList.add("is-whole");
    all.hidden = true;
  };
}
