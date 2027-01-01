"use strict";

// Decisions in the flow editor: the card of a decision with its paths and rules, the question that
// an agent answers for it, and where a step of a path moves or is copied to.

// What the cards on screen redraw in place when a field, a member or the end of a path changes.
let decisionRefreshers = [];

function refreshDecisions() {
  for (const refresh of decisionRefreshers) refresh();
}

function isElse(path) {
  return path.name === GoWorkerLogic.elsePath;
}

// pathTitle is how a person reads a path or a branch of the editor, also before it has a name.
function pathTitle(decision, path) {
  if (path.title.trim()) return path.title.trim();
  if (decision.branches) return t("flow.branch.untitled", { n: decision.branches.indexOf(path) + 1 });
  return isElse(path) ? t("paths.otherwise") : t("flow.path.untitled", { n: decision.paths.findIndex(({ uid }) => uid === path.uid) + 1 });
}

function newRule(fields) {
  return { source: "", field: "", is: "", value: "", asking: null, ...fields };
}

function newPath(fields) {
  return { uid: nextEditorUid(), name: "", label: "", title: "", match: "all", rules: [newRule()], steps: [], finish: false, folded: false, renaming: false, ...fields };
}

function newDecisionPaths() {
  return [newPath(), newPath({ name: GoWorkerLogic.elsePath, rules: [] })];
}

// decisionToEditor reads the paths of a decision step of the configuration, the else path last.
function decisionToEditor(step) {
  const paths = [...(step.paths ?? []), { ...step.else, name: GoWorkerLogic.elsePath }].map((path) => newPath({
    name: path.name,
    label: path.label ?? "",
    title: path.label || (isElse(path) ? "" : GoWorkerLogic.inputLabel(path.name)),
    match: path.match ?? "all",
    rules: (path.rules ?? []).map(({ field, is, value }) => newRule({ field, is, value })),
    steps: (path.steps ?? []).map(stepToEditorStep),
    finish: path.then === "finish",
  }));
  return { name: decisionName(step.id), paths, unknown: paths.find((path) => path.name === step.unknown)?.uid ?? "", trying: newTry() };
}

// linkRules ties each rule to the field that it reads, so the rule follows when a person renames it.
function linkRules({ inputs, steps }) {
  const placed = GoWorkerLogic.placedSteps(steps);
  for (const { step } of placed) {
    for (const rule of [...(step.paths ?? []), ...(step.askWhen ? [step.askWhen] : [])].flatMap((path) => path.rules)) {
      if (rule.field === GoWorkerLogic.filesField) {
        rule.source = GoWorkerLogic.filesField;
        continue;
      }
      const { step: id, name } = GoWorkerLogic.ruleField(rule.field);
      const fields = id ? placed.find((place) => place.step.id === id)?.step.outputFields : inputs;
      rule.source = fields?.find((field) => field.name === name)?.uid ?? "";
    }
  }
}

// decisionPayload writes a decision for applyWorkflowEdit.
function decisionPayload(step, stepPayload) {
  const names = GoWorkerLogic.pathNames(step.paths);
  const sources = ruleSources(step);
  const [last, ...paths] = step.paths.map((path, index) => {
    const title = isElse(path) ? path.title.trim() : pathTitle(step, path);
    return {
      name: names[index],
      label: title === GoWorkerLogic.inputLabel(names[index]) && title !== path.label ? "" : title,
      match: path.rules.length > 1 ? path.match : "all",
      rules: path.rules.map((rule) => ({ field: ruleFieldText(rule, sources), is: rule.is, value: ruleValueText(rule, sources) })),
      steps: path.steps.map(stepPayload),
      then: path.finish ? "finish" : "",
    };
  }).reverse();
  const { name: _, rules: __, ...otherwise } = last;
  return {
    id: step.id,
    originalId: step.originalId,
    type: "decision",
    paths: paths.reverse(),
    else: otherwise,
    unknown: names[step.paths.findIndex((path) => path.uid === step.unknown)] ?? "",
  };
}

// ---- What a rule looks at ------------------------------------------------------

// ruleSources lists the fields that the rules of a decision can read: the values of the task and the
// answers of the steps above. sure is false when a task can get to the decision without that answer.
// What is inside a parallel branch is only for that branch.
function ruleSources(decision) {
  const { inputs, steps } = workflowEditorState;
  const placed = GoWorkerLogic.placedSteps(steps);
  const at = placed.findIndex(({ step }) => step === decision);
  const around = GoWorkerLogic.branchAround(placed[at]);
  const near = (place) => [null, around].includes(GoWorkerLogic.branchAround(place)) && !place.step.branches?.includes(around);
  return [
    ...inputs.filter((field) => field.name.trim()).map((field) => ({ field, step: null, sure: true })),
    ...placed.slice(0, at).filter(near).flatMap((place) => place.step.outputFields
      // A rule separates the step from the field with a dot.
      .filter((field) => field.name.trim() && !field.name.includes(".") && field.kind !== "list")
      .map((field) => ({ field, step: place.step, sure: GoWorkerLogic.alwaysBefore(place, placed[at]) }))),
  ];
}

function sourceOf(rule, sources) {
  return sources.find(({ field }) => field.uid === rule.source);
}

function sourceName({ field, step }) {
  return step ? GoWorkerLogic.inputLabel(field.name.trim()) : inputLabelText(field.name.trim());
}

// ruleKind is how a rule compares: with a text, a number, one of some choices, or yes and no.
function ruleKind(rule, sources) {
  const { field } = sourceOf(rule, sources) ?? {};
  return !field ? "text" : field.integerEnum ? "number" : field.kind;
}

function fieldChoices(field) {
  return field.choices.split(",").map((choice) => choice.trim()).filter(Boolean);
}

function ruleFieldText(rule, sources) {
  const source = sourceOf(rule, sources);
  if (!source) return rule.source === GoWorkerLogic.filesField ? rule.source : rule.field;
  return `${source.step ? `${source.step.id}.` : GoWorkerLogic.inputField}${source.field.name.trim()}`;
}

function ruleValueText(rule, sources) {
  const numeric = ["number", "decimal"].includes(ruleKind(rule, sources));
  return (numeric && GoWorkerLogic.decimalText(rule.value)) || rule.value.trim();
}

