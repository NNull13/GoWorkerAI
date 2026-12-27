"use strict";

// A step that sends work to another workflow: where it goes, one task or one for each item of a list,
// what each task receives, and whether this task waits for them. What came of them is the answer of
// the step, so the steps and the decisions after it read it like any other.

const itemSource = "item:";

// sendToEditor reads the settings of a send step. Its values stay as the configuration writes them
// until linkSends ties them to their fields.
function sendToEditor(step) {
  const made = { target: step.workflow ?? "", project: step.project ?? "", forEach: step.for_each ?? "", with: givenValues(step.with), wait: step.wait !== false, goOn: step.on_failure === "continue", outputFields: [] };
  syncSendStep(made);
  return made;
}

// syncSendStep gives the step the answers that come back. A field that stays is still the same one.
function syncSendStep(step) {
  const back = !step.wait ? batchResults.slice(0, 1) : step.forEach ? batchResults : [...batchResults, ...["task", "status", "branch", "result"].map((name) => [name, "string"])];
  step.outputFields = batchFields(back, step.outputFields);
}

// What comes back from the tasks that a step waited for, or from the branches of a parallel step.
const batchResults = [["total", "integer"], ["succeeded", "integer"], ["failed", "integer"], ["ok", "boolean"]];

function batchFields(results, before) {
  return results.map(([name, type]) => ({ ...schemaToEditorField(name, { type, required: true, max_bytes: maxStepAnswer }), uid: before.find((field) => field.name === name)?.uid ?? nextEditorUid() }));
}

// sendInputs lists what the workflow that gets the work asks for. The kinds must be the same ones.
function sendInputs(step) {
  return Object.entries(currentConfig?.workflows?.[step.target]?.inputs ?? {}).sort(([a], [b]) => a.localeCompare(b))
    .map(([name, { type, required, enum: choices, max_bytes: most }]) => ({ name, type, optional: !required, choices, most, exact: true }));
}

// sendLists lists the lists that an agent always answers before the step.
function sendLists(step) {
  const placed = GoWorkerLogic.placedSteps(workflowEditorState.steps);
  return earlierSteps(step).filter(({ type, sure }) => type === "agent" && sure).flatMap(({ id }) => (
    placed.find((place) => place.step.id === id).step.outputFields.filter(({ kind, name }) => kind === "list" && name.trim()).map((field) => ({ field, step: id }))));
}

function listOfSend(step) {
  return sendLists(step).find(({ field }) => field.uid === step.forEach);
}

// sendSourcesFor lists what an input can receive: the parts of each item first, then the rest.
function sendSourcesFor(step, input) {
  const items = (listOfSend(step)?.field.fields ?? []).filter((field) => field.name.trim() && fitsInput(input, typeOfField(field)))
    .map((field) => [itemSource + field.uid, inputLabelText(field.name.trim()), t("send_step.from.item"), `item.${field.name.trim()}`]);
  return [...items, ...toolSourcesFor(step, input)];
}

// sourceField finds the field that an input receives. from is the step that answers it, "item" for a
// part of each item of the list, or null for the data of the task.
function sourceField(step, key) {
  const uid = key.startsWith(itemSource) ? key.slice(itemSource.length) : key;
  const places = key !== uid ? [["item", listOfSend(step)?.field.fields ?? []]]
    : [[null, workflowEditorState.inputs], ...GoWorkerLogic.placedSteps(workflowEditorState.steps).map((place) => [place.step, place.step.outputFields])];
  for (const [from, fields] of places) {
    const field = fields.find((one) => one.uid === uid);
    if (field) return { field, from, most: Number(field.max_bytes) || (from ? 2000 : 4000) };
  }
  return null;
}

