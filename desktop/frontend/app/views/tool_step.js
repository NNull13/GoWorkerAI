"use strict";

// A step that uses a tool of the team once, with no agent: what each input of the tool receives, and
// what to do when it fails. What the tool returns is the answer of the step, so the steps and the
// decisions after it read it like any other.

// The most bytes of what comes back from a tool, or from the tasks of another workflow.
const maxStepAnswer = 65536;
const taskFacts = ["task.id", "task.project"];

// The inputs of the actions that GoWorkerAI brings. Any tool that a step can use is an action too.
const builtinActions = {
  open_pull_request: {
    inputs: [{ name: "title", type: "string", optional: true }, { name: "body", type: "string", optional: true }, { name: "into", type: "string", optional: true }, { name: "branch", type: "string", optional: true }, { name: "draft", type: "boolean", optional: true }],
    outputs: [{ name: "url", type: "string" }, { name: "number", type: "integer" }, { name: "branch", type: "string" }, { name: "commit", type: "string" }],
  },
  merge: {
    inputs: [{ name: "into", type: "string", optional: true }, { name: "method", type: "string", optional: true, choices: ["merge", "squash"] }],
    outputs: [{ name: "into", type: "string" }, { name: "commit", type: "string" }],
  },
  ready_pull_request: {
    inputs: [{ name: "pull_request", type: "string" }],
    outputs: [{ name: "url", type: "string" }, { name: "number", type: "integer" }, { name: "commit", type: "string" }],
  },
};

const mailInputs = ["to", "subject", "body"].map((name) => ({ name, type: "string" }));

function connectionInputs({ kind }) {
  return kind === "mail" ? mailInputs : [{ name: "body", type: "string", description: t("tool_step.webhook_body") }];
}

// stepTools lists the tools that a step can use: the ones with code that are on, the mails and the webhooks.
function stepTools() {
  return [
    ...toolbox.functions.filter((fn) => fn.published).map(({ name, inputs, outputs, outside, description }) => ({ name, inputs, outputs, outside, text: description, code: true })),
    ...connections().filter(connectionActs).map((tool) => ({ name: tool.name, inputs: connectionInputs(tool), outputs: [], outside: true, text: connectionText(tool), code: false })),
  ].sort((a, b) => a.name.localeCompare(b.name));
}

function toolOfStep(step) {
  return stepChoices(step).find(({ name }) => name === step.tool);
}

// stepChoices lists what a step can use: a tool, or for an action also what GoWorkerAI brings.
function stepChoices({ type }) {
  if (type !== "action") return stepTools();
  const brought = Object.entries(builtinActions).map(([name, { inputs, outputs }]) => ({ name, inputs: inputs.map((input) => ({ ...input, description: t(`action.hint.${input.name}`) })), outputs, outside: name !== "merge", text: t(`action.about.${name}`), code: false }));
  return [...brought, ...stepTools()];
}

// usesTool says that a step carries out a tool or an action.
function usesTool({ type }) {
  return type === "tool" || type === "action";
}

// toolToEditor reads the settings of a tool or an action step. Its values stay as the configuration writes them
// until linkTools ties them to their fields.
function toolToEditor(step) {
  const made = { type: step.type, tool: step.action ?? step.tool ?? "", with: givenValues(step.with), goOn: step.on_failure === "continue", outputFields: [] };
  if (step.type === "action") Object.assign(made, { ask: step.approval ?? "always", askWhen: askRules(step.ask_when) });
  syncToolStep(made);
  return made;
}

// askRules are the rules that say when an action asks. They are drawn as the ones of a path.
function askRules({ match, rules = [] } = {}) {
  return newPath({ name: "ask", title: t("action.ask"), match: match ?? "all", rules: rules.length ? rules.map(({ field, is, value }) => newRule({ field, is, value })) : [newRule()] });
}

// givenValues reads what the inputs of a step receive.
function givenValues(given = {}) {
  return Object.fromEntries(Object.entries(given).map(([name, value]) => [name, value.from === undefined ? { fixed: value.value } : { from: value.from }]));
}

// syncToolStep gives the step the fields that its tool returns. A field that stays is still the same one.
function syncToolStep(step) {
  const outputs = toolOfStep(step)?.outputs ?? [];
  const fields = step.goOn ? [{ name: "ok", type: "boolean", always: true }, { name: "error", type: "string" }, ...outputs] : outputs;
  step.outputFields = fields.map(({ name, type, optional, always }) => ({ ...schemaToEditorField(name, { type, required: always || (!optional && !step.goOn), max_bytes: maxStepAnswer }), uid: step.outputFields.find((field) => field.name === name)?.uid ?? nextEditorUid() }));
}