// unsureText says why a rule cannot read a value, "" when it can.
function unsureText(source) {
  if (!source || source.sure) return "";
  return t("flow.rule.unsure", { value: sourceName(source), step: source.step.id });
}

// rulesWords says in words when a task follows a path, "" while a rule is not finished.
function rulesWords(decision, path) {
  const sources = ruleSources(decision);
  const words = path.rules.map((rule) => {
    const source = sourceOf(rule, sources);
    const files = rule.source === GoWorkerLogic.filesField;
    if (rule.asking || !rule.value.trim() || (!source && !files)) return "";
    const value = ruleKind(rule, sources) === "yes-no" ? t(`paths.${rule.value}`) : rule.value.trim();
    return `${files ? t("paths.files") : sourceName(source)} ${t(numberTests[rule.is] ?? `triggers.rule.${rule.is}`)} ${value}`;
  });
  return words.every(Boolean) ? joinNames(words, path.match === "any" ? "disjunction" : "conjunction") : "";
}

// ruleProblem says what a rule still needs before the workflow can be published.
function ruleProblem(decision, path, rule, sources) {
  if (rule.asking) return t("flow.ask.open", { path: pathTitle(decision, path) });
  const source = sourceOf(rule, sources);
  if (!source && rule.source !== GoWorkerLogic.filesField) return t("flow.rule.finish_field", { path: pathTitle(decision, path) });
  if (unsureText(source)) return unsureText(source);
  if (!rule.value.trim()) return t("flow.rule.finish_value", { path: pathTitle(decision, path) });
  if (["number", "decimal"].includes(ruleKind(rule, sources)) && GoWorkerLogic.decimalText(rule.value) === null) return t("input.decimal");
  return "";
}

// ---- Cards ---------------------------------------------------------------------

function flowButton(className, text, run) {
  const button = element("button", className, text);
  button.type = "button";
  button.onclick = run;
  return button;
}

function flowField(name, control) {
  const field = element("label", "form-field");
  field.append(element("span", "", name), control);
  return field;
}

function flowSelect(name, choices, value, change) {
  const select = element("select");
  select.append(...choices.map(([id, text]) => option(id, text)));
  select.value = value;
  select.setAttribute("aria-label", name);
  select.onchange = () => change(select.value);
  return select;
}

// cardMenu is the "…" of a card. It opens and closes with the keyboard like any fold.
function cardMenu(name, items) {
  const menu = element("details", "card-menu");
  const summary = element("summary", "icon-button", "⋯");
  summary.setAttribute("aria-label", name);
  const list = element("div", "card-menu-items");
  list.append(...items.map(([text, run, tone = ""]) => flowButton(`card-menu-item ${tone}`.trim(), text, () => {
    menu.open = false;
    run(summary);
  })));
  menu.append(summary, list);
  menuKeys(menu);
  return menu;
}

function announceFlow(text) {
  $("flow-announcement").textContent = text;
}

// focusFlow moves the focus to a control of the card with the uid, after the cards are drawn again:
// the first of the selectors that is there.
function focusFlow(uid, ...selectors) {
  const card = document.querySelector(`[data-uid="${uid}"]`);
  const control = selectors.map((selector) => card?.querySelector(selector)).find(Boolean);
  control?.focus();
  // A step that the panel does not show takes the focus on its card of the graph.
  if (!control || document.activeElement !== control) graphCardOf(uid)?.focus();
}

// decisionBody is the inside of the card of a decision.
function decisionBody(decision, branches) {
  const name = element("input", "decision-name");
  name.type = "text";
  name.maxLength = 60;
  name.autocomplete = "off";
  name.placeholder = t("flow.decision.placeholder");
  name.value = decision.name;
  name.oninput = () => renameDecision(decision, name.value);

  const paths = element("div", "decision-paths");
  paths.append(...decision.paths.map((path) => pathCard(decision, path, branches)));
  const add = flowButton("action-button add-step-btn", t("flow.path.add"), () => {
    const path = newPath();
    decision.paths.splice(-1, 0, path);
    renderEditorSteps();
    focusFlow(path.uid, ".path-title");
  });
  add.hidden = decision.paths.length > GoWorkerLogic.maxPaths;
  return [flowField(t("flow.decision.name"), name), paths, add, unknownField(decision), tryPanel(decision, paths)];
}

// renameDecision gives a decision the ID that its name makes. An empty name keeps the ID it had.
function renameDecision(decision, name, base = "decision") {
  decision.name = name;
  const kept = decision.originalId && (!name.trim() || name.trim() === decisionName(decision.originalId));
  const others = GoWorkerLogic.placedSteps(workflowEditorState.steps).map(({ step }) => step).filter((step) => step !== decision);
  decision.id = kept ? decision.originalId
    : GoWorkerLogic.freeId(GoWorkerLogic.idFromText(name) || base, new Set(others.map((step) => step.id)));
}

// unknownField chooses what happens when a value is missing. It shows only where one can be.
function unknownField(decision) {
  const select = element("select");
  const field = flowField(t("flow.unknown"), select);
  field.classList.add("decision-unknown");
  select.onchange = () => {
    decision.unknown = select.value;
    refreshDecisions();
  };
  const refresh = () => {
    const sources = ruleSources(decision);
    const optional = decision.paths.some((path) => path.rules.some((rule) => sourceOf(rule, sources)?.field.required === false));
    field.hidden = !optional && !decision.unknown;
    select.replaceChildren(option("", t("flow.unknown.wait")), ...decision.paths.map((path) => option(path.uid, pathTitle(decision, path))));
    select.value = decision.unknown;
  };
  refresh();
  decisionRefreshers.push(refresh);
  return field;
}

