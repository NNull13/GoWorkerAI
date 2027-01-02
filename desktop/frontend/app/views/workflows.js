"use strict";

let workflowUidCounter = 1;
let choosingTemplate = false;

const editorStepTypes = ["agent", "check", "tool", "action", "workflow", "parallel", "approval", "decision"];
// A workflow with more steps than these opens with its paths folded.
const longWorkflow = 8;
const maxListItems = 50;

function nextEditorUid() {
  return `wf-uid-${workflowUidCounter++}`;
}

function setWorkflowsFeedback(text, tone = "green") {
  const node = $("workflows-feedback");
  if (!node) return;
  if (!text) {
    node.hidden = true;
    node.textContent = "";
    node.className = "action-feedback team-feedback";
    return;
  }
  node.hidden = false;
  node.textContent = text;
  node.className = `action-feedback team-feedback tone-${tone}`;
}

function profileDisplayMap(config) {
  const map = new Map();
  const profiles = config?.profiles ?? {};
  const team = config?.team ?? {};
  const membersByProfile = new Map();
  for (const [memberName, member] of Object.entries(team)) {
    const profId = member?.profile || memberName;
    if (!membersByProfile.has(profId)) membersByProfile.set(profId, []);
    membersByProfile.get(profId).push({ name: memberName, role: member?.role || "" });
  }
  for (const [profId, prof] of Object.entries(profiles)) {
    const members = membersByProfile.get(profId) ?? [];
    const providerKey = GoWorkerLogic.providerLabelKey(prof?.adapter);
    const providerText = providerKey === "team.provider.unknown" && prof?.adapter ? prof.adapter : t(providerKey);
    if (members.length > 0) {
      const first = members[0];
      const names = members.map((m) => m.name).join(", ");
      const rolePart = first.role ? ` · ${first.role}` : "";
      const profSuffix = members.length === 1 && first.name === profId ? "" : ` (${profId})`;
      map.set(profId, {
        shortLabel: names,
        optionLabel: `${names}${rolePart}${profSuffix}`,
      });
    } else {
      map.set(profId, {
        shortLabel: profId,
        optionLabel: `${profId} · ${providerText}`,
      });
    }
  }
  return map;
}

function profileOptionsList(config, currentProfile) {
  const display = profileDisplayMap(config);
  const out = [];
  const seen = new Set();
  const team = config?.team ?? {};
  const profiles = config?.profiles ?? {};

  for (const memberName of Object.keys(team).sort((a, b) => a.localeCompare(b))) {
    const profId = team[memberName]?.profile || memberName;
    if (!profId || seen.has(profId) || !Object.prototype.hasOwnProperty.call(profiles, profId)) continue;
    seen.add(profId);
    out.push({ value: profId, label: display.get(profId)?.optionLabel ?? profId });
  }
  for (const profId of Object.keys(profiles).sort((a, b) => a.localeCompare(b))) {
    if (!profId || seen.has(profId)) continue;
    seen.add(profId);
    out.push({ value: profId, label: display.get(profId)?.optionLabel ?? profId });
  }
  if (currentProfile && !seen.has(currentProfile)) {
    out.push({ value: currentProfile, label: currentProfile });
  }
  return out;
}

// teamRoleCounts maps each role that a team member has to how many do.
function teamRoleCounts(config) {
  const counts = new Map();
  for (const member of Object.values(config?.team ?? {})) {
    if (member?.role) counts.set(member.role, (counts.get(member.role) ?? 0) + 1);
  }
  return counts;
}

// teamRoles lists the roles of the team. A current role that nobody has stays in the list, so that the step can show it.
function teamRoles(config, currentRole) {
  const roles = [...teamRoleCounts(config).keys()].sort((a, b) => a.localeCompare(b));
  return currentRole && !roles.includes(currentRole) ? [...roles, currentRole] : roles;
}

function stepKindLabel(type) {
  if (type === "agent") return t("workflows.step.kind.agent");
  if (type === "check") return t("workflows.step.kind.check");
  if (type === "approval") return t("workflows.step.kind.approval");
  if (type === "decision") return t("workflows.step.kind.decision");
  if (type === "tool") return t("workflows.step.kind.tool");
  if (type === "action") return t("workflows.step.kind.action");
  if (type === "workflow") return t("workflows.step.kind.workflow");
  if (type === "parallel") return t("workflows.step.kind.parallel");
  return type || "step";
}

// memberSelectValue is the option of the step's selector that is selected;
// a step with neither role nor profile selects the placeholder (value "").
function memberSelectValue(step) {
  if (step.role) return `role:${step.role}`;
  if (step.profile) return `profile:${step.profile}`;
  return "";
}

// appendHint ends a field with its help, folded behind the "i" next to its name.
function appendHint(field, key) {
  const hint = element("small", "", t(key));
  field.append(hint);
  addHint(field, hint);
  return hint;
}

// buildMemberField lets the pilot choose who does an agent step: a role of the
// team, or one member or profile.
function buildMemberField(step) {
  const field = element("div", "form-field");
  const select = element("select", "step-profile-select");
  select.id = `step-member-${step.uid}`;
  const groups = memberChoices(currentConfig, step);
  if (!memberSelectValue(step) || groups.length === 0) select.append(option("", t("workflows.step.member_choose")));
  select.append(...groups.flatMap(([, choices]) => choices.map(({ value, name }) => option(value, name))));
  select.value = memberSelectValue(step);
  const picker = memberPicker(select, groups);
  const [button] = picker.children;

  field.append(element("span", "", t("workflows.step.member_label")), select, picker);
  const help = appendHint(field, "workflows.step.member_hint");
  const problem = element("p", "field-error dynamic-field-error step-error-profile");
  problem.setAttribute("role", "alert");
  const crossHint = element("small", "subsection-hint step-hint-cross-provider", t("workflows.step.cross_provider_dropped"));
  crossHint.id = `step-cross-hint-${step.uid}`;
  crossHint.setAttribute("aria-live", "polite");
  const update = () => {
    const nobody = Boolean(step.role) && !teamRoleCounts(currentConfig).has(step.role);
    problem.hidden = !nobody;
    problem.textContent = nobody ? t("workflows.step.role_nobody", { role: step.role }) : "";
    if (nobody) button.setAttribute("aria-invalid", "true");
    else button.removeAttribute("aria-invalid");
    crossHint.hidden = !step.crossProvider || Boolean(step.role);
    button.setAttribute("aria-describedby", crossHint.hidden ? help.id : `${help.id} ${crossHint.id}`);
  };
  update();
  select.addEventListener("change", () => {
    const [kind, ...name] = select.value.split(":");
    step.role = kind === "role" ? name.join(":") : "";
    step.profile = kind === "profile" ? name.join(":") : "";
    update();
    refreshDecisions();
    refreshStepWords(step);
  });
  field.append(crossHint, problem);
  return field;
}

function renderWorkflows() {
  const grid = $("workflows-grid");
  const newBtn = $("workflow-new-button");
  const empty = $("workflows-empty");
  const noConfig = $("workflows-no-config");
  const count = $("workflows-count");
  if (!grid) return;

  $("workflows-loading").hidden = workflowsConfigLoaded || !$("workflows-error").hidden;
  if (!workflowsConfigLoaded || currentConfig === null) patchChildren(grid, []);
  if (!workflowsConfigLoaded) return;

  if (currentConfig === null) {
    count.textContent = formatNumber(0);
    noConfig.hidden = false;
    empty.hidden = true;
    grid.hidden = true;
    newBtn.hidden = true;
    return;
  }

  noConfig.hidden = true;
  newBtn.hidden = false;
  const workflowsMap = currentConfig.workflows ?? {};
  const names = Object.keys(workflowsMap).sort((a, b) => a.localeCompare(b));
  count.textContent = formatNumber(names.length);
  empty.hidden = names.length > 0;
  grid.hidden = false;

  patchChildren(grid, names.map((name) => {
    const wf = workflowsMap[name] ?? {};
    const steps = Array.isArray(wf.steps) ? wf.steps : [];
    const projects = Array.isArray(wf.projects) ? wf.projects : [];

    const card = element("li", "wf-card");
    card.dataset.key = name;
    const flow = workflowFlow(steps);
    // The closing editor gives the focus back to Edit.
    flow.onclick = () => openWorkflowEditor(name, null, null);

    const body = element("div", "wf-body");
    const title = element("h3");
    const open = element("button", "wf-name", name);
    open.type = "button";
    open.title = name;
    open.onclick = ({ currentTarget }) => openWorkflowEditor(name, null, currentTarget);
    title.append(open);
    const about = element("p");
    if (projects.length) about.append(`${projects.join(", ")} · `);
    about.append(cardTriggersNode(name));

    const editBtn = element("button", "wf-edit workflow-edit-button", t("workflows.card.edit"));
    editBtn.type = "button";
    editBtn.dataset.editWorkflow = name;
    editBtn.setAttribute("aria-label", t("workflows.card.edit_workflow", { name }));
    editBtn.onclick = ({ currentTarget }) => openWorkflowEditor(name, null, currentTarget);
    const runBtn = element("button", "action-button workflow-run-button");
    runBtn.type = "button";
    runBtn.dataset.needsDaemon = "";
    runBtn.disabled = !daemonLive();
    runBtn.setAttribute("aria-label", t("workflows.card.run_workflow", { name }));
    runBtn.onclick = ({ currentTarget }) => openNewTask(name, currentTarget);
    runBtn.append(icon("start"), t("workflows.card.run"));
    body.append(title, about, editBtn, runBtn);
    card.append(flow, body);
    return card;
  }));
}

// Up to these columns, the flow of a card shows every step. A longer one folds its middle.
const flowColumns = 4;
// Of the branches that go on at the same time, a column shows these.
const flowPile = 2;

// workflowFlow draws the steps of a workflow for its card: a tile for each one, and an arc from the
// last review that sends work back to the step that repeats it.
function workflowFlow(steps) {
  const flow = element("div", "wf-flow");
  if (!steps.length) return flow;
  const displayMap = profileDisplayMap(currentConfig);
  flow.setAttribute("role", "img");
  flow.setAttribute("aria-label", flowSentence(steps, displayMap));
  const folded = steps.length > flowColumns ? steps.slice(2, -1) : [];
  const columns = folded.length ? [steps[0], steps[1], null, steps.at(-1)] : steps;
  const backTo = (step) => (step?.rework ? columns.findIndex((other) => other?.id === step.rework.step) : -1);
  const from = columns.findLastIndex((step, index) => backTo(step) >= 0 && backTo(step) < index);
  columns.forEach((step, index) => {
    if (index) flow.append(element("i", "wf-link"));
    const column = step ? flowColumn(step, displayMap)
      : flowTile({ tone: "more", mark: "more", name: t("workflows.flow.more", { count: folded.length }), title: flowSentence(folded, displayMap) });
    if (index === from) {
      const back = element("div", "wf-back");
      back.dataset.span = String(index - backTo(step));
      back.append(element("em", "", t("workflows.flow.back")));
      column.append(back);
    }
    flow.append(column);
  });
  return flow;
}