// refreshToolSteps draws the open workflow again after its tools changed.
function refreshToolSteps() {
  if (!workflowEditorState) return;
  for (const { step } of GoWorkerLogic.placedSteps(workflowEditorState.steps)) if (usesTool(step)) syncToolStep(step);
  renderEditorSteps();
  if (workflowEditorState.open) focusFlow(workflowEditorState.open, ".tool-step-choice");
}

// linkTools ties what the inputs receive to the fields of the task and of the steps, so that they
// follow when a person renames one.
function linkTools({ inputs, steps }) {
  const placed = GoWorkerLogic.placedSteps(steps);
  for (const { step } of placed) {
    if (usesTool(step)) linkValues(step, inputs, placed);
  }
}

function linkValues(step, inputs, placed) {
  for (const [name, { from, ...value }] of Object.entries(step.with)) {
    if (from === undefined) continue;
    const { step: id, name: field } = GoWorkerLogic.ruleField(from);
    const fields = from.startsWith(GoWorkerLogic.inputField) ? inputs : placed.find((place) => place.step.id === id)?.step.outputFields;
    const linked = fields?.find((one) => one.name === (id ? field : from.slice(GoWorkerLogic.inputField.length)));
    step.with[name] = { ...value, source: taskFacts.includes(from) ? from : linked?.uid ?? `answer:${from}` };
  }
}

function typeOfField({ kind, integerEnum }) {
  return { number: "integer", decimal: "decimal", "yes-no": "boolean", list: "list" }[kind] ?? (integerEnum ? "integer" : "string");
}

// A text of a tool takes anything but a list, and a decimal takes a whole number. The input of another
// workflow takes only its own type.
function fitsInput(input, type) {
  if (input.exact || type === "list") return input.type === type;
  return input.type === "string" || input.type === type || (input.type === "decimal" && type === "integer");
}

// toolSourcesFor lists what an input can receive: [key, name, group, text of the configuration].
function toolSourcesFor(step, input) {
  const task = t("tool_step.from.task"), answers = t("tool_step.from.answers");
  const placed = GoWorkerLogic.placedSteps(workflowEditorState.steps);
  const list = workflowEditorState.inputs.filter((field) => field.name.trim() && fitsInput(input, typeOfField(field)))
    .map((field) => [field.uid, inputLabelText(field.name.trim()), task, GoWorkerLogic.inputField + field.name.trim()]);
  if (input.type === "string") for (const fact of taskFacts) list.push([fact, t(`tool_step.${fact.replace(".", "_")}`), task, fact]);
  for (const { id, type, sure } of earlierSteps(step)) {
    if (!sure || !["agent", "tool", "action", "workflow", "parallel"].includes(type)) continue;
    const { outputFields } = placed.find((place) => place.step.id === id).step;
    const by = GoWorkerLogic.inputLabel(id);
    // An answer with fields is read by field, unless the configuration asks for all of it.
    const whole = type === "agent" && !outputFields.length || step.with[input.name]?.source === `answer:${id}`;
    if (whole && input.type === "string") list.push([`answer:${id}`, t("tool_step.from.whole", { step: by }), answers, id]);
    for (const field of outputFields) {
      if (field.name.trim() && fitsInput(input, typeOfField(field))) list.push([field.uid, t("tool_step.from.field", { field: field.name.trim(), step: by }), answers, `${id}.${field.name.trim()}`]);
    }
  }
  return list;
}

// sameName finds what fills an input by itself: the data of the task with its name.
function sameName(input) {
  return workflowEditorState.inputs.find((field) => field.name.trim() === input.name && fitsInput(input, typeOfField(field)))?.uid ?? "";
}

function toolStepPayload(step) {
  const given = {};
  for (const input of toolOfStep(step)?.inputs ?? []) {
    const value = valuePayload(step.with[input.name], toolSourcesFor(step, input));
    if (value) given[input.name] = value;
  }
  const payload = { id: step.id, originalId: step.originalId, type: step.type, with: given, on_failure: step.goOn ? "continue" : "stop" };
  if (step.type === "tool") return { ...payload, tool: step.tool };
  const sources = ruleSources(step), { match, rules } = step.askWhen;
  return {
    ...payload, action: step.tool, approval: step.ask,
    ...(step.ask === "by_rule" && { ask_when: { match: rules.length > 1 ? match : "all", rules: rules.map((rule) => ({ field: ruleFieldText(rule, sources), is: rule.is, value: ruleValueText(rule, sources) })) } }),
  };
}

// valuePayload writes what an input receives, or nothing while nobody said it.
function valuePayload(value, sources) {
  if (!value) return null;
  if ("fixed" in value) return value.fixed === undefined ? null : { value: value.fixed };
  const source = sources.find(([key]) => key === value.source);
  return source ? { from: source[3] } : null;
}

