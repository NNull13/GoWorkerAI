"use strict";

// The relay is the picture of a task: a block for each turn, in order, with who had it and how it ended.
// The board, the Cockpit, and the task share it, so a person learns it once.

const runIcons = { back: "back", failed: "failed", ok: "done", held: "pause", stopped: "stop" };

function runName(run) {
  if (run.kind === "parallel") return GoWorkerLogic.inputLabel(run.who);
  return ["member", "tool", "workflow"].includes(run.kind) ? run.who : t(`relay.${run.kind}`);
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

function runBlock(run, { late = false, showProviders = false } = {}) {
  const block = element("span", `run is-${run.state}${late && run.state === "live" ? " is-late" : ""}`);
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
function relay(runs, { mini = false, only = "", late = false } = {}) {
  const line = element("span", `relay${mini ? " is-mini" : ""}`);
  line.setAttribute("role", "img");
  line.setAttribute("aria-label", runs.map(runWords).join(", "));
  const { hidden, runs: shown } = GoWorkerLogic.foldRuns(runs);
  if (hidden) line.append(element("span", "run is-fold", mini ? `+${formatNumber(hidden)}` : tn("relay.before", { count: hidden })));
  for (const run of shown) {
    const block = runBlock(run, { late });
    if (only && run.who !== only && run.state !== "need") block.classList.add("is-dim");
    line.append(block);
  }
  return line;
}

const outcomeLooks = {
  working: ["blue", "start"], needs_you: ["amber", "approval"], to_deliver: ["green", "ship"], delivered: ["green", "done"], done: ["green", "done"],
  queued: ["neutral", "schedule"], paused: ["neutral", "pause"], rejected: ["red", "failed"], failed: ["red", "failed"], cancelled: ["neutral", "stop"],
};

// outcomeNode is how a task stands: a shape, one or two words, and their colour.
function outcomeNode(outcome) {
  const [tone, name] = outcomeLooks[outcome];
  const node = element("strong", `outcome tone-${tone}`);
  node.append(icon(name), t(`outcome.${outcome}`));
  return node;
}

const relayRows = 5;
let relayAgent = "";
let relayOpen = false;

// renderWhoWorked draws the tasks of the last hours, each with its turns, and the agents that filter them.
function renderWhoWorked({ rows, agents }, lateTasks) {
  if (!agents.some(({ name }) => name === relayAgent)) relayAgent = "";
  const chips = rows.length > 1 ? agents : [];
  patchChildren($("cockpit-agents"), chips.map(({ name, tasks, ms }) => {
    const chip = element("button", "agent-chip");
    chip.type = "button";
    chip.dataset.key = name;
    chip.setAttribute("aria-pressed", String(name === relayAgent));
    chip.onclick = () => {
      relayAgent = name === relayAgent ? "" : name;
      renderCockpit();
    };
    const initial = element("span", "run-initial", name.slice(0, 1).toUpperCase());
    initial.setAttribute("aria-hidden", "true");
    chip.append(initial, element("strong", "", name), element("small", "numeric", [tn("relay.tasks", { count: tasks }), ms > 0 ? spanText(ms) : ""].filter(Boolean).join(" · ")));
    return chip;
  }));
  $("cockpit-agents").hidden = chips.length === 0;
  const mine = rows.filter(({ runs }) => !relayAgent || runs.some((run) => run.who === relayAgent && run.state !== "todo"));
  $("cockpit-relays-empty").hidden = rows.length > 0;
  $("cockpit-relays-empty").textContent = tn("relay.empty", { count: cockpitWindowHours });
  patchChildren($("cockpit-relays"), (relayOpen ? mine : mine.slice(0, relayRows)).map((row) => {
    const item = element("li");
    item.dataset.key = row.task.id;
    const button = element("button", "relay-row");
    button.type = "button";
    button.onclick = () => openTask(row.task.id);
    const late = lateTasks.has(row.task.id);
    const end = element("span", "relay-end");
    end.append(outcomeNode(row.outcome), element("span", "numeric", late ? t("relay.late") : row.ended ? clockTime(row.at)
      : row.outcome === "working" ? "" : spanText(Math.max(0, Date.now() - row.at))));
    const title = element("span", "relay-title", row.title);
    title.append(...projectNote(row.task));
    button.append(title, relay(row.runs, { only: relayAgent, late }), end);
    item.append(button);
    return item;
  }));
  const more = $("cockpit-relays-more");
  more.hidden = mine.length <= relayRows;
  more.setAttribute("aria-expanded", String(relayOpen));
  more.textContent = relayOpen ? t("cockpit.log.less") : tn("cockpit.log.more", { count: mine.length - relayRows });
  more.onclick = () => {
    relayOpen = !relayOpen;
    renderCockpit();
  };
}