function flowTile({ tone, mark, name, title }) {
  const column = element("div", `wf-step t-${tone}`);
  column.title = title;
  const tile = element("b");
  tile.append(icon(mark));
  column.append(tile, element("span", "", name));
  return column;
}

// flowColumn is a step in the flow of a card. Branches share a column, each with the tile of its first step.
function flowColumn(step, displayMap) {
  if (step.type !== "parallel") return flowTile(stepTile(step, displayMap));
  const column = element("div", "wf-step wf-stack");
  column.title = flowSentence([step], displayMap);
  const pile = element("div", "wf-pile");
  const branches = (step.branches ?? []).filter(({ steps }) => steps?.length).map((branch) => ({ branch, ...stepTile(branch.steps[0], displayMap) }));
  for (const { branch, tone, mark } of branches.slice(0, flowPile)) {
    const tile = element("b", `t-${tone}`);
    tile.title = `${pathName(branch)}: ${flowSentence(branch.steps, displayMap)}`;
    tile.append(icon(mark));
    pile.append(tile);
  }
  if (branches.length > flowPile) pile.append(element("em", "", `+${branches.length - flowPile}`));
  column.append(pile, element("span", "", [...new Set(branches.map(({ name }) => name))].join(", ")));
  return column;
}

// stepTile says how a step looks in the flow of a card: the colour of its kind, the icon of what it
// does, its short name and its whole one.
function stepTile(step, displayMap) {
  const title = flowSentence([step], displayMap);
  if (step.type === "approval") return { tone: "you", mark: "you", name: t("decision.title"), title };
  if (step.type === "workflow") return { tone: "send", mark: "split", name: step.for_each ? t("workflows.flow.each") : t("send_step.card.to", { target: GoWorkerLogic.inputLabel(step.workflow) }), title };
  if (step.type === "decision") return { tone: "send", mark: "decision", name: decisionName(step.id), title };
  if (step.type !== "agent") return { tone: "send", mark: "done", name: title, title };
  const mark = agentMark(step);
  return { tone: mark === "search" ? "review" : "agent", mark, name: title, title };
}

// agentMark is the icon of what an agent does: by its usual role, or by whether it can change files.
function agentMark(step) {
  const members = Object.entries(currentConfig?.team ?? {}).map(([name, member]) => ({ role: member?.role, profile: member?.profile || name }));
  const member = members.find(({ role, profile }) => (step.role ? role === step.role : profile === step.profile));
  const usual = { reviewer: "search", implementer: "code", designer: "pen", coordinator: "flag" }[GoWorkerLogic.standardRole(step.role || member?.role)];
  if (step.rework) return "search";
  const access = currentConfig?.profiles?.[step.profile || member?.profile]?.access;
  return usual ?? (access && access !== "read_only" ? "code" : "agent");
}

// flowSentence says what the workflow does in step order.
function flowSentence(steps, displayMap) {
  return steps.map((step) => {
    if (step.type === "decision") return t("flow.map.decision", { decision: decisionName(step.id), paths: joinNames([...(step.paths ?? []), { ...step.else, name: GoWorkerLogic.elsePath }].map(pathName)) });
    if (step.type === "parallel") return t("flow.map.decision", { decision: stepKindLabel("parallel"), paths: joinNames((step.branches ?? []).map(pathName)) });
    if (step.type === "tool") return step.tool || stepKindLabel("tool");
    if (step.type === "action") return step.action ? actionName(step.action) : stepKindLabel("action");
    if (step.type === "workflow") return sendWords(step.workflow, step.for_each);
    if (step.type !== "agent") return stepKindLabel(step.type);
    return (step.role && roleLabel(step.role)) || displayMap.get(step.profile)?.shortLabel || step.profile || stepKindLabel("agent");
  }).join(", ");
}

function openTemplatePicker(triggerEl) {
  if (!currentConfig) return;
  setWorkflowsFeedback("");
  workflowTemplateTrigger = triggerEl || null;
  choosingTemplate = false;
  const dialog = $("workflow-template-dialog");
  for (const card of dialog.querySelectorAll("[data-template]")) {
    const { steps } = GoWorkerLogic.workflowTemplate(card.dataset.template, currentConfig, t);
    card.querySelector(".template-card-flow")?.replaceChildren(flowMap(steps, { label: "", pathText: pathName }));
  }
  if (!dialog.open) dialog.showModal();
  $("template-review-pr")?.focus();
}

function schemaToEditorField(name, schema, isNewRow = false) {
  const kind = GoWorkerLogic.inputKindFromSchema(schema);
  const hasEnum = Array.isArray(schema?.enum) && schema.enum.length > 0;
  return {
    uid: nextEditorUid(),
    originalName: isNewRow ? "" : name,
    name,
    kind,
    integerEnum: schema?.type === "integer" && hasEnum,
    required: Boolean(schema?.required),
    choices: hasEnum ? schema.enum.join(", ") : "",
    max_bytes: schema?.type === "string" && typeof schema?.max_bytes === "number" && schema.max_bytes > 0
      ? String(schema.max_bytes)
      : "",
    ...(kind === "list" && {
      max_items: String(schema.max_items ?? ""),
      fields: (schema.fields ?? []).map((field) => schemaToEditorField(field.name || "", field, isNewRow)),
    }),
    description: schema?.description ?? "",
    advancedOpen: false,
  };
}

function stepToEditorStep(step) {
  const type = editorStepTypes.includes(step?.type) ? step.type : "agent";
  const outputFields = Array.isArray(step?.output?.fields)
    ? step.output.fields.map((f) => schemaToEditorField(f.name || "", f, false))
    : [];
  return {
    ...newEditorStep(type, step?.profile || ""),
    id: step?.id || "",
    originalId: step?.id || "",
    role: step?.role || "",
    crossProvider: step?.cross_provider === true,
    check: step?.check === true,
    prompt: step?.prompt ?? "",
    from: Array.isArray(step?.from) ? [...step.from] : [],
    of: Array.isArray(step?.of) ? [...step.of] : [],
    outputFields,
    outputMaxBytes: typeof step?.output?.max_bytes === "number" && step.output.max_bytes > 0
      ? String(step.output.max_bytes)
      : "",
    max_fix_attempts: step?.max_fix_attempts !== undefined && step?.max_fix_attempts !== null
      ? String(step.max_fix_attempts)
      : "",
    max_revisions: step?.max_revisions !== undefined && step?.max_revisions !== null
      ? String(step.max_revisions)
      : "",
    fresh_session: step?.fresh_session === true,
    asks: step?.asks === true,
    advancedOpen: Boolean(
      (Array.isArray(step?.from) && step.from.length > 0)
      || outputFields.length > 0
      || (step?.max_fix_attempts !== undefined && step?.max_fix_attempts !== null)
      || step?.fresh_session === true
      || (step?.max_revisions !== undefined && step?.max_revisions !== null),
    ),
    rework: step?.rework ? {
      step: step.rework.step ?? "",
      field: outputFields.find(({ name }) => name === step.rework.when?.field)?.uid ?? "",
      equals: step.rework.when?.equals ?? "",
      max_rounds: String(step.rework.max_rounds ?? 2),
    } : null,
    revise: step?.revise ?? "",
    ...(type === "decision" && decisionToEditor(step)),
    ...(["tool", "action"].includes(type) && toolToEditor(step)),
    ...(type === "workflow" && sendToEditor(step)),
    ...(type === "parallel" && parallelToEditor(step)),
  };
}

function buildInitialEditorState(workflowName, templateKind, triggerEl) {
  const isNew = !workflowName;
  const source = isNew
    ? GoWorkerLogic.workflowTemplate(templateKind || "blank", currentConfig, t)
    : (currentConfig?.workflows?.[workflowName] ?? {});

  const inputsMap = source.inputs && typeof source.inputs === "object" ? source.inputs : {};
  const inputNames = isNew
    ? Object.keys(inputsMap)
    : Object.keys(inputsMap).sort((a, b) => a.localeCompare(b));

  const state = {
    isNew,
    originalName: isNew ? "" : workflowName,
    savedWorkflowName: "",
    name: isNew ? (source.name ?? "") : workflowName,
    description: source.description ?? "",
    projects: Array.isArray(source.projects) ? [...source.projects] : [],
    inputs: inputNames.map((inName) => schemaToEditorField(inName, inputsMap[inName], isNew)),
    open: "",
    steps: (Array.isArray(source.steps) ? source.steps : []).map(stepToEditorStep),
    triggerEl: triggerEl || null,
  };
  // By its uid, the input is still the one when its name changes.
  state.startsFrom = state.inputs.find(({ name }) => name === source.starts_from)?.uid ?? "";
  state.triggers = isNew ? [] : draftTriggers(workflowName, state.inputs);
  linkRules(state);
  linkTools(state);
  linkSends(state);
  const placed = GoWorkerLogic.placedSteps(state.steps);
  if (placed.length > longWorkflow) {
    for (const path of placed.flatMap(({ step }) => GoWorkerLogic.lanesOf(step))) path.folded = path.steps.length > 0;
  }
  return state;
}

function clearWorkflowDrawerErrors() {
  $("workflow-drawer-conflict").hidden = true;
  const topErr = $("workflow-drawer-error");
  topErr.hidden = true;
  topErr.textContent = "";
  for (const id of ["error-workflow-name", "error-workflow-description", "error-workflow-projects", "error-workflow-inputs", "error-workflow-steps"]) {
    const el = $(id);
    if (el) {
      el.hidden = true;
      el.textContent = "";
    }
  }
  const drawer = $("workflow-drawer");
  for (const errEl of drawer.querySelectorAll(".dynamic-field-error")) {
    errEl.hidden = true;
    errEl.textContent = "";
  }
  for (const invalid of drawer.querySelectorAll('[aria-invalid="true"]')) {
    invalid.removeAttribute("aria-invalid");
  }
}

function renderEditorProjects() {
  const container = $("workflow-projects-list");
  container.replaceChildren();
  if (!workflowEditorState) return;
  const projectsMap = currentConfig?.projects ?? {};
  const projectIds = new Set(Object.keys(projectsMap).sort((a, b) => a.localeCompare(b)));
  for (const p of workflowEditorState.projects) {
    if (p) projectIds.add(p);
  }
  if (projectIds.size === 0) {
    container.append(element("small", "chip-empty", t("workflows.field.projects_empty")));
    return;
  }
  const selected = new Set(workflowEditorState.projects);
  for (const projId of projectIds) {
    const labelEl = element("label", "check-pill");
    const box = element("input");
    box.type = "checkbox";
    box.value = projId;
    box.checked = selected.has(projId);
    labelEl.classList.toggle("is-checked", box.checked);
    box.addEventListener("change", () => {
      const nextSet = new Set(workflowEditorState.projects);
      if (box.checked) nextSet.add(projId);
      else nextSet.delete(projId);
      workflowEditorState.projects = Array.from(nextSet);
      labelEl.classList.toggle("is-checked", box.checked);
    });
    const textEl = element("span", "mono", projId);
    labelEl.append(box, textEl);
    const hasCheck = Array.isArray(projectsMap[projId]?.check?.argv) && projectsMap[projId].check.argv.length > 0;
    if (Object.prototype.hasOwnProperty.call(projectsMap, projId) && !hasCheck) {
      labelEl.append(element("small", "check-pill-note", `(${t("workflows.field.project_no_check")})`));
    }
    container.append(labelEl);
  }
}