// pathCard draws a path: its name, when a task takes it, its steps and what comes after them.
function pathCard(decision, path, branches) {
  const card = element("section", `decision-path${path.finish ? " is-finish" : ""}`);
  card.dataset.uid = path.uid;
  const body = element("div", "decision-path-body");
  body.id = `path-body-${path.uid}`;
  body.hidden = path.folded;

  const toggle = flowButton("path-toggle", "", () => {
    path.folded = !path.folded;
    body.hidden = path.folded;
    drawToggle();
  });
  toggle.id = `path-toggle-${path.uid}`;
  toggle.setAttribute("aria-controls", body.id);
  const drawToggle = () => {
    toggle.setAttribute("aria-expanded", String(!path.folded));
    // An open path shows its steps, so only a folded one counts them.
    const steps = !path.folded ? "" : path.steps.length > 0 ? tn("workflows.steps_count", { count: GoWorkerLogic.placedSteps(path.steps).length }) : t("flow.path.no_steps");
    const rules = isElse(path) ? "" : rulesWords(decision, path);
    const arrow = element("span", "", path.folded ? "▸ " : "▾ ");
    arrow.setAttribute("aria-hidden", "true");
    toggle.replaceChildren(arrow, element("span", "", pathTitle(decision, path)),
      element("small", "path-when", [rules && t("flow.path.when", { rules }), steps].filter(Boolean).map((text) => ` · ${text}`).join("")));
  };
  drawToggle();
  // The heading repeats the rules, so it follows them as they change.
  body.oninput = body.onchange = drawToggle;
  card.setAttribute("role", "group");
  card.setAttribute("aria-labelledby", toggle.id);

  const head = element("div", "decision-path-head");
  const taken = element("small", "path-taken", t("flow.try.taken"));
  taken.hidden = true;
  head.append(toggle, taken, cardMenu(t("flow.path.menu", { path: pathTitle(decision, path) }), pathMenu(decision, path)));

  if (path.renaming || (!isElse(path) && !path.title)) body.append(flowField(t("flow.path.name"), pathNameField(decision, path, drawToggle)));
  if (!isElse(path)) body.append(...pathRules(decision, path));

  // Inside a parallel branch, a path that finishes only ends the branch.
  const only = GoWorkerLogic.branchAround({ branches }) ? "_branch" : "";
  const then = flowSelect(t("flow.then"), [["continue", t(`flow.then.continue${only}`)], ["finish", t(`flow.then.finish${only}`)]], path.finish ? "finish" : "continue", (value) => {
    path.finish = value === "finish";
    card.className = `decision-path${path.finish ? " is-finish" : ""}`;
    refreshDecisions();
  });
  body.append(...laneSteps(path, [...branches, { step: decision, path }]), flowField(t("flow.then"), then), reviewWarning((gap) => gap.path === path || (!gap.path && gap.steps === path.steps)), pathProblem(path));
  card.append(head, body);
  return card;
}

// pathNameField is the name of a path or of a branch. draw writes it where it shows.
function pathNameField(decision, path, draw) {
  const title = element("input", "path-title");
  title.type = "text";
  title.maxLength = 80;
  title.autocomplete = "off";
  const written = path.title;
  path.title = "";
  title.placeholder = pathTitle(decision, path);
  path.title = title.value = written;
  title.oninput = () => {
    path.title = title.value;
    draw();
  };
  title.onchange = () => {
    path.renaming = false;
    refreshDecisions();
  };
  return title;
}

// laneSteps draws the steps of a path or of a branch, which is the last one of inside, and what adds one.
function laneSteps(path, inside) {
  const steps = element("div", "steps-builder-list");
  steps.append(...path.steps.map((step, index) => stepCard(step, path.steps, index, inside)));
  const add = element("details", "path-add-step");
  const bar = element("div", "add-step-bar");
  const kinds = newStepKinds.filter((kind) => kindFits(kind, inside.map(({ step }) => step)));
  bar.append(...kinds.map((kind) => flowButton("action-button add-step-btn", t(`workflows.steps.add_${kind}`), () => addStep(kind, path.steps))));
  add.append(element("summary", "", t("flow.path.add_step")), bar);
  return [steps, add];
}

// kindFits says that a new step of a kind can go inside some steps: a decision not deeper than the daemon
// allows, and a parallel step in no branch.
function kindFits(kind, inside) {
  if (kind === "parallel") return !inside.some((step) => step.branches);
  return kind !== "decision" || inside.filter((step) => step.paths).length < GoWorkerLogic.maxDecisionDepth;
}

function pathProblem(path) {
  const problem = element("p", "field-error dynamic-field-error");
  problem.id = `path-error-${path.uid}`;
  problem.setAttribute("role", "alert");
  problem.hidden = true;
  return problem;
}

// pathMenu lists what a person can do with a path. The else path is always there, and always last.
function pathMenu(decision, path) {
  const { paths } = decision;
  const index = paths.indexOf(path);
  const move = (to) => {
    paths.splice(to, 0, ...paths.splice(index, 1));
    renderEditorSteps();
    focusFlow(path.uid, "summary");
    announceFlow(t("flow.path.moved", { path: pathTitle(decision, path), n: to + 1, total: paths.length }));
  };
  const rename = [t("flow.path.rename"), () => {
    Object.assign(path, { renaming: true, folded: false });
    renderEditorSteps();
    focusFlow(path.uid, ".path-title");
  }];
  if (isElse(path)) return [rename];
  return [
    ...(path.rules.length < GoWorkerLogic.maxPathRules ? [[t("flow.rule.add"), () => {
      path.rules.push(newRule());
      path.folded = false;
      renderEditorSteps();
      focusFlow(path.uid, ".path-rule:last-child select");
    }]] : []),
    rename,
    ...(index > 0 ? [[t("flow.path.up"), () => move(index - 1)]] : []),
    ...(index < paths.length - 2 ? [[t("flow.path.down"), () => move(index + 1)]] : []),
    ...(paths.length <= GoWorkerLogic.maxPaths ? [[t("flow.path.duplicate"), () => {
      const [copy] = copyPaths([path], new Set(allStepIds()), new Map());
      Object.assign(copy, { name: "", label: "", title: t("flow.path.copy", { path: pathTitle(decision, path) }), folded: false });
      paths.splice(index + 1, 0, copy);
      renderEditorSteps();
      focusFlow(copy.uid, ".path-toggle");
    }]] : []),
    ...(paths.length > 2 ? [[t("flow.path.delete"), (opener) => deletePath(decision, path, opener)]] : []),
  ];
}

// ---- Rules ---------------------------------------------------------------------

