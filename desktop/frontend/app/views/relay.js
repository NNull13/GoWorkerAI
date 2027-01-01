"use strict";

// The relay is the picture of a task: a block for each turn, in order, with who had it and how it ended.
// The board and the task share it.

const runIcons = { back: "back", failed: "failed", ok: "done", held: "pause", stopped: "stop" };

function runName(run) {
  if (run.kind === "parallel") return GoWorkerLogic.inputLabel(run.who);
  return ["member", "tool", "workflow"].includes(run.kind) ? (run.kind === "tool" ? actionName(run.who) : run.who) : t(`relay.${run.kind}`);
}

function runProviders(run) {
  return (run.providers ?? []).map(providerName).join(" → ");
}

// runWords says a turn in one line: the name, how it ended, how long it took, and why it came back.
function runWords(run) {
  const state = run.kind === "you" && run.state === "failed" ? "rejected" : run.state;
  return [runName(run), runProviders(run), t(`relay.state.${state}`), runTime(run), run.reason].filter(Boolean).join(" · ");
}

function runTime(run) {
  if (run.kind !== "member" || run.state === "todo") return "";
  const time = run.ms > 0 ? spanText(run.ms) : "";
  return run.fixes ? [time, tn("relay.fixes", { count: run.fixes })].filter(Boolean).join(" · ") : time;
}

function runBlock(run, { showProviders = false } = {}) {
  const block = element("span", `run is-${run.state}`);
  block.title = runWords(run);
  const initial = element("span", "run-initial", run.kind === "member" ? runName(run).slice(0, 1).toUpperCase() : undefined);
  initial.setAttribute("aria-hidden", "true");
  if (run.kind !== "member") initial.append(icon(run.kind));
  block.append(initial, element("span", "run-name", runName(run)));
  const providers = showProviders ? runProviders(run) : "";
  if (providers) block.append(element("span", "run-time", providers));
  const time = runTime(run);
  if (time) block.append(element("span", "run-time numeric", time));
  if (runIcons[run.state]) block.append(icon(runIcons[run.state]));
  return block;
}

// relay draws the turns. mini keeps the initials only, and only dims the turns of the other members.
function relay(runs, { mini = false } = {}) {
  const line = element("span", `relay${mini ? " is-mini" : ""}`);
  line.setAttribute("role", "img");
  line.setAttribute("aria-label", runs.map(runWords).join(", "));
  const { hidden, runs: shown } = GoWorkerLogic.foldRuns(runs);
  if (hidden) line.append(element("span", "run is-fold", mini ? `+${formatNumber(hidden)}` : tn("relay.before", { count: hidden })));
  for (const run of shown) {
    const block = runBlock(run);
    line.append(block);
  }
  return line;
}

const outcomeLooks = {
  working: ["blue", "start"], needs_you: ["amber", "approval"], to_deliver: ["green", "ship"], delivered: ["green", "done"], done: ["green", "done"],
  queued: ["neutral", "schedule"], paused: ["neutral", "pause"], rejected: ["red", "failed"], failed: ["red", "failed"], delivery_failed: ["red", "failed"], cancelled: ["neutral", "stop"],
};

// outcomeNode is how a task stands: a shape, one or two words, and their colour.
function outcomeNode(outcome) {
  const [tone, name] = outcomeLooks[outcome];
  const node = element("strong", `outcome tone-${tone}`);
  node.append(icon(name), t(`outcome.${outcome}`));
  return node;
}