// sendInputNote says what can go wrong with what an input receives, as {text, refused}, or null. The
// daemon refuses what may be missing when the input is required, and warns of the rest: a longer text,
// or a value that is not one of the options.
function sendInputNote(step, input) {
  const value = step.with[input.name];
  const source = sourceField(step, value ? value.source ?? "" : sameName(input));
  if (!source) return null;
  const { field, from, most } = source;
  const params = { name: field.name.trim(), target: step.target };
  if (!input.optional && !field.required) {
    const where = !from ? "input" : from === "item" ? "item" : from.type === "agent" ? "answer" : "tool";
    return { text: t(`send_step.note.${where}_missing`, { ...params, step: from?.id ?? "" }), refused: true };
  }
  const choices = field.kind === "choice" ? fieldChoices(field) : null;
  if (input.choices) {
    const others = (choices ?? []).filter((choice) => !input.choices.map(String).includes(choice));
    if (choices && !others.length) return null;
    return { text: others.length ? t("send_step.note.other_choices", { ...params, choices: joinNames(others) }) : t("send_step.note.choices", { ...params, choices: joinNames(input.choices.map(String), "disjunction") }) };
  }
  const longest = choices ? Math.max(0, ...choices.map((choice) => GoWorkerLogic.utf8ByteLength(choice))) : most;
  if (input.type !== "string" || !input.most || longest <= input.most) return null;
  return { text: t("send_step.note.longer", { ...params, most: formatNumber(input.most), can: formatNumber(longest) }) };
}

// linkSends ties the list and what the tasks receive to their fields, so that they follow when a
// person renames one. What went by itself, because the names are the same, is tied too.
function linkSends({ inputs, steps }) {
  const placed = GoWorkerLogic.placedSteps(steps);
  for (const { step } of placed) {
    if (step.type !== "workflow") continue;
    const { step: id, name } = GoWorkerLogic.ruleField(step.forEach);
    const list = placed.find((place) => place.step.id === id)?.step.outputFields.find((field) => field.name === name && field.kind === "list");
    if (list) step.forEach = list.uid;
    for (const [input, { from }] of Object.entries(step.with)) {
      const item = step.forEach && from?.startsWith("item.") && list?.fields.find((field) => field.name === from.slice("item.".length));
      if (item) step.with[input] = { source: itemSource + item.uid };
      else if (from === `${GoWorkerLogic.inputField}${input}`) step.with[input].written = true;
    }
    linkValues(step, inputs, placed);
    for (const input of sendInputs(step)) {
      const same = !step.with[input.name] && inputs.find((field) => field.name === input.name && fitsInput(input, typeOfField(field)));
      if (same) step.with[input.name] = { source: same.uid, auto: true };
    }
  }
}

function sendStepPayload(step) {
  const given = {};
  for (const input of sendInputs(step)) {
    const value = step.with[input.name];
    // The daemon hands over by itself the data of the task that has the same name.
    if (value && !value.written && value.source === sameName(input)) continue;
    const text = valuePayload(value, sendSourcesFor(step, input));
    if (text) given[input.name] = text;
  }
  const list = listOfSend(step);
  return {
    id: step.id, originalId: step.originalId, type: "workflow", workflow: step.target, project: step.project,
    for_each: list ? `${list.step}.${list.field.name.trim()}` : "", with: given, wait: step.wait, on_failure: step.goOn ? "continue" : "stop",
  };
}

// fillSend gives each input what has its name: a part of each item, the data of the task, or the
// answer of a step above. What a person chose stays while it is still there.
function fillSend(step) {
  const given = {};
  for (const input of sendInputs(step)) {
    const sources = sendSourcesFor(step, input);
    const value = step.with[input.name];
    const chosen = value && !value.auto && ("fixed" in value || sources.some(([key]) => key === value.source));
    const named = sources.find(([, , , text]) => text === `item.${input.name}`)?.[0] ?? (sameName(input) || sources.findLast(([key, , , text]) => !key.startsWith(itemSource) && text.endsWith(`.${input.name}`))?.[0]);
    if (chosen) given[input.name] = value;
    else if (named) given[input.name] = { source: named, auto: true };
  }
  step.with = given;
}

// refusedTarget says why the daemon would not send the work of the step to a workflow, "" when it can.
function refusedTarget(step, target) {
  const { isNew, name, originalName, projects, steps } = workflowEditorState;
  const others = GoWorkerLogic.placedSteps(steps).map((place) => place.step).filter((other) => other !== step)
    .map(({ type, profile, role, target: workflow }) => ({ type, profile, role, workflow }));
  const refused = GoWorkerLogic.sendRefusal(currentConfig, { name: isNew ? name.trim() : originalName, target, others, projects: step.project ? [step.project] : projects });
  return refused ? t(refused.key, refused.params) : "";
}