function pathRules(decision, path) {
  const rows = element("div", "path-rules");
  rows.setAttribute("role", "group");
  rows.setAttribute("aria-label", t("flow.rules", { path: pathTitle(decision, path) }));
  rows.append(...path.rules.map((rule, index) => ruleRow(decision, path, rule, index)));
  if (path.rules.length < 2) return [rows];
  const match = flowSelect(t("flow.match"), [["all", t("flow.match.all")], ["any", t("flow.match.any")]], path.match, (value) => { path.match = value; });
  return [flowField(t("flow.match"), match), rows];
}

const askQuestion = "ask";
const numberTests = { greater_than: "flow.rule.greater_than", less_than: "flow.rule.less_than" };

// ruleRow draws a rule: what to look at, how to compare it, and the value. The controls change in
// place when a field changes, so that a click on them is never lost.
function ruleRow(decision, path, rule, index) {
  const row = element("div", "path-rule");
  const line = element("div", "path-rule-line");
  const field = element("select");
  field.setAttribute("aria-label", t("triggers.rule.field", { number: index + 1 }));
  const test = element("select");
  test.setAttribute("aria-label", t("triggers.rule.test", { number: index + 1 }));
  test.onchange = () => { rule.is = test.value; };
  const holder = element("span", "path-rule-value");
  const note = element("small", "path-rule-note");
  note.id = `rule-note-${path.uid}-${index}`;
  field.setAttribute("aria-describedby", note.id);
  let shown = "";

  // An agent may leave out what it does not always hand over, and then nobody can decide.
  const always = flowButton("text-button", t("flow.rule.always"), () => {
    sourceOf(rule, ruleSources(decision)).field.required = true;
    renderEditorSteps();
    focusFlow(path.uid, `.path-rule:nth-child(${index + 1}) select`);
  });

  const refresh = () => {
    const sources = ruleSources(decision);
    const source = sourceOf(rule, sources);
    const canMiss = Boolean(source?.step && source.sure && !source.field.required);
    // A person can delete the field that the rule reads.
    const known = source || rule.source === GoWorkerLogic.filesField;
    fillSources(field, sources, Boolean(decision.paths));
    field.value = rule.asking ? askQuestion : known ? rule.source : "";
    const kind = ruleKind(rule, sources);
    const tests = GoWorkerLogic.ruleTests[kind];
    if (!tests.includes(rule.is)) rule.is = tests[0];
    // The value stays the same control while it takes the same kind of value.
    const next = JSON.stringify([kind, kind === "choice" && source.field.choices]);
    if (next !== shown) {
      test.replaceChildren(...tests.map((name) => option(name, t(numberTests[name] ?? `triggers.rule.${name}`))));
      holder.replaceChildren(ruleValue(rule, kind, source, index));
      shown = next;
    }
    test.value = rule.is;
    test.disabled = tests.length < 2;
    test.hidden = holder.hidden = !known;
    note.textContent = canMiss ? t("flow.rule.can_miss", { value: sourceName(source) }) : unsureText(source);
    always.hidden = !canMiss;
    note.hidden = !note.textContent;
  };
  field.onchange = () => {
    rule.asking = field.value === askQuestion ? newQuestion(decision) : null;
    if (!rule.asking) Object.assign(rule, { source: field.value, value: "" });
    renderEditorSteps();
    focusFlow(path.uid, `.path-rule:nth-child(${index + 1}) ${rule.asking ? ".ask-question" : ".path-rule-value > *"}`);
  };
  refresh();
  decisionRefreshers.push(refresh);

  line.append(field, test, holder);
  if (path.rules.length > 1) {
    const remove = flowButton("icon-close", "×", () => {
      path.rules.splice(index, 1);
      renderEditorSteps();
      focusFlow(path.uid, `.path-rule:nth-child(${Math.max(index, 1)}) select`);
    });
    remove.setAttribute("aria-label", t("triggers.rule.remove", { number: index + 1 }));
    line.append(remove);
  }
  row.append(line, note, always, ...(rule.asking ? [questionForm(decision, path, rule)] : []));
  return row;
}

// fillSources lists what a rule can look at, in groups. What a task may not have by then shows apart
// and cannot be chosen. Only a decision can look at the files, or ask an agent.
function fillSources(select, sources, decides) {
  const group = (name, some) => {
    const node = element("optgroup");
    node.label = name;
    node.append(...some.map((source) => {
      const item = option(source.field.uid, source.step ? t("flow.rule.answer", { value: sourceName(source), step: source.step.id }) : sourceName(source));
      item.disabled = !source.sure;
      return item;
    }));
    return node;
  };
  const groups = [
    ["flow.look.task", sources.filter(({ step }) => !step)],
    ["flow.look.answers", sources.filter(({ step, sure }) => step && sure)],
    ["flow.look.unavailable", sources.filter(({ sure }) => !sure)],
  ].filter(([, some]) => some.length > 0).map(([name, some]) => group(t(name), some));
  const start = option("", t("flow.look"));
  start.disabled = true;
  select.replaceChildren(start, ...groups, ...(decides ? [option(GoWorkerLogic.filesField, t("paths.files")), option(askQuestion, t("flow.ask"))] : []));
}

// ruleValue is the control for the value that a rule compares with.
function ruleValue(rule, kind, source, index) {
  const choices = kind === "choice" ? fieldChoices(source.field).map((choice) => [choice, choice])
    : kind === "yes-no" ? [["true", t("paths.true")], ["false", t("paths.false")]] : null;
  const control = element(choices ? "select" : "input");
  control.setAttribute("aria-label", t("flow.rule.value", { number: index + 1 }));
  if (choices) {
    const start = option("", t("flow.rule.choose"));
    start.disabled = true;
    control.append(start, ...choices.map(([id, text]) => option(id, text)));
    // The rules of the daemon ignore case, so a choice written another way is the same one.
    rule.value = choices.find(([id]) => id.toLowerCase() === rule.value.toLowerCase())?.[0] ?? "";
  } else {
    control.type = "text";
    control.maxLength = 512;
    control.autocomplete = "off";
    control.placeholder = t(kind === "text" ? "flow.rule.text" : "flow.rule.number");
    if (kind !== "text") control.inputMode = "decimal";
  }
  control.value = rule.value;
  control.oninput = () => { rule.value = control.value; };
  return control;
}