// createFieldTypeSelect chooses the type of a value. Only an agent can answer a list.
function createFieldTypeSelect(currentKind, lists, onChange) {
  const select = element("select", "field-type-select");
  const kinds = [
    ["text", t("workflows.inputs.type_text")],
    ["choice", t("workflows.inputs.type_choice")],
    ["yes-no", t("workflows.inputs.type_yes_no")],
    ["number", t("workflows.inputs.type_number")],
    ["decimal", t("workflows.inputs.type_decimal")],
    ...(lists ? [["list", t("workflows.inputs.type_list")]] : []),
  ];
  for (const [val, text] of kinds) {
    select.append(option(val, text));
  }
  select.value = currentKind;
  select.addEventListener("change", () => onChange(select.value));
  return select;
}

// renderFieldDefinitionRow draws a value with a name and a type in one line: what a workflow asks for,
// or what a step hands over.
function renderFieldDefinitionRow(fieldObj, onRemove, options) {
  const row = element("div", "input-row-card");
  row.dataset.fieldUid = fieldObj.uid;

  const mainGrid = element("div", "input-row-main");

  const nameInput = element("input", "mono field-name-input");
  nameInput.type = "text";
  nameInput.maxLength = 64;
  nameInput.autocomplete = "off";
  nameInput.spellcheck = false;
  nameInput.setAttribute("aria-label", t("workflows.inputs.name"));
  nameInput.placeholder = options.placeholder;
  nameInput.value = fieldObj.name;
  nameInput.addEventListener("input", () => {
    fieldObj.name = nameInput.value;
    row.dataset.fieldName = fieldObj.name.trim();
  });
  row.dataset.fieldName = fieldObj.name.trim();

  const choicesWrap = element("label", "form-field input-choices-wrap");
  choicesWrap.append(element("span", "", t("workflows.inputs.choices")));
  const choicesInput = element("input", "field-choices-input");
  choicesInput.type = "text";
  choicesInput.autocomplete = "off";
  choicesInput.placeholder = t("workflows.inputs.choices_placeholder");
  choicesInput.value = fieldObj.choices;
  choicesInput.addEventListener("input", () => {
    fieldObj.choices = choicesInput.value;
  });
  choicesWrap.append(choicesInput);
  appendHint(choicesWrap, "workflows.inputs.choices_hint");

  const maxWrap = element("label", "form-field input-max-wrap");
  maxWrap.append(element("span", "", t("workflows.inputs.max_bytes")));
  const maxInput = element("input", "field-max-bytes-input");
  maxInput.type = "number";
  maxInput.min = "1";
  maxInput.max = "65536";
  maxInput.step = "1";
  maxInput.inputMode = "numeric";
  maxInput.placeholder = options.defaultMaxPlaceholder;
  maxInput.value = fieldObj.max_bytes;
  maxInput.addEventListener("input", () => {
    fieldObj.max_bytes = maxInput.value;
  });
  maxWrap.append(maxInput);
  appendHint(maxWrap, "workflows.inputs.max_bytes_hint");
  const aboutWrap = element("label", "form-field input-about-wrap");
  aboutWrap.append(element("span", "", t("workflows.inputs.description")));
  const aboutInput = element("input", "field-description-input");
  aboutInput.type = "text";
  aboutInput.maxLength = 200;
  aboutInput.autocomplete = "off";
  aboutInput.value = fieldObj.description ?? "";
  aboutInput.addEventListener("input", () => {
    fieldObj.description = aboutInput.value;
  });
  aboutWrap.append(aboutInput);
  appendHint(aboutWrap, "workflows.inputs.description_hint");
  const maxButton = element("button", "icon-button field-more", "⋯");
  maxButton.type = "button";
  const moreLabel = t(options.describes ? "workflows.inputs.more" : "workflows.inputs.advanced");
  maxButton.setAttribute("aria-label", moreLabel);
  maxButton.title = moreLabel;
  maxButton.addEventListener("click", () => {
    fieldObj.advancedOpen = !fieldObj.advancedOpen;
    syncKindVisibility();
  });

  // What each item of a list has goes under it.
  const itemsWrap = element("div", "list-items-wrap");
  function drawItems() {
    itemsWrap.hidden = fieldObj.kind !== "list";
    itemsWrap.replaceChildren(...(itemsWrap.hidden ? [] : listItemFields(fieldObj)));
  }

  function syncKindVisibility() {
    const supportsMaxBytes = !fieldObj.integerEnum && (fieldObj.kind === "text" || fieldObj.kind === "choice");
    choicesWrap.hidden = fieldObj.kind !== "choice";
    maxButton.hidden = !supportsMaxBytes && !options.describes;
    maxButton.setAttribute("aria-expanded", String(Boolean(fieldObj.advancedOpen)));
    maxWrap.hidden = !supportsMaxBytes || !fieldObj.advancedOpen;
    aboutWrap.hidden = !options.describes || !fieldObj.advancedOpen;
  }

  const typeSelect = createFieldTypeSelect(fieldObj.kind, options.lists, (nextKind) => {
    fieldObj.kind = nextKind;
    fieldObj.integerEnum = false;
    if (nextKind === "list") {
      fieldObj.max_items ??= "20";
      fieldObj.fields ??= [newEditorField()];
    }
    drawItems();
    syncKindVisibility();
  });
  typeSelect.setAttribute("aria-label", t("workflows.inputs.type"));

  const reqLabel = element("label", "inline-check");
  const reqBox = element("input");
  reqBox.type = "checkbox";
  reqBox.checked = Boolean(fieldObj.required);
  reqBox.addEventListener("change", () => {
    fieldObj.required = reqBox.checked;
  });
  reqLabel.append(reqBox, element("span", "", options.required));

  const removeBtn = element("button", "icon-button input-remove-btn", "×");
  removeBtn.type = "button";
  removeBtn.title = t("workflows.inputs.remove");
  removeBtn.setAttribute(
    "aria-label",
    fieldObj.name ? t("workflows.inputs.remove_named", { name: fieldObj.name }) : t("workflows.inputs.remove"),
  );
  removeBtn.addEventListener("click", onRemove);

  const controlsRight = element("div", "input-row-controls");
  controlsRight.append(reqLabel, maxButton, removeBtn);

  mainGrid.append(nameInput, typeSelect, controlsRight);

  const rowErr = element("p", "field-error dynamic-field-error");
  rowErr.setAttribute("role", "alert");
  rowErr.hidden = true;

  drawItems();
  syncKindVisibility();
  row.addEventListener("change", refreshDecisions);
  row.append(mainGrid, choicesWrap, aboutWrap, maxWrap, rowErr, itemsWrap);
  return row;
}

// listItemFields asks how many items a list has at most, and what each one has.
function listItemFields(fieldObj) {
  const most = element("input", "field-max-items-input");
  Object.assign(most, { type: "number", min: "1", max: String(maxListItems), step: "1", inputMode: "numeric", value: fieldObj.max_items });
  most.addEventListener("input", () => { fieldObj.max_items = most.value; });
  const rows = element("div", "output-fields-list");
  const draw = () => renderAnswerRows(fieldObj.fields, rows, false);
  draw();
  const add = flowButton("action-button add-step-btn list-add-field", t("workflows.step.list_add"), () => {
    fieldObj.fields.push(newEditorField());
    draw();
    rows.querySelectorAll(".field-name-input")[fieldObj.fields.length - 1]?.focus();
  });
  return [flowField(t("workflows.step.list_most"), most), element("span", "subsection-title", t("workflows.step.list_each")), rows, add];
}

// renderStartsFrom offers what the files of a task are: those of the project, or
// those of the branch or pull request that an input names.
function renderStartsFrom() {
  const { inputs, startsFrom } = workflowEditorState;
  const named = inputs.filter((field) => field.uid === startsFrom || (field.kind === "text" && field.required && field.name.trim()));
  const select = $("workflow-starts-from");
  select.replaceChildren(option("", t("workflows.starts_from.project")),
    ...named.map(({ uid, name }) => option(uid, t("workflows.starts_from.input", { input: inputLabelText(name.trim()) }))));
  select.value = startsFrom;
  $("workflow-starts-from-field").hidden = named.length === 0;
}

function renderEditorInputs() {
  const list = $("workflow-inputs-list");
  const empty = $("workflow-inputs-empty");
  list.replaceChildren();
  if (!workflowEditorState) return;
  renderStartsFrom();
  const inputs = workflowEditorState.inputs;
  empty.hidden = inputs.length > 0;
  inputs.forEach((fieldObj, index) => {
    const row = renderFieldDefinitionRow(
      fieldObj,
      () => {
        workflowEditorState.inputs.splice(index, 1);
        renderEditorInputs();
        refreshDecisions();
        const remaining = list.querySelectorAll(".field-name-input");
        if (remaining.length > 0) {
          remaining[Math.min(index, remaining.length - 1)].focus();
        } else {
          $("workflow-add-input").focus();
        }
      },
      { describes: true, defaultMaxPlaceholder: "4000", placeholder: t("workflows.inputs.name_placeholder"), required: t("workflows.inputs.required") },
    );
    list.append(row);
  });
}

// earlierSteps lists the steps that some task runs before this one, with the number that each card
// shows. sure says that every task does, and near that no limit of a parallel branch is between them: a
// branch reads from outside only what every task ran before it. A decision has no answer or evidence.
function earlierSteps(stepObj) {
  const placed = GoWorkerLogic.placedSteps(workflowEditorState.steps);
  const at = placed.findIndex(({ step }) => step === stepObj);
  return placed.slice(0, at).flatMap((place, index) => {
    if (place.step.paths || !GoWorkerLogic.canBefore(place, placed[at])) return [];
    const sure = GoWorkerLogic.alwaysBefore(place, placed[at]);
    const near = GoWorkerLogic.branchAround(place) === GoWorkerLogic.branchAround(placed[at]);
    return sure || near ? [{ id: place.step.id, type: place.step.type, number: index + 1, sure, near }] : [];
  });
}