// sendStepProblem says what the step still needs, as {field, text}, with the input that lacks a value.
function sendStepProblem(step) {
  if (!step.target) return { field: "target", text: t("send_step.required") };
  if (!currentConfig?.workflows?.[step.target]) return { field: "target", text: t("send_step.gone", { name: step.target }) };
  const refused = refusedTarget(step, step.target);
  if (refused) return { field: "target", text: refused };
  if (step.forEach && !listOfSend(step)) return { field: "list", text: t("send_step.list_gone") };
  const missing = sendInputs(step).find((input) => !input.optional && !isGiven(step.with[input.name], sendSourcesFor(step, input), input));
  if (missing) return { field: "input", input: missing.name, text: t("tool_step.input_required", { name: missing.name }) };
  const refusedInput = sendInputs(step).map((input) => ({ field: "input", input: input.name, note: sendInputNote(step, input) })).find(({ note }) => note?.refused);
  return refusedInput ? { field: "input", input: refusedInput.input, text: refusedInput.note.text } : null;
}

// askForList puts an agent right before the step that divides the work into a list of tasks.
// Who does it neither changes files nor launches tasks, when the team has someone like that.
function askForList(step) {
  const profiles = profileOptionsList(currentConfig, "").map(({ value }) => value);
  const reader = profiles.find((id) => !canEditFiles(id) && !currentConfig.profiles?.[id]?.tools?.includes("task.submit"));
  const agent = newEditorStep("agent", reader ?? readingProfile());
  const part = (name, max_bytes) => ({ ...newEditorField(), name, max_bytes });
  const list = { ...newEditorField(), name: "tasks", kind: "list", max_items: "20", fields: [part("title", "200"), part("task", "8000")] };
  Object.assign(agent, { id: GoWorkerLogic.freeId("split", new Set(allStepIds())), prompt: t("send_step.ask.prompt"), outputFields: [list], outputMaxBytes: "65536" });
  changeGraph(t("send_step.ask.added", { step: agent.id }), () => {
    const { list: steps, index } = placeOf(step);
    steps.splice(index, 0, agent);
    step.forEach = list.uid;
    fillSend(step);
    syncSendStep(step);
  });
  focusFlow(step.uid, ".send-step-list");
}

// sendStepFields asks where the work goes, how many tasks, and what each one receives.
function sendStepFields(step) {
  const redraw = (focus) => {
    syncSendStep(step);
    renderEditorSteps();
    focusFlow(step.uid, focus);
  };
  const names = Object.keys(currentConfig?.workflows ?? {}).filter((name) => workflowEditorState.isNew || name !== workflowEditorState.originalName).sort((a, b) => a.localeCompare(b));
  if (step.target && !names.includes(step.target)) names.push(step.target);
  const target = flowSelect(t("send_step.target"), [["", t("send_step.choose")]], "", (name) => {
    step.target = name;
    fillSend(step);
    redraw(".send-step-target");
  });
  for (const name of names) {
    const why = refusedTarget(step, name);
    const item = option(name, why ? t("send_step.refused", { name, why }) : name);
    // The one that is there can always be seen, with what is wrong under it.
    item.disabled = Boolean(why) && name !== step.target;
    target.append(item);
  }
  target.value = step.target;
  target.className = "send-step-target";
  const nodes = [element("p", "tool-hint", t("send_step.about")), flowField(t("send_step.target"), target), stepProblem("target")];
  if (!names.length) nodes.push(element("p", "tool-hint", t("send_step.none")));

  const lists = sendLists(step);
  const many = flowSelect(t("send_step.many"), [
    ["", t("send_step.one")], ...lists.map(({ field, step: id }) => [field.uid, t("send_step.each", { list: field.name.trim(), step: GoWorkerLogic.inputLabel(id) })]),
    ...(step.forEach && !listOfSend(step) ? [[step.forEach, t("send_step.list_gone")]] : []),
  ], step.forEach, (uid) => {
    step.forEach = uid;
    fillSend(step);
    redraw(".send-step-list");
  });
  many.className = "send-step-list";
  nodes.push(stepBlock("send-step-many", t("send_step.many"), t(lists.length ? "send_step.many_hint" : "send_step.no_list"), many,
    ...(lists.length ? [] : [flowButton("action-button send-step-ask", t("send_step.ask"), () => askForList(step))]), stepProblem("list")));

  const inputs = sendInputs(step);
  if (step.target) {
    nodes.push(stepBlock("tool-step-in", t(step.forEach ? "send_step.in_each" : "send_step.in"), t(inputs.length ? "tool_step.in_hint" : "send_step.in_nothing"),
      ...inputs.map((input) => stepInput(step, input, sendSourcesFor(step, input), sendInputNote(step, input)?.text))));
  }
  nodes.push(stepBlock("tool-step-out", t("tool_step.out"), t("tool_step.out_hint"), element("p", "tool-step-fields", step.outputFields.map(({ name }) => name).join(", "))), sendOptions(step, redraw));
  return nodes;
}