// ---- A new question ------------------------------------------------------------

// answerers are the agent steps that every task runs before the decision.
function answerers(decision) {
  const placed = GoWorkerLogic.placedSteps(workflowEditorState.steps);
  const at = placed.findIndex(({ step }) => step === decision);
  return placed.slice(0, at).filter((place) => place.step.type === "agent" && GoWorkerLogic.alwaysBefore(place, placed[at])).map(({ step }) => step);
}

function newQuestion(decision) {
  // A step that already gives answers takes one more without losing its report.
  const step = answerers(decision).findLast((agent) => agent.outputFields.length > 0);
  return { question: "", answerer: step?.uid ?? "", kind: "choice", choices: "", name: "", split: true };
}

// questionForm asks what an agent has to find out for a rule.
function questionForm(decision, path, rule) {
  const ask = rule.asking;
  const form = element("div", "ask-form flow-ask");
  form.setAttribute("role", "group");
  form.setAttribute("aria-label", t("flow.ask"));
  const text = (key, className, placeholder) => {
    const input = element("input", className);
    input.type = "text";
    input.autocomplete = "off";
    input.maxLength = 512;
    input.placeholder = t(placeholder);
    input.value = ask[key];
    input.oninput = () => { ask[key] = input.value; };
    return input;
  };
  const agents = answerers(decision);
  const cost = element("small", "path-rule-note");
  const choices = flowField(t("workflows.inputs.choices"), text("choices", "ask-choices", "workflows.inputs.choices_placeholder"));
  const split = element("label", "inline-check");
  const splitBox = element("input");
  splitBox.type = "checkbox";
  splitBox.checked = ask.split;
  splitBox.onchange = () => { ask.split = splitBox.checked; };
  split.append(splitBox, element("span", "", t("flow.ask.split")));
  const draw = () => {
    const agent = agents.find((step) => step.uid === ask.answerer);
    cost.textContent = !agent ? t("flow.ask.cost") : agent.outputFields.length === 0 ? t("flow.ask.report", { step: agent.id }) : "";
    cost.hidden = !cost.textContent;
    choices.hidden = split.hidden = ask.kind !== "choice";
  };
  const change = (key) => (value) => {
    ask[key] = value;
    draw();
  };
  const problem = element("p", "field-error");
  problem.setAttribute("role", "alert");
  problem.hidden = true;
  const actions = element("div", "add-step-bar");
  actions.append(
    flowButton("action-button action-primary", t("flow.ask.add"), () => {
      const refused = questionProblem(decision, ask);
      problem.textContent = refused;
      problem.hidden = !refused;
      if (!refused) addQuestion(decision, path, rule);
    }),
    flowButton("action-button", t("flow.cancel"), () => {
      rule.asking = null;
      renderEditorSteps();
      focusFlow(path.uid, ".path-rule select");
    }),
  );
  const kinds = ["choice", "yes-no", "decimal", "text"].map((kind) => [kind, t(`flow.ask.kind.${kind}`)]);
  form.append(
    flowField(t("flow.ask.question"), text("question", "ask-question", "flow.ask.example")),
    flowField(t("flow.ask.who"), flowSelect(t("flow.ask.who"), [...agents.map((step) => [step.uid, step.id]), ["", t("flow.ask.new_step")]], ask.answerer, change("answerer"))),
    cost,
    flowField(t("flow.ask.kind"), flowSelect(t("flow.ask.kind"), kinds, ask.kind, change("kind"))),
    choices, split,
    flowField(t("flow.ask.name"), text("name", "ask-name", "flow.ask.name_example")),
    problem, actions,
  );
  draw();
  return form;
}

// distinctChoices reads the choices that a person writes. Rules ignore case, so two that differ only
// in it are the same one.
function distinctChoices(text) {
  const choices = fieldChoices({ choices: text });
  return choices.filter((choice, index) => choices.findIndex((other) => other.toLowerCase() === choice.toLowerCase()) === index);
}

function questionProblem(decision, ask) {
  if (!ask.question.trim()) return t("flow.ask.question_required");
  if (ask.kind !== "choice") return "";
  const choices = distinctChoices(ask.choices);
  if (choices.length < 2) return t("flow.ask.choices_required");
  if (ask.split && decision.paths.length - 2 + choices.length > GoWorkerLogic.maxPaths) return t("flow.path.limit", { max: GoWorkerLogic.maxPaths });
  return "";
}

// addQuestion gives the question to a step above the decision, or to a new one right before it, and
// makes the rule read the answer. The answer is optional: an agent that is not sure leaves it out,
// and the task does what the decision says for a missing value.
function addQuestion(decision, path, rule) {
  const { question, answerer, kind, name, split, choices } = rule.asking;
  let agent = answerers(decision).find((step) => step.uid === answerer);
  if (!agent) {
    agent = newEditorStep("agent", readingProfile());
    agent.id = GoWorkerLogic.nextStepId("agent", allStepIds());
    const { list, index } = placeOf(decision);
    list.splice(index, 0, agent);
  }
  const id = GoWorkerLogic.idFromText(name || question).slice(0, 40).replace(/-$/, "") || "answer";
  const field = {
    ...newEditorField(),
    name: GoWorkerLogic.freeId(id, new Set(agent.outputFields.map((other) => other.name.trim()))),
    kind,
    required: false,
    choices: kind === "choice" ? distinctChoices(choices).join(", ") : "",
  };
  agent.outputFields.push(field);
  agent.prompt = [agent.prompt.trim(), t("flow.ask.prompt", { question: question.trim(), name: field.name })].filter(Boolean).join("\n\n");
  Object.assign(rule, { asking: null, source: field.uid, is: GoWorkerLogic.ruleTests[kind][0], value: "" });
  if (kind === "choice" && split) {
    const [first, ...rest] = fieldChoices(field);
    rule.value = first;
    path.title ||= GoWorkerLogic.inputLabel(first);
    decision.paths.splice(decision.paths.indexOf(path) + 1, 0, ...rest.map((choice) => newPath({
      title: GoWorkerLogic.inputLabel(choice), rules: [newRule({ source: field.uid, is: rule.is, value: choice })],
    })));
  }
  renderEditorSteps();
  focusFlow(path.uid, ".path-rule-value > *");
  announceFlow(t("flow.ask.added", { step: agent.id }));
}