// isGiven says that an input receives something.
function isGiven(value, sources, input) {
  return Boolean(!value ? sameName(input) : "fixed" in value ? value.fixed !== undefined && value.fixed !== "" : sources.some(([key]) => key === value.source));
}

// chooseStepTool puts a tool in a step. What an earlier step hands over with the name of an input goes to it.
function chooseStepTool(step, name) {
  step.tool = name;
  step.with = {};
  const tool = toolOfStep(step);
  for (const input of tool?.inputs ?? []) {
    const texts = toolSourcesFor(step, input);
    const found = !sameName(input) && texts.findLast(([, , , text]) => text.endsWith(`.${input.name}`) && !text.startsWith(GoWorkerLogic.inputField));
    if (found) step.with[input.name] = { source: found[0] };
  }
  if (!step.originalId) renameStep(step, name);
  syncToolStep(step);
  renderEditorSteps();
  focusFlow(step.uid, ".tool-step-choice");
}

// renameStep gives a new step the name of its tool. The steps that read it follow.
function renameStep(step, name) {
  const old = step.id;
  step.id = GoWorkerLogic.freeId(name, new Set(allStepIds().filter((id) => id !== old)));
  followStepId(old, step.id);
}

// followStepId writes the new ID of a step in the ones that read it.
function followStepId(old, id) {
  for (const { step: other } of GoWorkerLogic.placedSteps(workflowEditorState.steps)) {
    for (const key of ["from", "of"]) other[key] = other[key].map((ref) => (ref === old ? id : ref));
  }
}

function toolStepProblem(step) {
  const tool = toolOfStep(step);
  if (!tool) return t(step.tool ? "tool_step.gone" : step.type === "action" ? "action.required" : "tool_step.required", { name: step.tool });
  for (const input of tool.inputs) {
    if (!input.optional && !isGiven(step.with[input.name], toolSourcesFor(step, input), input)) return t("tool_step.input_required", { name: input.name });
  }
  if (step.ask !== "by_rule") return "";
  const sources = ruleSources(step);
  return step.askWhen.rules.map((rule) => ruleProblem(step, step.askWhen, rule, sources)).find(Boolean) ?? "";
}

// toolStepFields asks which tool, what it receives and what to do when it fails.
function toolStepFields(step) {
  const tools = stepChoices(step);
  const tool = toolOfStep(step);
  const known = !step.tool || tool;
  const acts = step.type === "action";
  const kind = t(`workflows.step.kind.${step.type}`);
  const choice = flowSelect(kind, [
    ["", t(acts ? "action.choose" : "tool_step.choose")], ...(known ? [] : [[step.tool, step.tool]]), ...tools.map(({ name }) => [name, acts ? actionName(name) : name]), ["+", t("tool_step.new")],
  ], step.tool, (name) => {
    if (name !== "+") return chooseStepTool(step, name);
    choice.value = step.tool;
    return openNewTool(choice, (made) => {
      if (workflowEditorState) chooseStepTool(step, made.name);
    }, true);
  });
  choice.className = "tool-step-choice";
  const pick = build("div", { className: "tool-step-pick" }, flowField(kind, choice), tool?.code && flowButton("text-button", t("tool_step.open"), () => openTool(tool.name)));
  const nodes = [pick, tool?.text && element("p", "tool-hint", tool.text)];
  if (tool) {
    if (tool.inputs.length) nodes.push(stepBlock("tool-step-in", t("tool_step.in"), t("tool_step.in_hint"), ...tool.inputs.map((input) => stepInput(step, input, toolSourcesFor(step, input)))));
    nodes.push(stepBlock("tool-step-out", t("tool_step.out"), t(step.outputFields.length ? "tool_step.out_hint" : "tool_step.out_nothing"), element("p", "tool-step-fields", step.outputFields.map(({ name }) => name).join(", "))));
    if (acts) nodes.push(pushWarning(step), askBlock(step));
    const fails = flowSelect(t("tool_step.fails"), [["stop", t(acts ? "action.fails.ask" : "tool_step.fails.stop")], ["continue", t("tool_step.fails.continue")]], step.goOn ? "continue" : "stop", (value) => {
      step.goOn = value === "continue";
      syncToolStep(step);
      renderEditorSteps();
      focusFlow(step.uid, ".tool-step-fails select");
    });
    nodes.push(stepBlock("tool-step-fails is-line", t("tool_step.fails"), tool.outside && !acts ? t("tool_step.once") : "", fails));
    if (tool.outside && !acts) nodes.push(unseenWarning(step));
  }
  nodes.push(stepProblem("tool"));
  return nodes.filter(Boolean);
}