// sendOptions holds what most people leave as it is: waiting, what a failure does, and the project.
function sendOptions(step, redraw) {
  const wait = flowSelect(t("send_step.wait"), [["wait", t("send_step.wait.wait")], ["go", t("send_step.wait.go")]], step.wait ? "wait" : "go", (value) => {
    step.wait = value === "wait";
    redraw(".send-step-wait");
  });
  wait.className = "send-step-wait";
  const fails = flowSelect(t("send_step.fails"), [["stop", t("tool_step.fails.stop")], ["continue", t("tool_step.fails.continue")]], step.goOn ? "continue" : "stop", (value) => {
    step.goOn = value === "continue";
    redraw(".send-step-fails");
  });
  fails.className = "send-step-fails";
  const projects = Object.keys(currentConfig?.projects ?? {}).sort((a, b) => a.localeCompare(b));
  if (step.project && !projects.includes(step.project)) projects.push(step.project);
  const project = flowSelect(t("send_step.project"), [["", t("send_step.project.same")], ...projects.map((name) => [name, name])], step.project, (name) => {
    step.project = name;
    redraw(".send-step-project");
  });
  project.className = "send-step-project";
  const more = element("details", "advanced drawer-advanced step-advanced");
  more.open = Boolean(step.advancedOpen);
  more.addEventListener("toggle", () => { step.advancedOpen = more.open; });
  more.append(element("summary", "", t("workflows.step.advanced")), flowField(t("send_step.wait"), wait),
    ...(step.wait ? [flowField(t("send_step.fails"), fails)] : []), stepProblem("wait"),
    ...(projects.length > 1 || step.project ? [flowField(t("send_step.project"), project), stepProblem("project")] : []));
  return more;
}

// sendCard is what the card of a step says: where the work goes, which has to fit, and how many tasks.
function sendCard(step) {
  if (!step.target) return [stepKindLabel("workflow"), t("send_step.required")];
  const list = listOfSend(step)?.field.name.trim();
  const what = [t(list ? "send_step.card.for_each" : "send_step.one", { list }), !step.wait && t("send_step.wait.go")];
  return [t("send_step.card.to", { target: GoWorkerLogic.inputLabel(step.target) }), what.filter(Boolean).join(" · ")];
}

// sendWords says in one line what a step sends, and where.
function sendWords(target, each) {
  return target ? t(each ? "send_step.card.each" : "send_step.card.one", { target: GoWorkerLogic.inputLabel(target) }) : stepKindLabel("workflow");
}

// showSendProblem shows what is wrong next to its control. detail is what the daemon says of an input.
function showSendProblem(place, { field, input, text }) {
  if (field !== "input") return showStepCardError(place, field, text, ["wait", "project"].includes(field));
  unfoldPaths(place.branches, place.step.uid);
  const problem = $(`step-input-error-${place.step.uid}-${input}`);
  if (!problem) return showStepCardError(place, "target", text);
  problem.hidden = false;
  problem.textContent = text;
  const control = $(`tool-step-${place.step.uid}-${input}`);
  control.setAttribute("aria-invalid", "true");
  control.setAttribute("aria-describedby", problem.id);
  control.focus();
  return true;
}