// readingProfile is the first profile that cannot change files, because a question needs no more.
function readingProfile() {
  const profiles = profileOptionsList(currentConfig, "").map(({ value }) => value);
  return profiles.find((profile) => !canEditFiles(profile)) ?? profiles[0] ?? "";
}

// ---- Trying a decision ---------------------------------------------------------

// newTry holds what a person types to try a decision, by the uid of each field that the rules read.
function newTry() {
  return { open: false, values: {} };
}

// tryPanel asks the daemon which path some values take. It runs no agent and stores nothing.
function tryPanel(decision, paths) {
  const { trying } = decision;
  const panel = element("details", "decision-try");
  panel.open = trying.open;
  panel.ontoggle = () => { trying.open = panel.open; };
  const fields = element("div", "try-fields");
  const result = element("p", "try-result");
  result.setAttribute("role", "status");
  const show = (text, tone, taken) => {
    result.textContent = text;
    result.className = `try-result${tone ? ` tone-${tone}` : ""}`;
    [...paths.children].forEach((card, index) => {
      card.classList.toggle("is-taken", index === taken);
      card.querySelector(".path-taken").hidden = index !== taken;
    });
  };
  const run = flowButton("action-button", t("flow.try.run"), () => tryDecision(decision, run, show));
  const refresh = () => {
    const sources = ruleSources(decision);
    const read = new Set(decision.paths.flatMap((path) => path.rules.map((rule) => rule.source)));
    fields.replaceChildren(
      ...sources.filter(({ field }) => read.has(field.uid)).map((source) => tryField(trying, source)),
      ...(read.has(GoWorkerLogic.filesField) ? [flowField(t("paths.files"), tryControl(trying, GoWorkerLogic.filesField, element("input"), t("flow.try.files")))] : []),
    );
    run.disabled = fields.children.length === 0;
  };
  refresh();
  // An answer about other rules or values is no answer.
  decisionRefreshers.push(() => {
    refresh();
    show("");
  });
  panel.oninput = paths.oninput = () => show("");
  panel.append(element("summary", "", t("flow.try")), element("p", "path-rule-note", t("flow.try.hint")), fields, run, result);
  return panel;
}

function tryField(trying, { field, step }) {
  const choices = field.kind === "yes-no" ? [["true", t("paths.true")], ["false", t("paths.false")]]
    : field.kind === "choice" ? fieldChoices(field).map((choice) => [choice, choice]) : null;
  const control = element(choices ? "select" : "input");
  if (choices) control.append(option("", t("flow.try.empty")), ...choices.map(([id, text]) => option(id, text)));
  else if (field.kind !== "text") control.inputMode = "decimal";
  return flowField(sourceName({ field, step }), tryControl(trying, field.uid, control, t("flow.try.empty")));
}

function tryControl(trying, uid, control, placeholder) {
  control.value = trying.values[uid] ?? "";
  control.placeholder = placeholder;
  control.oninput = () => { trying.values[uid] = control.value; };
  return control;
}

// tryBody writes a try as JSON text, which keeps every digit of a number. A field that is empty is
// left out, so it counts as missing. It gives null when a number is not one.
function tryBody(decision) {
  const sources = ruleSources(decision);
  const entries = [];
  const rules = new Map(decision.paths.flatMap((path) => path.rules).map((rule) => [rule.source, rule]));
  for (const [uid, rule] of rules) {
    const value = (decision.trying.values[uid] ?? "").trim();
    // A task always knows its files, also when it changed none.
    if (!value && uid !== GoWorkerLogic.filesField) continue;
    const kind = ruleKind(rule, sources);
    let json = JSON.stringify(value);
    if (uid === GoWorkerLogic.filesField) json = JSON.stringify(value.split(",").map((file) => file.trim()).filter(Boolean));
    else if (kind === "yes-no") json = value;
    else if (["number", "decimal"].includes(kind)) json = GoWorkerLogic.decimalText(value);
    if (json === null) return null;
    entries.push(`${JSON.stringify(ruleFieldText(rule, sources))}:${json}`);
  }
  // The steps say nothing about the choice.
  const payload = decisionPayload(decision, () => null);
  for (const path of [...payload.paths, payload.else]) path.steps = [];
  const { workflows } = GoWorkerLogic.applyWorkflowEdit({}, { isNew: true, name: "try", steps: [payload] });
  return `{"decision":${JSON.stringify(workflows.try.steps[0])},"values":{${entries.join()}}}`;
}

async function tryDecision(decision, button, show) {
  clearWorkflowDrawerErrors();
  const place = GoWorkerLogic.placedSteps(workflowEditorState.steps).find(({ step }) => step === decision);
  if (!validateDecision(place)) return;
  const body = tryBody(decision);
  if (body === null) {
    show(t("input.decimal"), "red");
    return;
  }
  button.disabled = true;
  try {
    const answer = await request("./decisions/try", post(body));
    // Somebody who goes on writing meanwhile has other rules or values by now.
    if (tryBody(decision) !== body) return;
    const missing = joinNames((answer.missing ?? []).map(fieldName));
    if (answer.path) show(decisionReason(answer), "green", GoWorkerLogic.pathNames(decision.paths).indexOf(answer.path));
    else show(tn("flow.try.waits", { count: answer.missing?.length ?? 0, value: missing }), "amber");
  } catch (error) {
    show(errorText(error), "red");
  } finally {
    button.disabled = false;
  }
}

// ---- Reviews -------------------------------------------------------------------

function canEditFiles(profile) {
  return ["edit", "edit_and_run"].includes(currentConfig?.profiles?.[profile]?.access);
}

function editsFiles(step) {
  if (step.type !== "agent") return false;
  if (!step.role) return canEditFiles(step.profile);
  return Object.entries(currentConfig?.team ?? {}).some(([name, member]) => member.role === step.role && canEditFiles(member.profile || name));
}

