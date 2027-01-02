"use strict";

// The decisions of a task: the question of one that waits for a person, where Your review also
// appears, and the paths that the task took with their reasons.

// decisionName is how a person reads the ID of a decision.
function decisionName(id) {
  return GoWorkerLogic.inputLabel(id);
}

// pathName is how a person reads a path: its label, or its name.
function pathName(path) {
  if (path.label) return path.label;
  return path.name === GoWorkerLogic.elsePath ? t("paths.otherwise") : GoWorkerLogic.inputLabel(path.name);
}

// fieldName names what a rule looks at: a value of the task, an answer of a step, or the files.
function fieldName(field) {
  if (field === GoWorkerLogic.filesField) return t("paths.files");
  const { step, name } = GoWorkerLogic.ruleField(field);
  return step ? GoWorkerLogic.inputLabel(name) : inputLabelText(name);
}

function joinNames(names, type = "conjunction") {
  return new Intl.ListFormat(languages[language], { type }).format(names);
}

// readingText is a rule that was met, as a sentence with the value that it found.
function readingText({ field, is, value, got }) {
  const number = ["greater_than", "less_than"].includes(is);
  const show = (text) => number ? formatExact(text) : ["true", "false"].includes(text) ? t(`paths.${text}`) : text;
  const none = field === GoWorkerLogic.filesField && is.startsWith("not_");
  const name = field !== GoWorkerLogic.filesField ? fieldName(field) : t(none ? "paths.no_file" : "paths.some_file");
  return t(`paths.reading.${none ? is.slice("not_".length) : is}`, { field: name, value: show(value), got: show(got ?? "") });
}

// decisionReason says in one sentence which path a decision gave and why.
function decisionReason({ path, label, by, missing, readings }) {
  const name = pathName({ name: path, label });
  if (by === "person" || by === "unknown") {
    const names = (missing ?? []).map(fieldName);
    return names.length ? tn(`paths.reason.${by}`, { count: names.length, path: name, value: joinNames(names) }) : name;
  }
  if (path === GoWorkerLogic.elsePath) return t("paths.reason.else", { path: name });
  const met = (readings ?? []).filter((reading) => reading.path === path && reading.met === "yes").map(readingText);
  return met.length ? t("paths.reason.rules", { path: name, reasons: joinNames(met) }) : name;
}

// decisionItem is a decision of a task with its reason, and what a later round would have given.
function decisionItem({ decision, now }) {
  const item = element("li");
  item.append(element("strong", "", `${decisionName(decision.step)}:`), ` ${decisionReason(decision)}`);
  if (now) item.append(element("small", "decision-kept", t("paths.kept", { path: pathName({ name: now }) })));
  return item;
}

// renderTaskPaths draws the steps of the task and, under them, the reasons of its decisions. The
// steps of the other paths fold into one line.
function renderTaskPaths(task) {
  const { decisions } = taskPaths.get(task.id) ?? {};
  const steps = GoWorkerLogic.workflowSteps(currentSnapshot.workflows, task.workflow);
  const taken = GoWorkerLogic.takenPaths({ decisions, events: taskEvents.get(task.id) });
  const owners = GoWorkerLogic.stepOwners({ task: { ...task, steps: taskSteps.get(task.id) ?? task.steps }, members: currentMembers, steps });
  const progress = GoWorkerLogic.stepProgress(steps, task.step, task.status, owners, taken);
  const auto = GoWorkerLogic.autoApprovals(taskEvents.get(task.id));
  for (const entry of progress) entry.auto = entry.type === "approval" && auto.has(entry.index);
  const alone = new Set(progress.filter((entry) => entry.auto).map((entry) => entry.id));
  const batches = sentBatchesOf(task);
  const waits = (state, { status }) => state === "current" && ["awaiting_approval", "paused"].includes(status) ? "waiting" : state;
  drawTaskMap = (tried = {}) => {
    const way = { ...taken, ...tried };
    const states = Object.fromEntries(GoWorkerLogic.stepProgress(steps, task.step, task.status, owners, way)
      .map((entry) => [entry.id, waits(entry.state, task)]));
    Object.assign(states, GoWorkerLogic.branchStates({ steps, states, batches, taken: ({ id }) => GoWorkerLogic.takenPaths({ events: taskEvents.get(id) }) }));
    patchChildren($("task-map"), [flowMap(steps, {
      label: t("flow.map.label"), pathText: pathName, states, taken: way,
      name: (step) => alone.has(step.id) ? [t("task.kind.approval_auto"), t("task.approval_auto")] : [step.type === "agent" ? step.id : ["decision", "parallel"].includes(step.type) ? decisionName(step.id) : t(`task.kind.${step.type}`), owners[step.id] ?? ""],
    })]);
  };
  drawTaskMap();
  const list = $("task-steps");
  list.replaceChildren();
  for (const [index, step] of progress.filter((entry) => entry.state !== "skipped").entries()) {
    const marker = {done: "✓ ", current: "● ", failed: "✕ ", pending: ""}[step.state];
    const item = element("li", `step-${step.state}`, `${marker}${index + 1}. ${taskStepLabel(step)}`);
    item.title = step.member ? `${step.id} · ${step.member}` : step.id;
    list.append(item);
  }

  const reasons = GoWorkerLogic.taskDecisions(decisions).map(decisionItem);
  const skipped = progress.filter((entry) => entry.state === "skipped");
  if (skipped.length) {
    const item = element("li");
    const fold = element("details", "decision-skipped");
    fold.append(element("summary", "", tn("paths.not_needed", { count: skipped.length })), element("p", "", skipped.map(taskStepLabel).join(" · ")));
    item.append(fold);
    reasons.push(item);
  }
  $("task-decisions").hidden = reasons.length === 0;
  patchChildren($("task-decisions"), reasons);
  return progress;
}