// cleanStepRefs drops what a step names when no task runs it before that step any more.
function cleanStepRefs(steps) {
  for (const { step } of GoWorkerLogic.placedSteps(steps)) {
    const earlier = earlierSteps(step);
    step.from = step.from.filter((ref) => earlier.some(({ id }) => id === ref));
    step.of = step.of.filter((ref) => earlier.some(({ id, near }) => id === ref && near));
    const targets = step.rework || step.revise ? loopTargets(step) : [];
    if (step.rework && !targets.includes(step.rework.step)) step.rework = null;
    if (step.revise && !targets.includes(step.revise)) step.revise = "";
  }
}

function renderStepRefsCheckboxes(candidates, selectedIds, onToggle) {
  const wrap = element("div", "step-refs-list");
  const selected = new Set(selectedIds);
  for (const item of candidates) {
    const labelEl = element("label", "check-pill");
    const box = element("input");
    box.type = "checkbox";
    box.value = item.id;
    box.checked = selected.has(item.id);
    labelEl.classList.toggle("is-checked", box.checked);
    box.addEventListener("change", () => {
      labelEl.classList.toggle("is-checked", box.checked);
      onToggle(item.id, box.checked);
    });
    labelEl.append(box, element("span", "", ["agent", "tool", "action", "workflow", "parallel"].includes(item.type) ? GoWorkerLogic.inputLabel(item.id) : stepKindLabel(item.type)));
    labelEl.title = item.id;
    wrap.append(labelEl);
  }
  return wrap;
}

// renderAnswerRows draws the answers of a step, or what each item of one of its lists has. A list has no lists.
function renderAnswerRows(fields, container, lists) {
  container.replaceChildren(...fields.map((fieldObj, idx) => renderFieldDefinitionRow(
    fieldObj,
    () => {
      fields.splice(idx, 1);
      renderAnswerRows(fields, container, lists);
      refreshDecisions();
    },
    { lists, defaultMaxPlaceholder: "2000", placeholder: t(lists ? "workflows.step.output_placeholder" : "workflows.step.list_placeholder"), required: t("workflows.step.output_always") },
  )));
}

function renderEditorSteps() {
  const list = $("workflow-steps-list");
  list.replaceChildren();
  decisionRefreshers = [];
  if (!workflowEditorState) return;
  const { steps } = workflowEditorState;
  $("workflow-steps-empty").hidden = steps.length > 0;
  $("workflow-panel-empty").hidden = Boolean(workflowEditorState.open);
  list.append(
    ...steps.map((step, index) => stepCard(step, steps, index, [])),
    reviewWarning((gap) => !gap.path && gap.steps === workflowEditorState.steps),
  );
  renderStart();
  renderEditorMap();
  syncUndo();
  syncPublish();
}

// renderStart says what the workflow asks for and where it runs. Like a step, it opens to be edited.
function renderStart() {
  const { projects, inputs, open } = workflowEditorState;
  const asks = inputs.map((field) => field.name.trim()).filter(Boolean).map(inputLabelText);
  const card = $("workflow-start");
  const opened = open === "start";
  card.className = `step-builder-card step-kind-start${opened ? " is-open is-picked" : ""}`;
  $("workflow-start-body").hidden = !opened;
  const toggle = $("workflow-start-toggle");
  toggle.setAttribute("aria-expanded", String(opened));
  toggle.onclick = () => openStep("start");
  renderEditorTriggers();
  $("workflow-start-what").textContent = [
    asks.length ? t("flow.start.asks", { inputs: joinNames(asks) }) : t("flow.start.asks_nothing"),
    projects.length ? t("flow.start.in", { projects: joinNames(projects) })
      : t(Object.keys(currentConfig?.projects ?? {}).length ? "workflows.field.projects_required" : "projects.connect_needed"),
  ].join(" · ");
}

function stepWho(step, displayMap) {
  return (step.role && roleLabel(step.role)) || displayMap.get(step.profile)?.shortLabel || step.profile || t("workflows.step.member_choose");
}

// openStep shows one step, or a path or a branch, in the panel. The one that is there closes.
function openStep(uid) {
  for (const { step, branches } of GoWorkerLogic.placedSteps(workflowEditorState.steps)) {
    const path = GoWorkerLogic.lanesOf(step).find((item) => item.uid === uid);
    if (path) path.folded = false;
    if (step.uid === uid) for (const around of branches) around.path.folded = false;
  }
  workflowEditorState.open = workflowEditorState.open === uid ? "" : uid;
  renderEditorSteps();
  const card = document.querySelector(`#workflow-steps-section [data-uid="${uid}"]`);
  card?.querySelector(".step-open, .path-toggle")?.focus({ preventScroll: true });
  if (!workflowEditorState.open || !card) return;
  card.scrollIntoView({ block: "start", behavior: calmMotion() ? "auto" : "smooth" });
}

// isStepOpen says that a step, or something inside it, is the one being edited.
function isStepOpen(step) {
  const { open } = workflowEditorState;
  return step.uid === open || GoWorkerLogic.lanesOf(step).some((path) => path.uid === open || path.steps.some(isStepOpen));
}

// stepSentence says a closed step in three parts: its name, what it does, and who does it.
function stepSentence(step) {
  if (step.type === "agent") {
    return [GoWorkerLogic.inputLabel(step.id), GoWorkerLogic.firstLine(step.prompt.trim()) || t("flow.step.no_prompt"), stepWho(step, profileDisplayMap(currentConfig))];
  }
  if (step.type === "check") return [stepKindLabel("check"), t("workflows.step.check_note")];
  if (step.type === "tool") return [step.tool || stepKindLabel("tool"), toolOfStep(step)?.text || t(step.tool ? "tool_step.gone" : "tool_step.required", { name: step.tool })];
  if (step.type === "action") return step.tool ? [actionName(step.tool), t(`action.ask_short.${step.ask}`)] : [stepKindLabel("action"), t("action.required")];
  if (step.type === "workflow") return sendCard(step);
  if (step.type === "approval") {
    return [stepKindLabel("approval"), step.of.length ? t("flow.step.reviews", { steps: joinNames(step.of) }) : t("workflows.step.of_required")];
  }
  if (step.type === "parallel") return [step.name || stepKindLabel("parallel"), tn("flow.step.branches", { count: step.branches.length, branches: joinNames(step.branches.map((branch) => pathTitle(step, branch))) })];
  return [step.name || stepKindLabel("decision"), t("flow.step.paths", { paths: joinNames(step.paths.map((path) => pathTitle(step, path))) })];
}

// stepToggle is the line of a step, closed or open. It opens the step.
function stepToggle(step, opened) {
  const [title, what, who] = stepSentence(step);
  const toggle = flowButton("step-open", "", () => openStep(step.uid));
  toggle.setAttribute("aria-expanded", String(opened));
  const disc = element("span", `flow-disc flow-${step.type}`);
  disc.append(icon(step.type));
  const words = element("span", "step-words");
  words.append(element("span", "step-title", title), element("span", "step-what", what));
  toggle.append(disc, words);
  if (who) toggle.append(element("span", "step-who", who));
  return toggle;
}

// stepCard draws the step at a position of a list: that of the workflow, or that of a path, which is
// the last one of branches.
function stepCard(stepObj, list, index, branches) {
  const opened = isStepOpen(stepObj);
  const card = element("article", `step-builder-card step-kind-${stepObj.type}${opened ? " is-open" : ""}${stepObj.uid === workflowEditorState.open ? " is-picked" : ""}`);
  card.dataset.uid = stepObj.uid;

  const header = element("div", "step-card-header");
  const identity = element("div", "step-card-identity");
  identity.append(stepToggle(stepObj, opened));

  const menu = stepMenu(stepObj, (summary) => {
    if (GoWorkerLogic.lanesOf(stepObj).length) deleteDecision(stepObj, summary);
    else removeStep(list, index, []);
  });
  menu.classList.add("step-menu");
  header.onkeydown = (event) => {
    const delta = { ArrowUp: -1, ArrowDown: 1 }[event.key];
    if (!delta || !event.altKey || event.target.closest("[role=combobox]")) return;
    event.preventDefault();
    moveStep(stepObj, delta, ".step-open");
  };
  const controls = element("div", "step-card-controls");
  controls.append(menu);
  header.append(identity, controls);

  const body = element("div", "step-card-body");
  if (stepObj.type === "agent") body.append(...agentStepFields(stepObj));
  else if (stepObj.type === "check") body.append(element("p", "step-check-note", t("workflows.step.check_note")));
  else if (usesTool(stepObj)) body.append(...toolStepFields(stepObj));
  else if (stepObj.type === "workflow") body.append(...sendStepFields(stepObj));
  else if (stepObj.type === "parallel") body.append(...parallelFields(stepObj, branches));
  else if (stepObj.type === "approval") body.append(...approvalStepFields(stepObj));
  else body.append(...decisionBody(stepObj, branches));
  const cardErr = element("p", "field-error dynamic-field-error step-error-card");
  cardErr.id = `step-error-${stepObj.uid}`;
  cardErr.setAttribute("role", "alert");
  cardErr.hidden = true;
  body.append(cardErr);
  body.hidden = !opened;
  card.append(header, body);
  return card;
}

// moveStep puts a step one place up or down in its own list.
function moveStep(step, delta, focus) {
  const { list, index } = placeOf(step);
  if (!list[index + delta]) return;
  list.splice(index + delta, 0, ...list.splice(index, 1));
  cleanStepRefs(workflowEditorState.steps);
  renderEditorSteps();
  focusFlow(step.uid, focus);
  announceFlow(t("flow.step.moved", { step: stepTitle(step), n: index + delta + 1, total: list.length }));
}

// removeStep puts the kept steps in the place of the one that goes away, and offers to undo it.
function removeStep(list, index, kept) {
  const before = structuredClone(workflowEditorState.steps);
  const { open } = workflowEditorState;
  const removed = list[index];
  list.splice(index, 1, ...kept);
  cleanStepRefs(workflowEditorState.steps);
  renderEditorSteps();
  offerUndo(t("flow.step.removed", { step: stepTitle(removed) }), () => {
    workflowEditorState.steps = before;
    workflowEditorState.open = open;
    renderEditorSteps();
    focusFlow(removed.uid, ".step-open");
  });
  const next = list[Math.min(index, list.length - 1)];
  if (next) focusFlow(next.uid, ".step-open");
  else ($("workflow-steps-list").querySelector(".step-open") ?? $("workflow-add-step-agent")).focus();
}

// offerUndo shows what went away with a way back. It stays until the next change, which it would lose.
function offerUndo(text, undo) {
  const bar = $("workflow-undo");
  workflowEditorState.undoable = draftText();
  bar.replaceChildren(element("span", "", text), flowButton("action-button", t("flow.undo"), () => {
    bar.hidden = true;
    undo();
    announceFlow(t("flow.undone"));
  }));
  bar.hidden = false;
}

function syncUndo() {
  if (!$("workflow-undo").hidden && draftText() !== workflowEditorState?.undoable) $("workflow-undo").hidden = true;
}