// reviewGaps finds the changes that reach the end of the task without a review. Outside parallel
// branches, a workflow with no decision may have them, as the daemon allows.
function reviewGaps() {
  const { steps } = workflowEditorState;
  const gaps = GoWorkerLogic.missingReviews(steps, editsFiles);
  return steps.some((step) => step.paths) ? gaps : gaps.filter(({ branch }) => branch);
}

// reviewWarning warns of the gap that shows accepts, with one button that fixes it.
function reviewWarning(shows) {
  const box = element("div", "review-warning");
  const text = element("p");
  text.id = `review-warning-${nextEditorUid()}`;
  const button = flowButton("action-button review-fix", "", () => addStep("approval", reviewPlace(reviewGaps().find(shows))));
  button.setAttribute("aria-describedby", text.id);
  box.append(text, button);
  const refresh = () => {
    const gap = reviewGaps().find(shows);
    box.hidden = !gap;
    if (!gap) return;
    const flow = workflowEditorState.steps, below = reviewPlace(gap) === flow;
    text.textContent = t(gap.path?.rules ? "flow.review.path" : gap.path ? "flow.review.branch" : gap.steps === flow ? "flow.review.flow" : "flow.review.ends");
    button.textContent = t(!below ? (gap.path?.rules || !gap.path ? "flow.review.add_path" : "flow.review.add_branch") : gap.branch ? "flow.review.add_join" : gap.path ? "flow.review.add_below" : "flow.review.add_flow");
  };
  refresh();
  decisionRefreshers.push(refresh);
  return box;
}

// reviewPlace is the list whose end takes the review of a gap: where the ways of the task join, or
// the path itself when nothing to review runs on every way, because a review needs one that always does.
function reviewPlace({ path, steps }) {
  // The review is there while the steps are read.
  const review = { type: "approval" };
  steps.push(review);
  const placed = GoWorkerLogic.placedSteps(workflowEditorState.steps);
  steps.pop();
  const at = placed.findIndex(({ step }) => step === review);
  return placed.slice(0, at).some((place) => ["agent", "parallel"].includes(place.step.type) && GoWorkerLogic.alwaysBefore(place, placed[at])) ? steps : path.steps;
}

// ---- Moving, copying and deleting ----------------------------------------------

function allStepIds() {
  return GoWorkerLogic.placedSteps(workflowEditorState.steps).map(({ step }) => step.id);
}

// placeOf finds the list that holds a step and its position there.
function placeOf(step) {
  const lists = [workflowEditorState.steps, ...GoWorkerLogic.placedSteps(workflowEditorState.steps)
    .flatMap((place) => GoWorkerLogic.lanesOf(place.step).map((path) => path.steps))];
  const list = lists.find((steps) => steps.includes(step));
  return { list, index: list.indexOf(step) };
}

// decisionLevels counts how many decisions of a list hold each other.
function decisionLevels(steps) {
  return Math.max(0, ...steps.map((step) => Number(Boolean(step.paths)) + decisionLevels(GoWorkerLogic.lanesOf(step).flatMap((path) => path.steps))));
}

// stepFits says that a step can go inside some others: never inside itself, nor where a decision or a
// parallel step that it is or holds is not allowed.
function stepFits(moved, inside) {
  const levels = inside.filter((step) => step.paths).length + decisionLevels([moved]);
  return !inside.includes(moved) && levels <= GoWorkerLogic.maxDecisionDepth && !(GoWorkerLogic.holdsParallel([moved]) && inside.some((step) => step.branches));
}

// stepPlaces lists where a step can go: the end of the workflow, the end of a path or a branch, or right
// below the decision or the parallel step that holds it.
function stepPlaces(moved) {
  const { steps } = workflowEditorState;
  const places = GoWorkerLogic.placedSteps(steps).filter(({ step }) => GoWorkerLogic.lanesOf(step).length && step !== moved).flatMap(({ step, branches }) => {
    const { list, index } = placeOf(step);
    const around = branches.map((branch) => branch.step);
    return [
      ...GoWorkerLogic.lanesOf(step).map((path) => ({
        inside: [...around, step], list: path.steps, index: path.steps.length,
        name: t("paths.step", { decision: decisionTitle(step), path: pathTitle(step, path) }),
      })),
      { inside: around, list, index: index + 1, name: t("flow.place.below", { decision: decisionTitle(step) }) },
    ];
  });
  // Below the last decision is the end of the workflow.
  const end = { inside: [], list: steps, index: steps.length, name: t("flow.place.end") };
  return [...places.filter(({ list, index }) => list !== steps || index < steps.length), end].filter(({ inside }) => stepFits(moved, inside));
}

function decisionTitle(step) {
  return step.name.trim() || decisionName(step.id);
}

function stepTitle(step) {
  return step.paths || step.branches ? decisionTitle(step) : step.id;
}

// stepMenu offers to move, copy or remove a step.
function stepMenu(step, remove) {
  const own = placeOf(step);
  const others = stepPlaces(step).filter(({ list, index }) => list !== own.list || ![own.index, own.index + 1].includes(index));
  const below = { list: own.list, index: own.index + 1, name: t("flow.place.next") };
  const place = (title, places, apply) => (opener) => openFlowDialog({
    title, opener, places,
    actions: [["action-primary", title, (chosen) => {
      const placed = apply(chosen);
      cleanStepRefs(workflowEditorState.steps);
      renderEditorSteps();
      focusFlow(placed.uid, ".step-menu > summary");
      announceFlow(t("flow.step.placed", { step: stepTitle(placed), place: chosen.name }));
    }]],
  });
  return cardMenu(t("flow.step.menu", { step: stepTitle(step) }), [
    ...(own.index > 0 ? [[t("flow.path.up"), () => moveStep(step, -1, ".step-menu > summary")]] : []),
    ...(own.index < own.list.length - 1 ? [[t("flow.path.down"), () => moveStep(step, 1, ".step-menu > summary")]] : []),
    ...(others.length > 0 ? [[t("flow.step.move"), place(t("flow.step.move_title", { step: stepTitle(step) }), others, ({ list, index }) => {
      moveTo(step, list, index);
      return step;
    })]] : []),
    [t("flow.step.duplicate"), place(t("flow.step.duplicate_title", { step: stepTitle(step) }), [below, ...others], ({ list, index }) => {
      const [copy] = copySteps([step], new Set(allStepIds()), new Map());
      list.splice(index, 0, copy);
      return copy;
    })],
    [t("workflows.step.remove"), remove, "is-danger"],
  ]);
}