// stepInput is one input of a tool, or of the workflow that gets the work, with what it receives
// and a note about it.
function stepInput(step, input, sources, note) {
  const id = `tool-step-${step.uid}-${input.name}`;
  const value = step.with[input.name];
  const redraw = (next) => {
    step.with[input.name] = next;
    renderEditorSteps();
    focusFlow(step.uid, `#${id}${"fixed" in next ? "-value" : ""}`);
  };
  const groups = [...new Set(sources.map(([, , group]) => group))];
  const select = build("select", { id, onchange: () => {
    if (select.value === "fixed") redraw({ fixed: input.type === "boolean" ? false : undefined });
    else if (select.value) redraw({ source: select.value });
    else {
      delete step.with[input.name];
      renderEditorSteps();
      focusFlow(step.uid, `#${id}`);
    }
  } }, !(input.exact && sameName(input)) && option("", input.optional ? t("tool_step.from.nothing") : t("tool_step.from.choose")),
  groups.map((group) => build("optgroup", { label: group }, sources.filter((source) => source[2] === group).map(([key, name]) => option(key, name)))),
  option("fixed", t("tool_step.from.fixed")));
  const chosen = !value ? sameName(input) : "fixed" in value ? "fixed" : value.source;
  select.value = [...sources.map(([key]) => key), "fixed"].includes(chosen) ? chosen : "";
  const fixed = value && "fixed" in value && exampleValue(`${id}-value`, input, value.fixed, (next) => { step.with[input.name] = { fixed: next }; });
  if (fixed) fixed.setAttribute("aria-label", t("tool_step.fixed_value", { name: input.name }));
  const problem = build("p", { id: `step-input-error-${step.uid}-${input.name}`, className: "field-error dynamic-field-error", role: "alert", hidden: true });
  const words = note && build("p", { id: `${id}-note`, className: "step-input-note" }, note);
  if (words) select.setAttribute("aria-describedby", `${id}-note`);
  return build("div", { className: "example-field" }, build("label", { htmlFor: id }, input.name), build("div", { className: "tool-step-value" }, select, fixed, words, problem), input.description && element("small", "", input.description));
}

// unseenWarning says that what the tool sends goes out without a person, and offers a review before it.
function unseenWarning(step) {
  const earlier = earlierSteps(step);
  if (earlier.some(({ type, sure }) => type === "approval" && sure)) return null;
  const { list, index } = placeOf(step);
  const review = earlier.some(({ type, sure }) => type === "agent" && sure);
  return build("div", { className: "review-warning" }, element("p", "", t("tool_step.unseen")),
    flowButton("action-button", t("action.make"), () => {
      Object.assign(step, { type: "action", ask: "always", askWhen: askRules() });
      renderEditorSteps();
      focusFlow(step.uid, ".action-ask select");
    }),
    review && flowButton("action-button", t("tool_step.add_review"), () => addStep("approval", list, index)));
}

// askBlock chooses when the action asks a person, and the rules that say so.
function askBlock(step) {
  const choices = ["always", "by_rule", "never"].map((when) => [when, t(`action.ask.${when}`)]);
  const ask = flowSelect(t("action.ask"), choices, step.ask, (value) => {
    step.ask = value;
    renderEditorSteps();
    focusFlow(step.uid, value === "by_rule" ? ".path-rule select" : ".action-ask select");
  });
  const block = stepBlock("action-ask", t("action.ask"), t(`action.ask_hint.${step.ask}`), ask);
  if (step.ask !== "by_rule") return block;
  const { askWhen } = step;
  const rules = build("div", { className: "action-rules" }, pathRules(step, askWhen), askWhen.rules.length < GoWorkerLogic.maxPathRules && flowButton("text-button", t("flow.rule.add"), () => {
    askWhen.rules.push(newRule());
    renderEditorSteps();
    focusFlow(askWhen.uid, ".path-rule:last-child select");
  }));
  rules.dataset.uid = askWhen.uid;
  block.append(rules);
  return block;
}

// pushWarning says that a pull request needs the branch of the task in the remote, which the rails forbid
// until a person allows it.
function pushWarning(step) {
  const { projects, push } = workflowEditorState;
  if (step.tool !== "open_pull_request" || push || GoWorkerLogic.pushAllowed(currentConfig, projects, workflowEditorState.originalName)) return null;
  return build("div", { className: "review-warning" }, element("p", "", t("action.push")), flowButton("action-button", t("action.push_allow"), () => {
    workflowEditorState.push = true;
    renderEditorSteps();
    focusFlow(step.uid, ".action-ask select");
    announceFlow(t("action.push_done"));
  }));
}