// stepBlock is a part of a step with a name, a line of help and what it holds.
function stepBlock(className, title, hint, ...content) {
  const block = element("div", `step-block ${className}`);
  const words = element("div", "step-block-words");
  words.append(element("span", "subsection-title", title), element("small", "subsection-hint", hint));
  block.append(words, ...content);
  return block;
}

function stepProblem(field) {
  const problem = element("p", `field-error dynamic-field-error step-error-${field}`);
  problem.setAttribute("role", "alert");
  problem.hidden = true;
  return problem;
}

// timesSelect chooses how many times something repeats, from 1 to 5, or what happens without a number.
function timesSelect(className, name, none, value, change) {
  const times = [1, 2, 3, 4, 5].map((count) => [String(count), tn("workflows.step.times", { count })]);
  const known = value === "" || times.some(([id]) => id === String(value));
  const select = flowSelect(name, [["", none], ...times, ...(known ? [] : [[String(value), String(value)]])], String(value), change);
  select.className = className;
  return select;
}

// agentStepFields asks who does the step and what it does, then what goes in and out of it.
function agentStepFields(stepObj) {
  const promptField = element("label", "form-field");
  promptField.append(element("span", "", t("workflows.step.prompt_label")));
  const promptArea = element("textarea", "step-prompt-textarea");
  promptArea.rows = 3;
  promptArea.placeholder = t("workflows.step.prompt_placeholder");
  promptArea.value = stepObj.prompt;
  promptArea.addEventListener("input", () => {
    stepObj.prompt = promptArea.value;
  });
  promptArea.addEventListener("change", () => refreshStepWords(stepObj));
  promptField.append(promptArea);
  appendHint(promptField, "workflows.step.prompt_hint");
  promptField.append(stepProblem("prompt"));

  const { list, index } = placeOf(stepObj);
  const beforeCheck = stepObj.check || list[index + 1]?.type === "check" || stepObj.max_fix_attempts !== "";
  return [
    buildMemberField(stepObj), promptField,
    ...receivesBlock(stepObj), handsOverBlock(stepObj), ...loopBlock(stepObj), ...(beforeCheck ? [fixBlock(stepObj)] : []),
    moreOptions(stepObj),
  ];
}

// receivesBlock chooses the earlier steps whose answers the agent reads. The first step has none.
function receivesBlock(stepObj) {
  const earlier = earlierSteps(stepObj);
  if (earlier.length === 0) return [];
  const checks = renderStepRefsCheckboxes(earlier, stepObj.from, (refId, checked) => {
    const set = new Set(stepObj.from);
    if (checked) set.add(refId);
    else set.delete(refId);
    stepObj.from = earlier.map((e) => e.id).filter((id) => set.has(id));
  });
  return [stepBlock("step-from-group", t("workflows.step.from_label"), t("workflows.step.from_hint"), checks, stepProblem("from"))];
}

function handsOverBlock(stepObj) {
  const outList = element("div", "output-fields-list");
  renderAnswerRows(stepObj.outputFields, outList, true);
  const add = flowButton("action-button add-step-btn step-add-output-btn", t("workflows.step.output_add"), () => {
    stepObj.outputFields.push(newEditorField());
    renderAnswerRows(stepObj.outputFields, outList, true);
    const names = outList.querySelectorAll(".field-name-input");
    names[names.length - 1]?.focus();
  });
  return stepBlock("step-output-group", t("workflows.step.output_label"), t("workflows.step.output_hint"), outList, add, stepProblem("output"));
}

// loopBlock chooses the earlier step that this one sends the work back to, when, and how many times.
function loopBlock(stepObj) {
  const targets = loopTargets(stepObj);
  if (targets.length === 0) return [];
  const { rework } = stepObj;
  const change = (apply) => {
    changeGraph(t("flow.loop.changed", { step: stepTitle(stepObj) }), apply);
    focusFlow(stepObj.uid, ".step-loop-group select");
  };
  const names = targets.map((id) => [id, GoWorkerLogic.inputLabel(id)]);
  if (stepObj.type === "approval") {
    const select = flowSelect(t("flow.loop.revise"), [["", t("flow.loop.revise_last", { step: names.at(-1)[1] })], ...names], stepObj.revise, (id) => change(() => { stepObj.revise = id; }));
    return [stepBlock("step-loop-group is-line", t("flow.loop.revise"), t("flow.loop.revise_hint"), select, stepProblem("loop"))];
  }
  const where = flowSelect(t("flow.loop.where"), [["", t("flow.loop.nowhere")], ...names], rework?.step ?? "", (id) => change(() => {
    stepObj.rework = !id ? null : rework ? { ...rework, step: id } : newLoop(stepObj, id);
  }));
  const rows = [flowField(t("flow.loop.where"), where)];
  if (rework) {
    const answers = stepObj.outputFields.filter(({ kind }) => kind === "choice")
      .flatMap((field) => field.choices.split(",").map((one) => one.trim()).filter(Boolean).map((choice) => [`${field.uid}/${choice}`, t("flow.loop.when_is", { field: field.name, value: choice })]));
    const now = `${rework.field}/${rework.equals}`;
    const when = flowSelect(t("flow.loop.when"), [...(answers.some(([id]) => id === now) ? [] : [[now, t("flow.loop.when_choose")]]), ...answers], now, (chosen) => change(() => {
      const [field, ...rest] = chosen.split("/");
      stepObj.rework = { ...rework, field, equals: rest.join("/") };
    }));
    const times = flowSelect(t("flow.loop.most"), [1, 2, 3, 4, 5].map((count) => [String(count), tn("workflows.step.times", { count })]), rework.max_rounds, (value) => change(() => {
      stepObj.rework = { ...rework, max_rounds: value };
    }));
    rows.push(flowField(t("flow.loop.when"), when), flowField(t("flow.loop.most"), times));
  }
  const grid = element("div", "loop-fields");
  grid.append(...rows);
  return [stepBlock("step-loop-group", t("flow.loop.title"), t("flow.loop.hint"), grid, stepProblem("loop"))];
}

function fixBlock(stepObj) {
  const select = timesSelect("step-fix-attempts-input", t("workflows.step.fix_attempts_label"), t("workflows.step.fix_attempts_none"), stepObj.max_fix_attempts, (value) => {
    stepObj.max_fix_attempts = value;
    renderEditorMap();
  });
  return stepBlock("step-fix-group is-line", t("workflows.step.fix_attempts_label"), t("workflows.step.fix_attempts_hint"), select, stepProblem("max_fix_attempts"));
}

function moreOptions(stepObj) {
  const more = element("details", "advanced drawer-advanced step-advanced");
  more.open = Boolean(stepObj.advancedOpen);
  more.addEventListener("toggle", () => {
    stepObj.advancedOpen = more.open;
  });
  const toggle = (field, className) => {
    const row = element("label", "toggle-row");
    const copy = element("span", "toggle-copy");
    copy.append(
      element("span", "toggle-title", t(`workflows.step.${field}_label`)),
      element("small", "toggle-desc", t(`workflows.step.${field}_hint`)),
    );
    const input = element("input", `toggle-input ${className}`);
    input.type = "checkbox";
    input.checked = Boolean(stepObj[field]);
    input.addEventListener("change", () => {
      stepObj[field] = input.checked;
    });
    row.append(copy, input);
    return row;
  };
  more.append(element("summary", "", t("workflows.step.advanced")), toggle("asks", "step-asks-input"), stepProblem("asks"),
    toggle("fresh_session", "step-fresh-session-input"), stepProblem("fresh_session"));
  return more;
}

function approvalStepFields(stepObj) {
  const candidates = earlierSteps(stepObj).filter(
    (e) => e.near && ["agent", "check", "tool", "action", "workflow", "parallel"].includes(e.type) || stepObj.of.includes(e.id),
  );
  const checks = renderStepRefsCheckboxes(candidates, stepObj.of, (refId, checked) => {
    const set = new Set(stepObj.of);
    if (checked) set.add(refId);
    else set.delete(refId);
    stepObj.of = candidates.map((e) => e.id).filter((id) => set.has(id));
    refreshStepWords(stepObj);
  });
  if (candidates.length === 0) checks.append(element("small", "chip-empty", t("workflows.step.of_empty")));
  const revisions = timesSelect("step-max-revisions-input", t("workflows.step.max_revisions_label"), t("workflows.step.max_revisions_placeholder"), stepObj.max_revisions, (value) => {
    stepObj.max_revisions = value;
  });
  return [
    stepBlock("step-of-group", t("workflows.step.of_label"), t("workflows.step.of_hint"), checks, stepProblem("of")),
    stepBlock("is-line", t("workflows.step.max_revisions_label"), t("workflows.step.max_revisions_hint"), revisions, stepProblem("max_revisions")),
    ...loopBlock(stepObj),
  ];
}

// refreshStepWords writes the line of a step and the map again, without drawing its fields.
function refreshStepWords(step) {
  const line = $("workflow-steps-list").querySelector(`[data-uid="${step.uid}"] .step-open`);
  line?.replaceChildren(...stepToggle(step, true).childNodes);
  renderEditorMap();
}

function renderWorkflowDrawerFromState() {
  if (!workflowEditorState) return;
  const isNew = workflowEditorState.isNew;
  $("workflow-drawer-title").textContent = isNew
    ? t("workflows.drawer.new_title")
    : t("workflows.drawer.edit_title", { name: workflowEditorState.originalName });

  const kicker = $("workflow-drawer-kicker");
  if (isNew) {
    kicker.hidden = true;
    kicker.textContent = "";
  } else {
    kicker.hidden = false;
    kicker.textContent = t("workflows.drawer.kicker", { name: workflowEditorState.originalName });
  }

  $("workflow-name").value = workflowEditorState.name;
  $("workflow-description").value = workflowEditorState.description;
  $("workflow-delete").hidden = isNew;
  syncRename();

  renderEditorProjects();
  renderEditorInputs();
  renderEditorSteps();
}

// draftText is what the editor would publish. When it differs from the first one, there is work to lose.
function draftText() {
  const { name, triggers } = workflowEditorState;
  const launch = Boolean(GoWorkerLogic.launchTool(currentConfig)) && $("workflow-launch").checked;
  return JSON.stringify([name, launch, editorStateToEditPayload(workflowEditorState, true), triggers.map((draft) => [draft.id, draftDefinition(draft, ""), draft.password])]);
}

// isWorkflowChanged says that the editor has work that nobody published.
function isWorkflowChanged() {
  return Boolean(workflowEditorState) && draftText() !== workflowEditorState.saved;
}

// syncPublish says whether there is something to publish. A new workflow always can be, and so can one
// that the coordinator is about to launch.
function syncPublish() {
  if (!workflowEditorState || workflowEditorState.publishing) return;
  const launch = syncLaunch();
  const changed = isWorkflowChanged();
  $("workflow-drawer-publish").disabled = !changed && !workflowEditorState.isNew && !launch?.changed;
  $("workflow-drawer-state").textContent = workflowEditorState.isNew ? "" : t(changed ? "workflows.drawer.changed" : "workflows.drawer.unchanged");
}