// copySteps copies steps with IDs of their own. What a copy names inside itself points to the copy.
function copySteps(steps, used, renamed) {
  return steps.map((step) => {
    const copy = { ...step, uid: nextEditorUid(), id: GoWorkerLogic.freeId(step.id.replace(/-\d+$/, ""), used) };
    used.add(copy.id);
    renamed.set(step.id, copy.id);
    copy.outputFields = copyFields(step.outputFields, renamed);
    if (step.with) copy.with = Object.fromEntries(Object.entries(step.with).map(([name, value]) => [name, value.source ? { ...value, source: copiedSource(value.source, renamed) } : { ...value }]));
    if (step.forEach) copy.forEach = renamed.get(step.forEach) ?? step.forEach;
    copy.from = step.from.map((id) => renamed.get(id) ?? id);
    copy.of = step.of.map((id) => renamed.get(id) ?? id);
    copy.revise = renamed.get(step.revise) ?? step.revise;
    if (step.rework) copy.rework = { ...step.rework, step: renamed.get(step.rework.step) ?? step.rework.step, field: renamed.get(step.rework.field) ?? "" };
    if (step.paths) {
      copy.name = decisionName(copy.id);
      copy.paths = copyPaths(step.paths, used, renamed);
      copy.unknown = renamed.get(step.unknown) ?? "";
      copy.trying = newTry();
    }
    if (step.askWhen) [copy.askWhen] = copyPaths([step.askWhen], used, renamed);
    if (step.branches) {
      copy.name = decisionName(copy.id);
      copy.branches = step.branches.map((branch) => ({ ...branch, uid: nextEditorUid(), steps: copySteps(branch.steps, used, renamed) }));
    }
    return copy;
  });
}

function copyFields(fields, renamed) {
  return fields.map((field) => {
    const uid = nextEditorUid();
    renamed.set(field.uid, uid);
    return { ...field, uid, ...(field.fields && { fields: copyFields(field.fields, renamed) }) };
  });
}

// copiedSource is what an input of a copied step receives: a field, a part of an item, or a whole answer.
function copiedSource(source, renamed) {
  const [, kind, id] = /^(item:|answer:)?(.*)$/s.exec(source);
  return (kind ?? "") + (renamed.get(id) ?? id);
}

function copyPaths(paths, used, renamed) {
  return paths.map((path) => {
    const uid = nextEditorUid();
    renamed.set(path.uid, uid);
    return {
      ...path, uid,
      rules: path.rules.map((rule) => ({ ...rule, asking: null, source: renamed.get(rule.source) ?? rule.source })),
      steps: copySteps(path.steps, used, renamed),
    };
  });
}

// deletePath takes away a path of a decision, or a branch of a parallel step.
function deletePath(decision, path, opener) {
  const lanes = GoWorkerLogic.lanesOf(decision);
  const remove = (kept) => {
    const { list, index } = placeOf(decision);
    list.splice(index + 1, 0, ...kept);
    lanes.splice(lanes.indexOf(path), 1);
    if (decision.unknown === path.uid) decision.unknown = "";
    cleanStepRefs(workflowEditorState.steps);
    renderEditorSteps();
    focusFlow(decision.uid, ".path-toggle");
    announceFlow(t("flow.deleted", { name: pathTitle(decision, path) }));
  };
  const title = decision.branches ? t("flow.branch.delete_title", { branch: pathTitle(decision, path) }) : t("flow.path.delete_title", { path: pathTitle(decision, path) });
  askAboutSteps({ title, steps: path.steps, keep: t(decision.branches ? "flow.branch.keep" : "flow.delete.keep"), opener, remove });
}

// deleteDecision takes away a decision or a parallel step, with what it holds.
function deleteDecision(decision, opener) {
  const steps = GoWorkerLogic.lanesOf(decision).flatMap((path) => path.steps);
  const remove = (kept) => {
    const { list, index } = placeOf(decision);
    removeStep(list, index, kept);
    announceFlow(t("flow.deleted", { name: decisionTitle(decision) }));
  };
  const title = decision.branches ? t("flow.parallel.delete_title", { name: decisionTitle(decision) }) : t("flow.decision.delete_title", { decision: decisionTitle(decision) });
  askAboutSteps({ title, steps, keep: t(decision.branches ? "flow.parallel.keep" : "flow.delete.keep"), opener, remove });
}

// askAboutSteps never drops the steps of what goes away without asking. keep names what saves them.
function askAboutSteps({ title, steps, keep, opener, remove }) {
  if (steps.length === 0) {
    remove([]);
    return;
  }
  openFlowDialog({
    title, opener,
    text: tn("flow.delete.steps", { count: GoWorkerLogic.placedSteps(steps).length }),
    actions: [["action-primary", keep, () => remove(steps)], ["action-danger", t("flow.delete.all"), () => remove([])]],
  });
}

// openFlowDialog asks before a change. An action gets the chosen place, if there are any. items lists what
// the change does, and stay names the button that changes nothing.
function openFlowDialog({ title, text, items = [], places, actions, stay = t("flow.cancel"), opener }) {
  const dialog = $("flow-dialog");
  $("flow-dialog-title").textContent = title;
  const body = [];
  let chosen = 0;
  if (text) body.push(element("p", "", text));
  if (items.length) body.push(build("ul", {}, items.map((item) => element("li", "", item))));
  if (places) {
    const names = places.map(({ name }, index) => [String(index), name]);
    body.push(flowField(t("flow.place"), flowSelect(t("flow.place"), names, "0", (value) => { chosen = Number(value); })));
  }
  $("flow-dialog-body").replaceChildren(...body);
  let acted = false;
  $("flow-dialog-actions").replaceChildren(
    ...actions.map(([tone, name, run]) => flowButton(`action-button ${tone}`, name, () => {
      acted = true;
      dialog.close();
      run(places?.[chosen]);
    })),
    flowButton("action-button", stay, () => dialog.close()),
  );
  dialog.onclose = () => {
    if (!acted) opener?.focus();
  };
  dialog.showModal();
}