// drawTaskMap draws the map of the open task. With a path to try, it shows where the task would go.
let drawTaskMap = () => {};

// tryPath shows on the map the path of the button under the pointer or the focus.
function tryPath(event) {
  const [step, path] = (event.target.closest?.("[data-path]")?.dataset.path ?? "").split("/");
  drawTaskMap(path ? { [step]: path } : {});
}

// The task whose question takes the focus as soon as it is drawn.
let pathFocusTask = "";

// openQuestion takes a person to the question of a task.
function openQuestion(id) {
  openTask(id);
  pathFocusTask = id;
  const task = currentSnapshot.tasks.find((item) => item.id === id);
  if (task) renderPathPanel(task);
}

// agentQuestion shows what an agent asks and takes the answer. The form belongs to one question of one task, so a
// redraw keeps what the person writes and another question starts empty.
function agentQuestion(task) {
  const { asked } = taskPaths.get(task.id) ?? {};
  const url = `./tasks/${encodeURIComponent(task.id)}`;
  const title = element("h3", "decision-title", t("ask.title"));
  title.id = "path-title";
  const nodes = [title, element("p", "path-why agent-question", asked?.text ?? t("task.reason_code.answer_needed"))];
  if (asked) {
    const form = element("form", "answer-form");
    form.dataset.key = `answer-${task.id}-${asked.number}`;
    const field = element("textarea");
    field.rows = 3;
    field.required = true;
    field.maxLength = maxAnswerLength;
    field.setAttribute("aria-label", t("ask.label"));
    const send = element("button", "action-button action-primary", t("ask.send"));
    send.type = "submit";
    form.onsubmit = (event) => {
      event.preventDefault();
      const answer = field.value.trim();
      if (answer) return sendAction(`${url}/answer`, { number: asked.number, answer }, t("ask.sent", { id: task.id }));
    };
    form.append(field, send);
    nodes.push(form);
  }
  const actions = element("div", "path-actions");
  actions.dataset.key = `stop-${task.id}`;
  actions.append(stopTaskButton(task, url));
  return [...nodes, actions];
}

// The daemon takes 8 KiB, and a letter can take up to three bytes.
const maxAnswerLength = 2700;

function stopTaskButton(task, url) {
  const stop = element("button", "action-button action-danger", t("paths.stop"));
  stop.type = "button";
  stop.dataset.path = "stop";
  stop.onclick = () => sendAction(`${url}/cancel`, undefined, t("task.cancel_requested", { id: task.id }));
  return stop;
}

// renderPathPanel asks for the path, the answer or the start that a task waits for.
function renderPathPanel(task) {
  const panel = $("path-panel");
  const starts = GoWorkerLogic.taskStatus(task) === "paused_start_approval";
  const asks = GoWorkerLogic.taskStatus(task) === "paused_answer_needed";
  const waits = starts || asks || GoWorkerLogic.taskStatus(task) === "paused_decision_needed";
  // An answer takes the question away, so the focus goes where opening a task leaves it.
  if (!waits && panel.contains(document.activeElement)) $("task-back").focus({ preventScroll: true });
  panel.hidden = !waits;
  if (!waits) {
    panel.replaceChildren();
    return;
  }
  if (starts) {
    patchChildren(panel, startQuestion(task));
    return;
  }
  if (asks) {
    patchChildren(panel, agentQuestion(task));
    const answer = panel.querySelector("textarea");
    if (answer && pathFocusTask === task.id) {
      pathFocusTask = "";
      answer.focus();
    }
    return;
  }
  const { question } = taskPaths.get(task.id) ?? {};
  const title = element("h3", "decision-title", t("paths.title"));
  title.id = "path-title";
  const names = (question?.missing ?? []).map(fieldName);
  const why = names.length
    ? tn("paths.question", { count: names.length, decision: decisionName(question.step), value: joinNames(names) })
    : t("paths.question_unknown");
  const actions = element("div", "path-actions");
  const url = `./tasks/${encodeURIComponent(task.id)}`;
  for (const path of question?.paths ?? []) {
    const name = pathName(path);
    const button = element("button", "action-button", path.name === GoWorkerLogic.elsePath ? t("paths.follow_other") : t("paths.follow", { path: name }));
    button.type = "button";
    button.dataset.path = `${question.step}/${path.name}`;
    if (path.finish) button.append(element("small", "", ` ${t("paths.ends")}`));
    button.onclick = () => sendAction(`${url}/path`, { decision: question.step, path: path.name }, t("paths.chosen", { id: task.id, path: name }));
    actions.append(button);
  }
  actions.append(stopTaskButton(task, url));
  patchChildren(panel, [title, element("p", "path-why", why), actions]);
  if (pathFocusTask === task.id && question?.paths?.length) {
    pathFocusTask = "";
    panel.querySelector("button").focus();
  }
}