function openWorkflowEditor(workflowName, templateKind, triggerEl) {
  if (!currentConfig) return;
  setWorkflowsFeedback("");
  clearWorkflowDrawerErrors();
  pendingWorkflowAuthority = null;
  workflowEditorState = buildInitialEditorState(workflowName, templateKind, triggerEl);
  startLaunch();
  renderWorkflowDrawerFromState();
  const drawer = $("workflow-drawer");
  if (!drawer.open) drawer.showModal();
  workflowEditorState.saved = draftText();
  fitGraph(readableZoom);
  syncPublish();
  $("workflow-undo").hidden = true;
  if (workflowEditorState.isNew) {
    $("workflow-name").focus();
  } else {
    const firstCtrl = drawer.querySelector("#workflow-projects-list input, .step-profile-select, .step-prompt-textarea, #workflow-drawer-publish");
    firstCtrl?.focus();
  }
}

// newEditorField is an empty row of the task data or of the answers of a step.
function newEditorField() {
  return {
    uid: nextEditorUid(), originalName: "", name: "", kind: "text", integerEnum: false, required: true,
    choices: "", max_bytes: "", description: "", advancedOpen: false,
  };
}

function newEditorStep(type, profile = "") {
  return {
    uid: nextEditorUid(),
    id: "",
    originalId: "",
    type,
    profile,
    role: "",
    crossProvider: false,
    prompt: "",
    from: [],
    of: [],
    outputFields: [],
    outputMaxBytes: "",
    max_fix_attempts: "",
    max_revisions: "",
    fresh_session: false,
    asks: false,
    rework: null,
    revise: "",
    advancedOpen: false,
  };
}

// addStep puts a new step in a list, that of the workflow or that of a path: at its end, or at index.
// firstProfile is the member that a new step starts with. One that launches tasks is the last choice:
// a workflow that it can launch must not have it.
function firstProfile() {
  const options = profileOptionsList(currentConfig, "").map(({ value }) => value);
  return options.find((id) => !currentConfig.profiles?.[id]?.tools?.includes("task.submit")) ?? options[0] ?? "";
}

function addStep(type, list, index = list.length) {
  const step = newEditorStep(type, type === "agent" ? firstProfile() : "");
  step.id = GoWorkerLogic.nextStepId(type, allStepIds());
  if (type === "decision") Object.assign(step, { name: "", paths: newDecisionPaths(), unknown: "", trying: newTry() });
  list.splice(index, 0, step);
  workflowEditorState.open = step.uid;
  if (type === "tool") Object.assign(step, { tool: "", with: {}, goOn: false });
  if (type === "action") Object.assign(step, toolToEditor({ type }));
  if (type === "workflow") Object.assign(step, sendToEditor({}));
  if (type === "parallel") Object.assign(step, newParallel());
  if (type === "approval") step.of = earlierSteps(step).filter((earlier) => earlier.near && ["agent", "parallel"].includes(earlier.type)).map(({ id }) => id);
  renderEditorSteps();
  focusFlow(step.uid, ".step-profile-select", ".step-of-group input", ".tool-step-choice", ".send-step-target", ".decision-name", ".step-remove-btn");
}

function editorStateToEditPayload(state, forPreview = false) {
  const name = state.isNew
    ? (state.name.trim() || (forPreview ? "new-workflow" : ""))
    : newWorkflowName(state);

  const fieldsPayload = (fields) => fields.filter((item) => item.name.trim() || !forPreview).map((item) => ({
    originalName: item.originalName || undefined,
    name: item.name.trim(),
    kind: item.kind,
    integerEnum: item.integerEnum,
    required: Boolean(item.required),
    choices: item.choices,
    max_bytes: item.max_bytes.trim(),
    description: (item.description ?? "").trim(),
    ...(item.kind === "list" && { max_items: item.max_items.trim(), fields: fieldsPayload(item.fields) }),
  }));
  const inputs = fieldsPayload(state.inputs);

  const stepPayload = (s) => {
    if (s.type === "decision") return decisionPayload(s, stepPayload);
    if (usesTool(s)) return toolStepPayload(s);
    if (s.type === "workflow") return sendStepPayload(s);
    if (s.type === "parallel") return parallelPayload(s, stepPayload);
    if (s.type === "check") {
      return { id: s.id, originalId: s.originalId, type: "check" };
    }
    if (s.type === "approval") {
      return {
        id: s.id,
        originalId: s.originalId,
        type: "approval",
        of: [...s.of],
        max_revisions: s.max_revisions.trim(),
        revise: s.revise || null,
      };
    }
    const validOutputFields = fieldsPayload(s.outputFields);
    return {
      id: s.id,
      originalId: s.originalId,
      type: "agent",
      profile: s.profile,
      role: s.role,
      ...(s.check && { check: true }),
      prompt: s.prompt,
      from: [...s.from],
      output: validOutputFields.length > 0
        ? { fields: validOutputFields, max_bytes: s.outputMaxBytes.trim() }
        : null,
      max_fix_attempts: s.max_fix_attempts.trim(),
      fresh_session: Boolean(s.fresh_session),
      asks: Boolean(s.asks),
      rework: s.rework ? {
        step: s.rework.step,
        when: { field: s.outputFields.find(({ uid }) => uid === s.rework.field)?.name.trim() ?? "", equals: s.rework.equals },
        max_rounds: Number(s.rework.max_rounds),
      } : null,
    };
  };

  return {
    isNew: forPreview ? undefined : state.isNew,
    originalName: !forPreview && !state.isNew ? name : undefined,
    name,
    description: state.description.trim(),
    projects: [...state.projects],
    inputs,
    starts_from: state.inputs.find(({ uid }) => uid === state.startsFrom)?.name.trim() ?? "",
    steps: state.steps.map(stepPayload),
    ...(state.push && { push: true }),
  };
}

function openWorkflowYamlPreview() {
  if (!workflowEditorState) return;
  const base = currentConfig ? renamedConfig() : { apiVersion: "goworker/v1", workflows: {} };
  const payload = editorStateToEditPayload(workflowEditorState, true);
  const previewConfig = {
    ...base,
    workflows: { ...(base.workflows ?? {}) },
  };
  let wfObj;
  try {
    const edited = GoWorkerLogic.applyWorkflowEdit(previewConfig, payload);
    wfObj = edited.workflows[payload.name];
  } catch {
    wfObj = {
      projects: payload.projects,
      steps: payload.steps,
    };
  }
  const own = Object.entries(withDraftTriggers(base, payload.name).triggers ?? {}).filter(([, { target }]) => target?.workflow === payload.name);
  $("workflow-yaml-code").textContent = GoWorkerLogic.toYAML(own.length ? { workflows: { [payload.name]: wfObj }, triggers: Object.fromEntries(own) } : { [payload.name]: wfObj });
  $("workflow-yaml-copied").textContent = "";
  const dialog = $("workflow-yaml-dialog");
  if (!dialog.open) dialog.showModal();
  $("workflow-yaml-copy").focus();
}

async function copyYamlToClipboard() {
  const text = $("workflow-yaml-code").textContent || "";
  const status = $("workflow-yaml-copied");
  let copied = false;
  try {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      await navigator.clipboard.writeText(text);
      copied = true;
    }
  } catch {
    copied = false;
  }
  if (!copied) {
    try {
      const temp = element("textarea", "sr-only");
      temp.value = text;
      $("workflow-yaml-dialog").append(temp);
      temp.select();
      copied = document.execCommand("copy");
      temp.remove();
    } catch {
      copied = false;
    }
  }
  status.textContent = copied ? t("workflows.yaml.copied") : t("workflows.yaml.copy_failed");
}

// showInStart opens the first card when it holds the node, because a closed card hides its errors.
function showInStart(node) {
  if (workflowEditorState.open === "start" || !node?.closest?.("#workflow-start-body")) return;
  workflowEditorState.open = "start";
  renderEditorSteps();
}

function showTopSectionError(errId, message, focusEl) {
  const el = $(errId);
  showInStart(el);
  if (el) {
    el.hidden = false;
    el.textContent = message;
  }
  if (focusEl) {
    focusEl.setAttribute("aria-invalid", "true");
    focusEl.focus();
  }
}

function showInputRowError(rowEl, field, message, openAdvanced = false) {
  if (!rowEl) return false;
  showInStart(rowEl);
  if (openAdvanced) {
    const more = rowEl.querySelector(".field-more[aria-expanded=false]");
    if (more && !more.hidden) more.click();
  }
  const errEl = rowEl.querySelector(".dynamic-field-error");
  if (errEl) {
    errEl.hidden = false;
    errEl.textContent = message;
  }
  const selector = { max_bytes: ".field-max-bytes-input", description: ".field-description-input", enum: ".field-choices-input", type: ".field-type-select", max_items: ".field-max-items-input", fields: ".list-add-field" }[field] ?? ".field-name-input";
  const ctrl = rowEl.querySelector(selector) || rowEl.querySelector(".field-name-input");
  if (ctrl) {
    ctrl.setAttribute("aria-invalid", "true");
    ctrl.focus();
  }
  return true;
}

// unfoldPaths opens the paths around a step, so that what is wrong in it can be seen.
function unfoldPaths(branches, uid = "") {
  const folded = branches.filter(({ path }) => path.folded);
  if (folded.length === 0 && (!uid || workflowEditorState.open === uid)) return;
  if (uid) workflowEditorState.open = uid;
  for (const { path } of folded) path.folded = false;
  renderEditorSteps();
}

function showStepCardError({ step, branches }, field, message, openAdvanced = false) {
  unfoldPaths(branches, step.uid);
  const card = $("workflow-steps-list").querySelector(`[data-uid="${step.uid}"]`);
  if (!card) return false;
  if (step.paths || step.branches) {
    showTopSectionError(`step-error-${step.uid}`, message, card.querySelector(".decision-name"));
    return true;
  }
  if (openAdvanced) {
    const adv = card.querySelector("details.step-advanced");
    if (adv) adv.open = true;
  }
  const errEl = card.querySelector(`.step-error-${field}`) || card.querySelector(".step-error-card");
  if (errEl) {
    errEl.hidden = false;
    errEl.textContent = message;
  }
  const controlMap = {
    profile: ".member-picker",
    prompt: ".step-prompt-textarea",
    tool: ".tool-step-choice",
    target: ".send-step-target",
    list: ".send-step-list",
    project: ".send-step-project",
    wait: ".send-step-wait",
    of: ".step-of-group input",
    from: ".step-from-group input",
    output: ".step-output-group .field-name-input, .step-add-output-btn",
    max_fix_attempts: ".step-fix-attempts-input",
    fresh_session: ".step-fresh-session-input",
    asks: ".step-asks-input",
    max_revisions: ".step-max-revisions-input",
    loop: ".step-loop-group select",
    card: ".member-picker, .step-of-group input, .step-open",
  };
  const ctrl = card.querySelector(controlMap[field] || controlMap.card);
  if (ctrl) {
    if (["INPUT", "SELECT", "TEXTAREA"].includes(ctrl.tagName) || ctrl.className === "member-picker") {
      ctrl.setAttribute("aria-invalid", "true");
    }
    ctrl.focus();
  }
  return true;
}

function showOutputRowError({ step, branches }, { row, field, text }) {
  unfoldPaths(branches, step.uid);
  const card = $("workflow-steps-list").querySelector(`[data-uid="${step.uid}"]`);
  showInputRowError(card?.querySelector(`[data-field-uid="${row}"]`), field, text);
}

// answersProblem finds what is wrong in the answers of a step, or in what the items of a list have.
function answersProblem(fields) {
  const seen = new Set();
  for (const { uid: row, kind, name: written, choices, max_items: most, fields: parts } of fields) {
    const name = written.trim();
    if (!name) return { row, field: "name", text: t("workflows.step.output_name_required") };
    if (!GoWorkerLogic.isValidManifestId(name)) return { row, field: "name", text: t("workflows.field.name_invalid") };
    if (seen.has(name)) return { row, field: "name", text: t("workflows.step.output_duplicate", { name }) };
    seen.add(name);
    if (kind === "choice" && !fieldChoices({ choices }).length) return { row, field: "enum", text: t("workflows.inputs.choices_required") };
    if (kind !== "list") continue;
    if (!/^\d+$/.test(most.trim()) || Number(most) < 1 || Number(most) > maxListItems) return { row, field: "max_items", text: t("workflows.step.list_most_required", { max: maxListItems }) };
    if (!parts.length) return { row, field: "fields", text: t("workflows.step.list_empty") };
    const inside = answersProblem(parts);
    if (inside) return inside;
  }
  return null;
}

// showPathError shows what is wrong in a path next to it, with the focus on the rule or on what fixes it.
function showPathError({ step, branches }, path, message, selector) {
  unfoldPaths([...branches, { step, path }], step.uid);
  const card = $("workflow-steps-list").querySelector(`[data-uid="${path.uid}"]`);
  showTopSectionError(`path-error-${path.uid}`, message, card.querySelector(selector) ?? card.querySelector(".path-toggle"));
}

// validateDecision refuses a rule that is not complete, which the daemon would also refuse.
function validateDecision(place) {
  const { step } = place;
  const sources = ruleSources(step);
  for (const path of step.paths) {
    for (const [index, rule] of path.rules.entries()) {
      const problem = ruleProblem(step, path, rule, sources);
      if (!problem) continue;
      const row = `.path-rule:nth-child(${index + 1})`;
      const control = rule.asking ? ".ask-question" : sourceOf(rule, sources)?.sure ? ".path-rule-value > *" : "select";
      showPathError(place, path, problem, `${row} ${control}`);
      return false;
    }
  }
  return true;
}

function validateWorkflowFormBeforePublish() {
  if (!workflowEditorState) return false;
  const name = workflowEditorState.name.trim();
  const taken = nameTaken(name, workflowEditorState.originalName);
  const nameProblem = !name ? t("workflows.field.name_required") : !GoWorkerLogic.isValidManifestId(name) ? t("workflows.field.name_invalid") : taken ? t("workflows.field.name_taken", { name }) : "";
  if (nameProblem) {
    showTopSectionError("error-workflow-name", nameProblem, $("workflow-name"));
    return false;
  }

  if (!workflowEditorState.projects.length && Object.keys(currentConfig?.projects ?? {}).length) {
    const firstProjBox = $("workflow-projects-list").querySelector("input");
    showTopSectionError("error-workflow-projects", t("workflows.field.projects_required"), firstProjBox);
    return false;
  }

  const inputRows = $("workflow-inputs-list").querySelectorAll(".input-row-card");
  const seenInputs = new Set();
  for (let i = 0; i < workflowEditorState.inputs.length; i++) {
    const item = workflowEditorState.inputs[i];
    const rowEl = inputRows[i];
    const name = item.name.trim();
    if (!name) {
      showInputRowError(rowEl, "name", t("workflows.inputs.name_required"));
      return false;
    }
    if (!GoWorkerLogic.isValidManifestId(name)) {
      showInputRowError(rowEl, "name", t("workflows.field.name_invalid"));
      return false;
    }
    if (seenInputs.has(name)) {
      showInputRowError(rowEl, "name", t("workflows.inputs.duplicate", { name }));
      return false;
    }
    seenInputs.add(name);
    if (item.kind === "choice") {
      const choices = item.choices.split(",").map((c) => c.trim()).filter(Boolean);
      if (choices.length === 0) {
        showInputRowError(rowEl, "enum", t("workflows.inputs.choices_required"));
        return false;
      }
    }
  }

  if (workflowEditorState.steps.length === 0) {
    showTopSectionError("error-workflow-steps", t("workflows.steps.required"));
    $("workflow-add-step-agent").focus();
    return false;
  }

  for (const place of GoWorkerLogic.placedSteps(workflowEditorState.steps)) {
    const { step } = place;
    if (step.type === "agent") {
      if (!step.profile && !step.role) {
        showStepCardError(place, "profile", t("workflows.step.member_required"));
        return false;
      }
      if (step.role && !teamRoleCounts(currentConfig).has(step.role)) {
        showStepCardError(place, "profile", t("workflows.step.role_nobody", { role: step.role }));
        return false;
      }
      if (step.rework) {
        const asked = step.outputFields.find(({ uid }) => uid === step.rework.field);
        if (!asked?.choices.split(",").some((one) => one.trim() === step.rework.equals)) {
          showStepCardError(place, "loop", t("flow.loop.when_required"));
          return false;
        }
      }
      const problem = answersProblem(step.outputFields);
      if (problem) {
        showOutputRowError(place, problem);
        return false;
      }
    } else if (step.type === "approval") {
      if (step.of.length === 0) {
        showStepCardError(place, "of", t("workflows.step.of_required"));
        return false;
      }
      if (!earlierSteps(step).some(({ id, sure, near }) => sure && near && step.of.includes(id))) {
        showStepCardError(place, "of", t("workflows.step.of_sure"));
        return false;
      }
    } else if (usesTool(step) && toolStepProblem(step)) {
      showStepCardError(place, "tool", toolStepProblem(step));
      return false;
    } else if (step.type === "workflow" && sendStepProblem(step)) {
      showSendProblem(place, sendStepProblem(step));
      return false;
    } else if (step.type === "parallel" && parallelProblem(step)) {
      const { branch, text } = parallelProblem(step);
      if (branch) showPathError(place, branch, text, ".path-add-step > summary");
      else showStepCardError(place, "card", text);
      return false;
    } else if (step.type === "decision" && !validateDecision(place)) {
      return false;
    }
  }
  return validateReviews() && validateDraftTriggers();
}

// validateReviews refuses changes that reach the end without a review when a decision chooses the way, or
// when a parallel branch makes them.
function validateReviews() {
  const [gap] = reviewGaps();
  if (!gap) return true;
  const { steps } = workflowEditorState;
  unfoldPaths(GoWorkerLogic.placedSteps(steps).flatMap(({ step }) => GoWorkerLogic.lanesOf(step).map((path) => ({ step, path }))), gap.path?.uid);
  $("workflow-steps-list").querySelector(".review-warning:not([hidden]) .review-fix").focus();
  return false;
}

// pathAt finds a path of a decision, or a branch of a parallel step, by its position.
function pathAt(decision, index) {
  if (decision?.branches) return decision.branches[index];
  return index === GoWorkerLogic.elsePath ? decision?.paths?.at(-1) : decision?.paths?.[index];
}

// placeAt finds the step that the daemon names by its position in each list, from the outside in.
function placeAt({ stepIndex, inside = [] }) {
  let step = workflowEditorState.steps[stepIndex];
  const branches = [];
  for (const [pathIndex, index] of inside) {
    const path = pathAt(step, pathIndex);
    branches.push({ step, path });
    step = path?.steps[index];
  }
  return step && { step, branches };
}

function handleWorkflowSaveError(error, workflowName) {
  const code = error instanceof RequestError ? error.payload?.code : "";
  if (code === "REVISION_CONFLICT") {
    $("workflow-drawer-conflict").hidden = false;
    $("workflow-drawer-reload").focus();
    return;
  }
  if (code === "CONFIG_INVALID") {
    const path = error.payload?.path ?? "";
    const detail = GoWorkerLogic.configReason(error.payload) || t("errors.CONFIG_INVALID");
    const mapped = GoWorkerLogic.workflowFieldForPath(path, workflowName);
    if (mapped) {
      if (mapped.section === "name") {
        showTopSectionError("error-workflow-name", detail, $("workflow-name"));
        return;
      }
      if (mapped.section === "description") {
        showTopSectionError("error-workflow-description", detail, $("workflow-description"));
        return;
      }
      if (mapped.section === "projects") {
        showTopSectionError("error-workflow-projects", detail, $("workflow-projects-list").querySelector("input"));
        return;
      }
      if (mapped.section === "inputs") {
        showTopSectionError("error-workflow-inputs", detail, $("workflow-add-input"));
        return;
      }
      if (mapped.section === "input") {
        const rows = Array.from($("workflow-inputs-list").querySelectorAll(".input-row-card"));
        const match = rows.find((r) => r.dataset.fieldName === mapped.inputName);
        if (showInputRowError(match, mapped.field, detail, mapped.advanced)) return;
      }
      if (mapped.section === "steps") {
        showTopSectionError("error-workflow-steps", detail, $("workflow-add-step-agent"));
        return;
      }
      if (mapped.section === "step") {
        const place = placeAt(mapped);
        const path = mapped.field === "path" && pathAt(place?.step, mapped.pathIndex);
        if (path) {
          showPathError(place, path, detail, "select");
          return;
        }
        // What a workflow step says of its input, or of a failure, has a control of its own.
        if (place?.step.type === "workflow" && mapped.field === "tool" && showSendProblem(place, { field: mapped.input ? "input" : "wait", input: mapped.input, text: detail })) return;
        if (place && showStepCardError(place, mapped.field, detail, mapped.advanced)) return;
      }
    }
    const topErr = $("workflow-drawer-error");
    topErr.hidden = false;
    topErr.textContent = path ? `${t("submit.at", { path })}: ${detail}` : detail;
    return;
  }
  const topErr = $("workflow-drawer-error");
  topErr.hidden = false;
  topErr.textContent = errorText(error);
}

// adoptConfig takes the configuration that was just published and draws the cards again, and the state
// with it: New task takes its workflows and projects from there.
async function adoptConfig(response, fallbackConfig) {
  currentConfigRevision = response?.revision ?? currentConfigRevision;
  currentConfig = response?.config !== undefined ? response.config : fallbackConfig;
  workflowsConfigLoaded = true;
  homeConfigChecked = true;
  renderOnboarding();
  await Promise.all([loadWorkflows(), refreshState()]);
}

// publishConfig publishes a configuration. A change of permissions first asks the person.
// stopped words the tasks that stop with it, when they cannot go on with the new configuration.
async function publishConfig(config, { opener, onPublished, onError, stopped }) {
  const expected = currentConfigRevision || "none";
  try {
    await onPublished(await request("./config", post(JSON.stringify({ expected, config, confirm: false }))));
  } catch (error) {
    if (error instanceof RequestError && error.payload?.code === "AUTHORITY_CONFIRMATION") {
      openWorkflowAuthorityModal({
        expected,
        config,
        changes: error.payload?.changes,
        stops: error.payload?.stops,
        stopped,
        opener,
        onConfirmed: onPublished,
        onError,
      });
    } else {
      onError(error);
    }
  }
}

async function finishWorkflowSave(response, fallbackConfig, workflowName, isNew) {
  const drafts = workflowEditorState?.triggers ?? [];
  if (workflowEditorState) {
    workflowEditorState.savedWorkflowName = workflowName;
  }
  await adoptConfig(response, fallbackConfig);
  const problems = await finishDraftTriggers(drafts);
  $("workflow-drawer").close();
  setWorkflowsFeedback(
    problems || (isNew ? t("workflows.saved_new", { name: workflowName }) : t("workflows.saved_edit", { name: workflowName })),
    problems ? "red" : "green",
  );
}

async function submitWorkflowDrawer(event) {
  event.preventDefault();
  if (!currentConfig || !workflowEditorState) return;
  clearWorkflowDrawerErrors();
  pendingWorkflowAuthority = null;

  workflowEditorState.name = $("workflow-name").value.trim();

  if (!validateWorkflowFormBeforePublish()) return;

  const isNew = workflowEditorState.isNew;
  const workflowName = workflowEditorState.name;
  let nextConfig;
  try {
    nextConfig = withDraftTriggers(GoWorkerLogic.applyWorkflowEdit(
      renamedConfig(),
      editorStateToEditPayload(workflowEditorState, false),
    ), workflowName);
    const launch = syncLaunch();
    if (launch?.changed) nextConfig = launch.on ? GoWorkerLogic.withLauncher(nextConfig, launch.members[0], workflowName) : GoWorkerLogic.withoutLaunch(nextConfig, workflowName);
  } catch (err) {
    if (isNew) {
      showTopSectionError("error-workflow-name", err.message, $("workflow-name"));
    } else {
      const topErr = $("workflow-drawer-error");
      topErr.hidden = false;
      topErr.textContent = err.message;
    }
    return;
  }

  const publishBtn = $("workflow-drawer-publish");
  workflowEditorState.publishing = true;
  publishBtn.disabled = true;
  publishBtn.textContent = t("workflows.drawer.publishing");
  await publishConfig(nextConfig, {
    opener: publishBtn,
    stopped: !isNew && workflowName !== workflowEditorState.originalName ? "workflows.rename.stops" : undefined,
    onPublished: (response) => finishWorkflowSave(response, nextConfig, workflowName, isNew),
    onError: (error) => handleWorkflowSaveError(error, workflowName),
  });
  publishBtn.disabled = false;
  if (workflowEditorState) workflowEditorState.publishing = false;
  publishBtn.textContent = t("workflows.drawer.publish");
}

function openWorkflowAuthorityModal(pending) {
  pendingWorkflowAuthority = pending;
  renderAuthorityChanges($("workflow-authority-changes"), pending.changes, pending.stops, pending.stopped);
  const dialog = $("workflow-authority-dialog");
  if (!dialog.open) dialog.showModal();
  $("workflow-authority-confirm").focus();
}

async function confirmWorkflowAuthorityPublish() {
  const pending = pendingWorkflowAuthority;
  if (!pending) {
    $("workflow-authority-dialog").close();
    return;
  }
  const confirmBtn = $("workflow-authority-confirm");
  const cancelBtn = $("workflow-authority-cancel");
  confirmBtn.disabled = true;
  cancelBtn.disabled = true;
  try {
    // A tool made of code publishes itself, with run.
    const response = pending.run ? await pending.run() : await request("./config", post(JSON.stringify({
      expected: pending.expected,
      config: pending.config,
      confirm: true,
    })));
    pendingWorkflowAuthority = null;
    $("workflow-authority-dialog").close();
    await pending.onConfirmed?.(response);
  } catch (error) {
    const handler = pending.onError;
    pendingWorkflowAuthority = null;
    $("workflow-authority-dialog").close();
    handler?.(error);
  } finally {
    confirmBtn.disabled = false;
    cancelBtn.disabled = false;
  }
}

async function reloadConflictedWorkflowConfig() {
  const reloadBtn = $("workflow-drawer-reload");
  reloadBtn.disabled = true;
  try {
    await loadWorkflows();
    clearWorkflowDrawerErrors();
    if (!workflowEditorState) return;
    if (!currentConfig) {
      $("workflow-drawer").close();
      return;
    }
    if (!workflowEditorState.isNew) {
      const target = workflowEditorState.originalName;
      if (Object.prototype.hasOwnProperty.call(currentConfig.workflows ?? {}, target)) {
        workflowEditorState = buildInitialEditorState(target, null, workflowEditorState.triggerEl);
        startLaunch();
        renderWorkflowDrawerFromState();
        workflowEditorState.saved = draftText();
        syncPublish();
      } else {
        $("workflow-drawer").close();
        setWorkflowsFeedback(t("workflows.reloaded"), "green");
      }
    } else {
      renderEditorProjects();
      renderEditorSteps();
      $("workflow-drawer-publish").focus();
    }
  } finally {
    reloadBtn.disabled = false;
  }
}

function refreshWorkflowsLanguage() {
  setWorkflowsFeedback("");
  if (workflowsConfigLoaded) renderWorkflows();
  if ($("workflow-drawer")?.open && workflowEditorState) {
    renderWorkflowDrawerFromState();
    const publishBtn = $("workflow-drawer-publish");
    syncPublish();
    publishBtn.textContent = workflowEditorState.publishing
      ? t("workflows.drawer.publishing")
      : t("workflows.drawer.publish");
  }
}

function initWorkflowsView() {
  $("workflow-start-icon").append(icon("start"));
  initFlowGraph();
  $("workflow-new-button").addEventListener("click", () => openTemplatePicker($("workflow-new-button")));
  $("workflow-add-card").addEventListener("click", () => openTemplatePicker($("workflow-add-card")));
  $("workflows-go-home").addEventListener("click", () => {
    setTab("cockpit");
    $("onboarding-folder")?.focus();
  });

  $("workflow-template-close").addEventListener("click", () => $("workflow-template-dialog").close());
  for (const btn of $("workflow-template-grid").querySelectorAll("[data-template]")) {
    btn.addEventListener("click", () => {
      const kind = btn.dataset.template;
      const trigger = workflowTemplateTrigger;
      choosingTemplate = true;
      $("workflow-template-dialog").close();
      openWorkflowEditor(null, kind, trigger);
    });
  }
  $("workflow-template-dialog").addEventListener("close", () => {
    if (!choosingTemplate && workflowTemplateTrigger?.isConnected) {
      workflowTemplateTrigger.focus();
    }
    choosingTemplate = false;
  });

  $("workflow-name").addEventListener("input", () => {
    if (!workflowEditorState) return;
    workflowEditorState.name = $("workflow-name").value;
    syncRename();
  });

  $("workflow-description").addEventListener("input", ({ target }) => {
    if (workflowEditorState) workflowEditorState.description = target.value;
  });

  $("workflow-inputs-list").addEventListener("change", () => { if (workflowEditorState) renderStartsFrom(); });
  $("workflow-starts-from").addEventListener("change", ({ target }) => { workflowEditorState.startsFrom = target.value; });
  $("workflow-add-input").addEventListener("click", () => {
    if (!workflowEditorState) return;
    workflowEditorState.inputs.push(newEditorField());
    renderEditorInputs();
    const inputs = $("workflow-inputs-list").querySelectorAll(".field-name-input");
    inputs[inputs.length - 1]?.focus();
  });

  for (const type of editorStepTypes) {
    $(`workflow-add-step-${type}`).addEventListener("click", () => {
      if (workflowEditorState) addStep(type, workflowEditorState.steps);
    });
  }

  $("workflow-view-yaml").addEventListener("click", openWorkflowYamlPreview);
  $("workflow-delete").addEventListener("click", askDeleteWorkflow);
  $("workflow-yaml-close").addEventListener("click", () => $("workflow-yaml-dialog").close());
  $("workflow-yaml-done").addEventListener("click", () => $("workflow-yaml-dialog").close());
  $("workflow-yaml-copy").addEventListener("click", copyYamlToClipboard);
  $("workflow-yaml-dialog").addEventListener("close", () => {
    if ($("workflow-drawer").open) {
      $("workflow-view-yaml").focus();
    }
  });

  for (const type of ["input", "change"]) $("workflow-drawer-form").addEventListener(type, syncUndo);
  for (const type of ["input", "change", "click", "keyup"]) $("workflow-drawer").addEventListener(type, syncPublish);
  guardDrawer($("workflow-drawer"), isWorkflowChanged, [$("workflow-drawer-close"), $("workflow-drawer-cancel")]);
  $("workflow-drawer-reload").addEventListener("click", reloadConflictedWorkflowConfig);
  $("workflow-drawer-form").addEventListener("submit", submitWorkflowDrawer);

  $("workflow-authority-cancel").addEventListener("click", () => $("workflow-authority-dialog").close());
  $("workflow-authority-confirm").addEventListener("click", confirmWorkflowAuthorityPublish);
  $("workflow-authority-dialog").addEventListener("close", () => {
    const opener = pendingWorkflowAuthority?.opener;
    pendingWorkflowAuthority = null;
    if (opener?.isConnected) {
      opener.focus();
    } else if ($("workflow-drawer").open) {
      $("workflow-drawer-publish").focus();
    }
  });

  $("workflow-drawer").addEventListener("close", () => {
    if ($("workflow-yaml-dialog").open) $("workflow-yaml-dialog").close();
    if ($("workflow-authority-dialog").open) $("workflow-authority-dialog").close();
    const state = workflowEditorState;
    workflowEditorState = null;
    const targetName = state?.savedWorkflowName || state?.originalName || "";
    let focusTarget = state?.triggerEl?.isConnected ? state.triggerEl : null;
    if (!focusTarget && targetName) {
      for (const btn of $("workflows-grid").querySelectorAll(".workflow-edit-button")) {
        if (btn.dataset.editWorkflow === targetName) {
          focusTarget = btn;
          break;
        }
      }
    }
    if (!focusTarget && !$("workflows-grid").hidden) {
      focusTarget = $("workflow-new-button");
    }
    focusTarget?.focus();
  });
}
