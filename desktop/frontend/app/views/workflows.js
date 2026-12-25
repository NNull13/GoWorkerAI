"use strict";

let workflowUidCounter = 1;
let choosingTemplate = false;

const editorStepTypes = ["agent", "check", "approval", "decision"];
// A workflow with more steps than these opens with its paths folded.
const longWorkflow = 8;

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

// roleOptionsList lists the roles of the team with their member count. A
// current role that nobody has stays in the list so the step can show it.
function roleOptionsList(config, currentRole) {
  const counts = teamRoleCounts(config);
  const out = [...counts.keys()].sort((a, b) => a.localeCompare(b)).map((role) => ({
    value: role,
    label: tn("workflows.step.role_option", { role, count: counts.get(role) }),
  }));
  if (currentRole && !counts.has(currentRole)) out.push({ value: currentRole, label: currentRole });
  return out;
}

function stepKindLabel(type) {
  if (type === "agent") return t("workflows.step.kind.agent");
  if (type === "check") return t("workflows.step.kind.check");
  if (type === "approval") return t("workflows.step.kind.approval");
  if (type === "decision") return t("workflows.step.kind.decision");
  return type || "step";
}

// memberSelectValue is the option of the step's selector that is selected;
// a step with neither role nor profile selects the placeholder (value "").
function memberSelectValue(step) {
  if (step.role) return `role:${step.role}`;
  if (step.profile) return `profile:${step.profile}`;
  return "";
}

// optionGroup builds one group of the step's selector. The value of an option
// starts with kind, because a role and a profile can share a name.
function optionGroup(kind, label, options) {
  const group = element("optgroup");
  group.label = label;
  for (const { value, label: text } of options) group.append(option(`${kind}:${value}`, text));
  return group;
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
  const field = element("label", "form-field");
  const select = element("select", "step-profile-select");
  const groups = [
    optionGroup("role", t("workflows.step.group_roles"), roleOptionsList(currentConfig, step.role)),
    optionGroup("profile", t("workflows.step.group_members"), profileOptionsList(currentConfig, step.profile)),
  ].filter((group) => group.children.length > 0);
  if (!memberSelectValue(step) || groups.length === 0) select.append(option("", t("workflows.step.member_choose")));
  select.append(...groups);
  select.value = memberSelectValue(step);

  field.append(element("span", "", t("workflows.step.member_label")), select);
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
    if (nobody) select.setAttribute("aria-invalid", "true");
    else select.removeAttribute("aria-invalid");
    crossHint.hidden = !step.crossProvider || Boolean(step.role);
    select.setAttribute("aria-describedby", crossHint.hidden ? help.id : `${help.id} ${crossHint.id}`);
  };
  update();
  select.addEventListener("change", () => {
    const [kind, ...name] = select.value.split(":");
    step.role = kind === "role" ? name.join(":") : "";
    step.profile = kind === "profile" ? name.join(":") : "";
    update();
    refreshDecisions();
  });
  field.append(crossHint, problem);
  return field;
}

function renderWorkflows() {
  const grid = $("workflows-grid");
  const addCard = $("workflow-add-card");
  const newBtn = $("workflow-new-button");
  const empty = $("workflows-empty");
  const noConfig = $("workflows-no-config");
  const count = $("workflows-count");
  if (!grid || !addCard) return;

  for (const card of grid.querySelectorAll(".workflow-card-item")) {
    card.remove();
  }

  if (!workflowsConfigLoaded) return;

  if (currentConfig === null) {
    count.textContent = tn("workflows.count", { count: 0 });
    noConfig.hidden = false;
    empty.hidden = true;
    grid.hidden = true;
    newBtn.hidden = true;
    return;
  }

  noConfig.hidden = true;
  newBtn.hidden = false;
  const workflowsMap = currentConfig.workflows && typeof currentConfig.workflows === "object"
    ? currentConfig.workflows
    : {};
  const names = Object.keys(workflowsMap).sort((a, b) => a.localeCompare(b));
  count.textContent = tn("workflows.count", { count: names.length });
  empty.hidden = names.length > 0;
  grid.hidden = false;

  const displayMap = profileDisplayMap(currentConfig);

  for (const name of names) {
    const wf = workflowsMap[name] ?? {};
    const steps = Array.isArray(wf.steps) ? wf.steps : [];
    const projects = Array.isArray(wf.projects) ? wf.projects : [];
    const inputsCount = wf.inputs && typeof wf.inputs === "object" ? Object.keys(wf.inputs).length : 0;

    const card = element("article", "workflow-card workflow-card-item");

    const top = element("div", "workflow-card-top");
    const titleWrap = element("div", "workflow-card-titles");
    titleWrap.append(element("h3", "workflow-card-name mono", name));
    const stepBadge = element("span", "badge tone-neutral", tn("workflows.steps_count", { count: GoWorkerLogic.manifestSteps(steps).length }));
    top.append(titleWrap, stepBadge);
    card.append(top);

    const metaRow = element("div", "workflow-card-meta");
    const projectChips = element("div", "workflow-project-chips");
    if (projects.length > 0) {
      for (const proj of projects) {
        projectChips.append(element("span", "workflow-project-chip mono", proj));
      }
    } else {
      projectChips.append(element("span", "empty", "—"));
    }
    const inputsNote = element(
      "span",
      "workflow-inputs-note",
      inputsCount > 0 ? tn("workflows.inputs_count", { count: inputsCount }) : t("workflows.no_inputs_badge"),
    );
    metaRow.append(projectChips, inputsNote);
    card.append(metaRow);
    card.append(workflowTriggersNode(name));

    if (steps.length > 0) card.append(flowMap(steps, { label: flowSentence(steps, displayMap), pathText: pathName }));

    const actions = element("div", "workflow-card-actions");
    const editBtn = element("button", "action-button workflow-edit-button", t("workflows.card.edit"));
    editBtn.type = "button";
    editBtn.dataset.editWorkflow = name;
    editBtn.setAttribute("aria-label", t("workflows.card.edit_workflow", { name }));
    editBtn.addEventListener("click", () => openWorkflowEditor(name, null, editBtn));
    actions.append(editBtn);
    card.append(actions);

    grid.insertBefore(card, addCard);
  }
}

// flowSentence says a flow in words, for a screen reader.
function flowSentence(steps, displayMap) {
  return steps.map((step) => {
    if (step.type === "decision") return t("flow.map.decision", { decision: decisionName(step.id), paths: joinNames([...(step.paths ?? []), { ...step.else, name: GoWorkerLogic.elsePath }].map(pathName)) });
    if (step.type !== "agent") return stepKindLabel(step.type);
    return [stepKindLabel("agent"), step.role || displayMap.get(step.profile)?.shortLabel || step.profile].filter(Boolean).join(" ");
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
  $("template-fix-issue")?.focus();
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
    advancedOpen: Boolean(
      (Array.isArray(step?.from) && step.from.length > 0)
      || outputFields.length > 0
      || (step?.max_fix_attempts !== undefined && step?.max_fix_attempts !== null)
      || step?.fresh_session === true
      || (step?.max_revisions !== undefined && step?.max_revisions !== null),
    ),
    ...(type === "decision" && decisionToEditor(step)),
  };
}

function buildInitialEditorState(workflowName, templateKind, triggerEl) {
  const isNew = !workflowName;
  const source = isNew
    ? GoWorkerLogic.workflowTemplate(templateKind || "fix-issue", currentConfig, t)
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
    projects: Array.isArray(source.projects) ? [...source.projects] : [],
    inputs: inputNames.map((inName) => schemaToEditorField(inName, inputsMap[inName], isNew)),
    open: "",
    steps: (Array.isArray(source.steps) ? source.steps : []).map(stepToEditorStep),
    triggerEl: triggerEl || null,
  };
  linkRules(state);
  const placed = GoWorkerLogic.placedSteps(state.steps);
  if (placed.length > longWorkflow) {
    for (const path of placed.flatMap(({ step }) => step.paths ?? [])) path.folded = path.steps.length > 0;
  }
  return state;
}

function clearWorkflowDrawerErrors() {
  $("workflow-drawer-conflict").hidden = true;
  const topErr = $("workflow-drawer-error");
  topErr.hidden = true;
  topErr.textContent = "";
  for (const id of ["error-workflow-name", "error-workflow-projects", "error-workflow-inputs", "error-workflow-steps"]) {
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

function createFieldTypeSelect(currentKind, onChange) {
  const select = element("select", "field-type-select");
  const kinds = [
    ["text", t("workflows.inputs.type_text")],
    ["choice", t("workflows.inputs.type_choice")],
    ["yes-no", t("workflows.inputs.type_yes_no")],
    ["number", t("workflows.inputs.type_number")],
    ["decimal", t("workflows.inputs.type_decimal")],
  ];
  for (const [val, text] of kinds) {
    select.append(option(val, text));
  }
  select.value = currentKind;
  select.addEventListener("change", () => onChange(select.value));
  return select;
}

function renderFieldDefinitionRow(fieldObj, onRemove, options) {
  const row = element("div", "builder-subcard input-row-card");
  row.dataset.fieldUid = fieldObj.uid;

  const mainGrid = element("div", "input-row-main");

  const nameLabel = element("label", "form-field");
  nameLabel.append(element("span", "", t("workflows.inputs.name")));
  const nameInput = element("input", "mono field-name-input");
  nameInput.type = "text";
  nameInput.maxLength = 64;
  nameInput.autocomplete = "off";
  nameInput.spellcheck = false;
  nameInput.placeholder = t("workflows.inputs.name_placeholder");
  nameInput.value = fieldObj.name;
  nameInput.addEventListener("input", () => {
    fieldObj.name = nameInput.value;
    row.dataset.fieldName = fieldObj.name.trim();
  });
  row.dataset.fieldName = fieldObj.name.trim();
  nameLabel.append(nameInput);
  if (options.nameHint) appendHint(nameLabel, options.nameHint);

  const typeLabel = element("label", "form-field");
  typeLabel.append(element("span", "", t("workflows.inputs.type")));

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

  const advDetails = element("details", "advanced input-advanced");
  advDetails.open = Boolean(fieldObj.advancedOpen);
  advDetails.addEventListener("toggle", () => {
    fieldObj.advancedOpen = advDetails.open;
  });
  advDetails.append(element("summary", "", t("workflows.inputs.advanced")));
  const maxWrap = element("label", "form-field input-max-wrap");
  maxWrap.append(element("span", "", t("workflows.inputs.max_bytes")));
  const maxInput = element("input", "field-max-bytes-input");
  maxInput.type = "number";
  maxInput.min = "1";
  maxInput.max = "65536";
  maxInput.step = "1";
  maxInput.inputMode = "numeric";
  maxInput.placeholder = options.defaultMaxPlaceholder || t("workflows.inputs.max_bytes_placeholder");
  maxInput.value = fieldObj.max_bytes;
  maxInput.addEventListener("input", () => {
    fieldObj.max_bytes = maxInput.value;
  });
  maxWrap.append(maxInput);
  appendHint(maxWrap, "workflows.inputs.max_bytes_hint");
  advDetails.append(maxWrap);

  function syncKindVisibility() {
    choicesWrap.hidden = fieldObj.kind !== "choice";
    const supportsMaxBytes = !fieldObj.integerEnum && (fieldObj.kind === "text" || fieldObj.kind === "choice");
    advDetails.hidden = !supportsMaxBytes;
  }

  const typeSelect = createFieldTypeSelect(fieldObj.kind, (nextKind) => {
    fieldObj.kind = nextKind;
    fieldObj.integerEnum = false;
    syncKindVisibility();
  });
  typeLabel.append(typeSelect);

  const reqLabel = element("label", "inline-check");
  const reqBox = element("input");
  reqBox.type = "checkbox";
  reqBox.checked = Boolean(fieldObj.required);
  reqBox.addEventListener("change", () => {
    fieldObj.required = reqBox.checked;
  });
  reqLabel.append(reqBox, element("span", "", t("workflows.inputs.required")));

  const removeBtn = element("button", "action-button input-remove-btn", t("workflows.inputs.remove"));
  removeBtn.type = "button";
  removeBtn.setAttribute(
    "aria-label",
    fieldObj.name ? t("workflows.inputs.remove_named", { name: fieldObj.name }) : t("workflows.inputs.remove"),
  );
  removeBtn.addEventListener("click", onRemove);

  const controlsRight = element("div", "input-row-controls");
  controlsRight.append(reqLabel, removeBtn);

  mainGrid.append(nameLabel, typeLabel, controlsRight);

  const rowErr = element("p", "field-error dynamic-field-error");
  rowErr.setAttribute("role", "alert");
  rowErr.hidden = true;

  syncKindVisibility();
  row.addEventListener("change", refreshDecisions);
  row.append(mainGrid, choicesWrap, advDetails, rowErr);
  return row;
}

function renderEditorInputs() {
  const list = $("workflow-inputs-list");
  const empty = $("workflow-inputs-empty");
  list.replaceChildren();
  if (!workflowEditorState) return;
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
      { defaultMaxPlaceholder: "4000", nameHint: "workflows.inputs.name_hint" },
    );
    list.append(row);
  });
}

// earlierSteps lists the steps that some task runs before this one, with the number that each card
// shows. sure says that every task does. A decision has no answer or evidence to hand over.
function earlierSteps(stepObj) {
  const placed = GoWorkerLogic.placedSteps(workflowEditorState.steps);
  const at = placed.findIndex(({ step }) => step === stepObj);
  return placed.slice(0, at).flatMap((place, index) => (
    !place.step.paths && GoWorkerLogic.canBefore(place, placed[at])
      ? [{ id: place.step.id, type: place.step.type, number: index + 1, sure: GoWorkerLogic.alwaysBefore(place, placed[at]) }]
      : []));
}

// cleanStepRefs drops what a step names when no task runs it before that step any more.
function cleanStepRefs(steps) {
  for (const { step } of GoWorkerLogic.placedSteps(steps)) {
    const earlier = new Set(earlierSteps(step).map(({ id }) => id));
    step.from = step.from.filter((ref) => earlier.has(ref));
    step.of = step.of.filter((ref) => earlier.has(ref));
  }
}

function renderStepRefsCheckboxes(candidates, selectedIds, onToggle, emptyKey) {
  const wrap = element("div", "step-refs-list");
  if (candidates.length === 0) {
    wrap.append(element("small", "chip-empty", t(emptyKey)));
    return wrap;
  }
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
    labelEl.append(
      box,
      element("span", "", `${item.number}. ${stepKindLabel(item.type)}`),
      element("code", "step-ref-id", item.id),
    );
    wrap.append(labelEl);
  }
  return wrap;
}

function renderOutputFieldsList(stepObj, container, emptyEl) {
  container.replaceChildren();
  emptyEl.hidden = stepObj.outputFields.length > 0;
  stepObj.outputFields.forEach((fieldObj, idx) => {
    const row = renderFieldDefinitionRow(
      fieldObj,
      () => {
        stepObj.outputFields.splice(idx, 1);
        renderOutputFieldsList(stepObj, container, emptyEl);
        refreshDecisions();
      },
      { defaultMaxPlaceholder: "2000" },
    );
    container.append(row);
  });
}

function renderEditorSteps() {
  const list = $("workflow-steps-list");
  list.replaceChildren();
  decisionRefreshers = [];
  if (!workflowEditorState) return;
  const { steps } = workflowEditorState;
  $("workflow-steps-empty").hidden = steps.length > 0;
  list.append(
    ...steps.map((step, index) => stepCard(step, steps, index, [])),
    reviewWarning((gap) => !gap.path && gap.steps === workflowEditorState.steps),
  );
  renderStart();
  renderEditorMap();
}

// renderStart says where the flow runs and what it asks for. Like a step, it opens to be edited.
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
  $("workflow-start-what").textContent = [
    asks.length ? t("flow.start.asks", { inputs: joinNames(asks) }) : t("flow.start.asks_nothing"),
    projects.length ? t("flow.start.in", { projects: joinNames(projects) }) : t("workflows.field.projects_required"),
  ].join(" · ");
}

// renderEditorMap draws the flow above its steps. A stop opens its step.
function renderEditorMap() {
  const { steps, open } = workflowEditorState;
  const displayMap = profileDisplayMap(currentConfig);
  const owner = new Map(GoWorkerLogic.placedSteps(steps).flatMap(({ step }) => (step.paths ?? []).map((path) => [path, step])));
  const scrolled = $("workflow-map").firstChild?.scrollLeft ?? 0;
  $("workflow-map").replaceChildren(flowMap(steps, {
    label: t("flow.map.label"),
    picked: open,
    named: "trunk",
    pathText: (path) => pathTitle(owner.get(path), path),
    name: (step) => step.type === "agent" ? [step.id, stepWho(step, displayMap)]
      : [step.paths ? step.name || stepKindLabel("decision") : stepKindLabel(step.type), ""],
    onPick: openStep,
  }));
  if (scrolled) $("workflow-map").firstChild.scrollLeft = scrolled;
}

function stepWho(step, displayMap) {
  return step.role || displayMap.get(step.profile)?.shortLabel || step.profile || t("workflows.step.member_choose");
}

// openStep opens one step, or the path of a decision, and closes the rest. The one that is open closes.
function openStep(uid) {
  for (const { step } of GoWorkerLogic.placedSteps(workflowEditorState.steps)) {
    const path = step.paths?.find((item) => item.uid === uid);
    if (path) path.folded = false;
  }
  workflowEditorState.open = workflowEditorState.open === uid ? "" : uid;
  renderEditorSteps();
  const card = document.querySelector(`#workflow-steps-section [data-uid="${uid}"]`);
  card?.querySelector(".step-open, .path-toggle")?.focus({ preventScroll: true });
  if (!workflowEditorState.open || !card) return;
  // The map stays on top, as high as its paths need.
  card.style.scrollMarginTop = `${$("workflow-map").offsetHeight + 8}px`;
  card.scrollIntoView({ block: "start", behavior: calmMotion() ? "auto" : "smooth" });
}

// isStepOpen says that a step, or something inside it, is the one being edited.
function isStepOpen(step) {
  const { open } = workflowEditorState;
  return step.uid === open || (step.paths ?? []).some((path) => path.uid === open || path.steps.some(isStepOpen));
}

// stepSentence says a closed step in three parts: its name, what it does, and who does it.
function stepSentence(step) {
  if (step.type === "agent") {
    return [GoWorkerLogic.inputLabel(step.id), GoWorkerLogic.firstLine(step.prompt.trim()) || t("flow.step.no_prompt"), stepWho(step, profileDisplayMap(currentConfig))];
  }
  if (step.type === "check") return [stepKindLabel("check"), t("workflows.step.check_note")];
  if (step.type === "approval") {
    return [stepKindLabel("approval"), step.of.length ? t("flow.step.reviews", { steps: joinNames(step.of) }) : t("workflows.step.of_required")];
  }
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
  const stepNum = allStepIds().indexOf(stepObj.id) + 1;
  const opened = isStepOpen(stepObj);
  const card = element("article", `step-builder-card step-kind-${stepObj.type}${opened ? " is-open" : ""}${stepObj.uid === workflowEditorState.open ? " is-picked" : ""}`);
  card.dataset.uid = stepObj.uid;

  const header = element("div", "step-card-header");
  const identity = element("div", "step-card-identity");
  identity.append(stepToggle(stepObj, opened));

  const moveButton = (className, text, name, delta) => {
    const button = flowButton(`action-button step-move-btn ${className}`, text, () => {
      list.splice(index + delta, 0, ...list.splice(index, 1));
      cleanStepRefs(workflowEditorState.steps);
      renderEditorSteps();
      focusFlow(stepObj.uid, `.${className}:not(:disabled)`, ".step-move-btn:not(:disabled)", ".step-remove-btn");
    });
    button.disabled = !list[index + delta];
    button.setAttribute("aria-label", t(name, { n: stepNum }));
    return button;
  };
  const removeBtn = flowButton("action-button step-remove-btn", t("workflows.step.remove"), () => {
    if (stepObj.paths) deleteDecision(stepObj, removeBtn);
    else removeStep(list, index, []);
  });
  removeBtn.setAttribute("aria-label", t("workflows.step.remove_aria", { n: stepNum }));
  const menu = stepMenu(stepObj);
  menu.classList.add("step-menu");

  const controls = element("div", "step-card-controls");
  controls.append(
    moveButton("step-move-up", "↑", "workflows.step.move_up", -1),
    moveButton("step-move-down", "↓", "workflows.step.move_down", 1),
    menu, removeBtn,
  );
  header.append(identity, controls);

  const body = element("div", "step-card-body");
  if (stepObj.type === "agent") body.append(...agentStepFields(stepObj));
  else if (stepObj.type === "check") body.append(element("p", "step-check-note", t("workflows.step.check_note")));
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

// removeStep puts the kept steps in the place of the one that goes away.
function removeStep(list, index, kept) {
  list.splice(index, 1, ...kept);
  cleanStepRefs(workflowEditorState.steps);
  renderEditorSteps();
  const next = list[Math.min(index, list.length - 1)];
  if (next) focusFlow(next.uid, ".step-remove-btn");
  else ($("workflow-steps-list").querySelector(".step-remove-btn") ?? $("workflow-add-step-agent")).focus();
}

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
  const promptErr = element("p", "field-error dynamic-field-error step-error-prompt");
  promptErr.setAttribute("role", "alert");
  promptErr.hidden = true;
  promptField.append(promptArea);
  appendHint(promptField, "workflows.step.prompt_hint");
  promptField.append(promptErr);

  const adv = element("details", "advanced drawer-advanced step-advanced");
  adv.open = Boolean(stepObj.advancedOpen);
  adv.addEventListener("toggle", () => {
    stepObj.advancedOpen = adv.open;
  });
  adv.append(element("summary", "", t("workflows.step.advanced")));
  const advFields = element("div", "advanced-fields");

  const earlier = earlierSteps(stepObj);
  const fromGroup = element("div", "form-field step-from-group");
  fromGroup.append(element("span", "", t("workflows.step.from_label")));
  const fromChecks = renderStepRefsCheckboxes(
    earlier,
    stepObj.from,
    (refId, checked) => {
      const set = new Set(stepObj.from);
      if (checked) set.add(refId);
      else set.delete(refId);
      stepObj.from = earlier.map((e) => e.id).filter((id) => set.has(id));
    },
    "workflows.step.no_earlier",
  );
  const fromErr = element("p", "field-error dynamic-field-error step-error-from");
  fromErr.setAttribute("role", "alert");
  fromErr.hidden = true;
  fromGroup.append(fromChecks);
  appendHint(fromGroup, "workflows.step.from_hint");
  fromGroup.append(fromErr);

  const outputGroup = element("div", "form-field step-output-group");
  const outputHeader = element("div", "subsection-bar");
  const outputCopy = element("div");
  outputCopy.append(
    element("span", "subsection-title", t("workflows.step.output_label")),
    element("small", "subsection-hint", t("workflows.step.output_hint")),
  );
  const addOutBtn = element("button", "action-button step-add-output-btn", t("workflows.step.output_add"));
  addOutBtn.type = "button";
  const outEmpty = element("p", "chip-empty", t("workflows.step.output_empty"));
  const outList = element("div", "output-fields-list");
  addOutBtn.addEventListener("click", () => {
    stepObj.outputFields.push(newEditorField());
    renderOutputFieldsList(stepObj, outList, outEmpty);
    const inputsInOut = outList.querySelectorAll(".field-name-input");
    inputsInOut[inputsInOut.length - 1]?.focus();
  });
  renderOutputFieldsList(stepObj, outList, outEmpty);
  const outputErr = element("p", "field-error dynamic-field-error step-error-output");
  outputErr.setAttribute("role", "alert");
  outputErr.hidden = true;
  outputHeader.append(outputCopy, addOutBtn);
  outputGroup.append(outputHeader, outEmpty, outList, outputErr);

  const fixField = element("label", "form-field");
  fixField.append(element("span", "", t("workflows.step.fix_attempts_label")));
  const fixInput = element("input", "step-fix-attempts-input");
  fixInput.type = "number";
  fixInput.min = "1";
  fixInput.max = "5";
  fixInput.step = "1";
  fixInput.inputMode = "numeric";
  fixInput.placeholder = t("workflows.step.fix_attempts_placeholder");
  fixInput.value = stepObj.max_fix_attempts;
  fixInput.addEventListener("input", () => {
    stepObj.max_fix_attempts = fixInput.value;
  });
  const fixErr = element("p", "field-error dynamic-field-error step-error-max_fix_attempts");
  fixErr.setAttribute("role", "alert");
  fixErr.hidden = true;
  fixField.append(fixInput);
  appendHint(fixField, "workflows.step.fix_attempts_hint");
  fixField.append(fixErr);

  const freshRow = element("label", "toggle-row");
  const freshCopy = element("span", "toggle-copy");
  freshCopy.append(
    element("span", "toggle-title", t("workflows.step.fresh_session_label")),
    element("small", "toggle-desc", t("workflows.step.fresh_session_hint")),
  );
  const freshInput = element("input", "toggle-input step-fresh-session-input");
  freshInput.type = "checkbox";
  freshInput.checked = Boolean(stepObj.fresh_session);
  freshInput.addEventListener("change", () => {
    stepObj.fresh_session = freshInput.checked;
  });
  freshRow.append(freshCopy, freshInput);
  const freshErr = element("p", "field-error dynamic-field-error step-error-fresh_session");
  freshErr.setAttribute("role", "alert");
  freshErr.hidden = true;

  advFields.append(fromGroup, outputGroup, fixField, freshRow, freshErr);
  adv.append(advFields);
  return [buildMemberField(stepObj), promptField, adv];
}

function approvalStepFields(stepObj) {
  const reviewCandidates = earlierSteps(stepObj).filter(
    (e) => e.type === "agent" || e.type === "check" || stepObj.of.includes(e.id),
  );
  const ofGroup = element("div", "form-field step-of-group");
  ofGroup.append(element("span", "", t("workflows.step.of_label")));
  const ofChecks = renderStepRefsCheckboxes(
    reviewCandidates,
    stepObj.of,
    (refId, checked) => {
      const set = new Set(stepObj.of);
      if (checked) set.add(refId);
      else set.delete(refId);
      stepObj.of = reviewCandidates.map((e) => e.id).filter((id) => set.has(id));
    },
    "workflows.step.of_empty",
  );
  const ofErr = element("p", "field-error dynamic-field-error step-error-of");
  ofErr.setAttribute("role", "alert");
  ofErr.hidden = true;
  ofGroup.append(ofChecks);
  appendHint(ofGroup, "workflows.step.of_hint");
  ofGroup.append(ofErr);

  const adv = element("details", "advanced drawer-advanced step-advanced");
  adv.open = Boolean(stepObj.advancedOpen);
  adv.addEventListener("toggle", () => {
    stepObj.advancedOpen = adv.open;
  });
  adv.append(element("summary", "", t("workflows.step.advanced")));
  const advFields = element("div", "advanced-fields");
  const revField = element("label", "form-field");
  revField.append(element("span", "", t("workflows.step.max_revisions_label")));
  const revInput = element("input", "step-max-revisions-input");
  revInput.type = "number";
  revInput.min = "1";
  revInput.max = "5";
  revInput.step = "1";
  revInput.inputMode = "numeric";
  revInput.placeholder = t("workflows.step.max_revisions_placeholder");
  revInput.value = stepObj.max_revisions;
  revInput.addEventListener("input", () => {
    stepObj.max_revisions = revInput.value;
  });
  const revErr = element("p", "field-error dynamic-field-error step-error-max_revisions");
  revErr.setAttribute("role", "alert");
  revErr.hidden = true;
  revField.append(revInput);
  appendHint(revField, "workflows.step.max_revisions_hint");
  revField.append(revErr);
  advFields.append(revField);
  adv.append(advFields);

  return [ofGroup, adv];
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

  $("workflow-name-wrap").hidden = !isNew;
  $("workflow-name").disabled = !isNew;
  $("workflow-name").value = workflowEditorState.name;

  renderEditorProjects();
  renderEditorInputs();
  renderEditorSteps();
}

// draftText is what the editor would publish. When it differs from the first one, there is work to lose.
function draftText() {
  return JSON.stringify(editorStateToEditPayload(workflowEditorState, true));
}

// isWorkflowChanged says that the editor has work that nobody published.
function isWorkflowChanged() {
  return Boolean(workflowEditorState) && draftText() !== workflowEditorState.saved;
}

function openWorkflowEditor(workflowName, templateKind, triggerEl) {
  if (!currentConfig) return;
  setWorkflowsFeedback("");
  clearWorkflowDrawerErrors();
  pendingWorkflowAuthority = null;
  workflowEditorState = buildInitialEditorState(workflowName, templateKind, triggerEl);
  renderWorkflowDrawerFromState();
  const drawer = $("workflow-drawer");
  if (!drawer.open) drawer.showModal();
  workflowEditorState.saved = draftText();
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
    choices: "", max_bytes: "", advancedOpen: false,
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
    advancedOpen: false,
  };
}

// addStep ends a list with a new step: that of the workflow, or that of a path.
function addStep(type, list) {
  const step = newEditorStep(type, type === "agent" ? profileOptionsList(currentConfig, "")[0]?.value : "");
  step.id = GoWorkerLogic.nextStepId(type, allStepIds());
  if (type === "decision") Object.assign(step, { name: "", paths: newDecisionPaths(), unknown: "", trying: newTry() });
  list.push(step);
  workflowEditorState.open = step.uid;
  if (type === "approval") step.of = earlierSteps(step).filter((earlier) => earlier.type === "agent").map(({ id }) => id);
  renderEditorSteps();
  focusFlow(step.uid, ".step-profile-select", ".step-of-group input", ".decision-name", ".step-remove-btn");
}

function editorStateToEditPayload(state, forPreview = false) {
  const name = state.isNew
    ? (state.name.trim() || (forPreview ? "new-workflow" : ""))
    : state.originalName;

  const inputs = [];
  for (const item of state.inputs) {
    const fieldName = item.name.trim();
    if (!fieldName && forPreview) continue;
    inputs.push({
      originalName: item.originalName || undefined,
      name: fieldName,
      kind: item.kind,
      integerEnum: item.integerEnum,
      required: Boolean(item.required),
      choices: item.choices,
      max_bytes: item.max_bytes.trim(),
    });
  }

  const stepPayload = (s) => {
    if (s.type === "decision") return decisionPayload(s, stepPayload);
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
      };
    }
    const validOutputFields = [];
    for (const outItem of s.outputFields) {
      const outName = outItem.name.trim();
      if (!outName && forPreview) continue;
      validOutputFields.push({
        originalName: outItem.originalName || undefined,
        name: outName,
        kind: outItem.kind,
        integerEnum: outItem.integerEnum,
        required: Boolean(outItem.required),
        choices: outItem.choices,
        max_bytes: outItem.max_bytes.trim(),
      });
    }
    return {
      id: s.id,
      originalId: s.originalId,
      type: "agent",
      profile: s.profile,
      role: s.role,
      prompt: s.prompt,
      from: [...s.from],
      output: validOutputFields.length > 0
        ? { fields: validOutputFields, max_bytes: s.outputMaxBytes.trim() }
        : null,
      max_fix_attempts: s.max_fix_attempts.trim(),
      fresh_session: Boolean(s.fresh_session),
    };
  };

  return {
    isNew: forPreview ? undefined : state.isNew,
    originalName: !forPreview && !state.isNew ? state.originalName : undefined,
    name,
    projects: [...state.projects],
    inputs,
    steps: state.steps.map(stepPayload),
  };
}

function openWorkflowYamlPreview() {
  if (!workflowEditorState) return;
  const base = currentConfig ? currentConfig : { apiVersion: "goworker/v1", workflows: {} };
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
  $("workflow-yaml-code").textContent = GoWorkerLogic.toYAML({ [payload.name]: wfObj });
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
    const adv = rowEl.querySelector("details.input-advanced");
    if (adv && !adv.hidden) adv.open = true;
  }
  const errEl = rowEl.querySelector(".dynamic-field-error");
  if (errEl) {
    errEl.hidden = false;
    errEl.textContent = message;
  }
  const selector = field === "max_bytes"
    ? ".field-max-bytes-input"
    : field === "enum"
      ? ".field-choices-input"
      : field === "type"
        ? ".field-type-select"
        : ".field-name-input";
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
  if (step.paths) {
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
    profile: ".step-profile-select",
    prompt: ".step-prompt-textarea",
    of: ".step-of-group input",
    from: ".step-from-group input",
    output: ".step-output-group .field-name-input, .step-add-output-btn",
    max_fix_attempts: ".step-fix-attempts-input",
    fresh_session: ".step-fresh-session-input",
    max_revisions: ".step-max-revisions-input",
    card: ".step-profile-select, .step-of-group input, .step-remove-btn",
  };
  const ctrl = card.querySelector(controlMap[field] || controlMap.card);
  if (ctrl) {
    if (["INPUT", "SELECT", "TEXTAREA"].includes(ctrl.tagName)) {
      ctrl.setAttribute("aria-invalid", "true");
    }
    ctrl.focus();
  }
  return true;
}

function showOutputRowError({ step, branches }, index, field, message) {
  unfoldPaths(branches, step.uid);
  step.advancedOpen = true;
  const card = $("workflow-steps-list").querySelector(`[data-uid="${step.uid}"]`);
  const adv = card?.querySelector("details.step-advanced");
  if (adv) adv.open = true;
  showInputRowError(card?.querySelectorAll(".output-fields-list .input-row-card")[index], field, message);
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
  if (workflowEditorState.isNew) {
    const name = workflowEditorState.name.trim();
    if (!name) {
      showTopSectionError("error-workflow-name", t("workflows.field.name_required"), $("workflow-name"));
      return false;
    }
    if (!GoWorkerLogic.isValidManifestId(name)) {
      showTopSectionError("error-workflow-name", t("workflows.field.name_invalid"), $("workflow-name"));
      return false;
    }
  }

  if (workflowEditorState.projects.length === 0) {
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
      const seenOut = new Set();
      for (let j = 0; j < step.outputFields.length; j++) {
        const outItem = step.outputFields[j];
        const outName = outItem.name.trim();
        if (!outName) {
          showOutputRowError(place, j, "name", t("workflows.step.output_name_required"));
          return false;
        }
        if (!GoWorkerLogic.isValidManifestId(outName)) {
          showOutputRowError(place, j, "name", t("workflows.field.name_invalid"));
          return false;
        }
        if (seenOut.has(outName)) {
          showOutputRowError(place, j, "name", t("workflows.step.output_duplicate", { name: outName }));
          return false;
        }
        seenOut.add(outName);
        if (outItem.kind === "choice") {
          const choices = outItem.choices.split(",").map((c) => c.trim()).filter(Boolean);
          if (choices.length === 0) {
            showOutputRowError(place, j, "enum", t("workflows.inputs.choices_required"));
            return false;
          }
        }
      }
    } else if (step.type === "approval") {
      if (step.of.length === 0) {
        showStepCardError(place, "of", t("workflows.step.of_required"));
        return false;
      }
      if (!earlierSteps(step).some(({ id, sure }) => sure && step.of.includes(id))) {
        showStepCardError(place, "of", t("workflows.step.of_sure"));
        return false;
      }
    } else if (step.type === "decision" && !validateDecision(place)) {
      return false;
    }
  }
  return validateReviews();
}

// validateReviews refuses changes that reach the end without a review when a decision chooses the way.
function validateReviews() {
  const [gap] = reviewGaps();
  if (!gap) return true;
  const { steps } = workflowEditorState;
  unfoldPaths(GoWorkerLogic.placedSteps(steps).flatMap(({ step }) => (step.paths ?? []).map((path) => ({ step, path }))), gap.path?.uid);
  $("workflow-steps-list").querySelector(".review-warning:not([hidden]) .review-fix").focus();
  return false;
}

function pathAt(decision, index) {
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
    const detail = error.payload?.message || t("errors.CONFIG_INVALID");
    const mapped = GoWorkerLogic.workflowFieldForPath(path, workflowName);
    if (mapped) {
      if (mapped.section === "name" && !$("workflow-name-wrap").hidden) {
        showTopSectionError("error-workflow-name", detail, $("workflow-name"));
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

// adoptConfig takes the configuration that was just published and draws the cards again.
async function adoptConfig(response, fallbackConfig) {
  currentConfigRevision = response?.revision ?? currentConfigRevision;
  currentConfig = response?.config !== undefined ? response.config : fallbackConfig;
  workflowsConfigLoaded = true;
  homeConfigChecked = true;
  await loadWorkflows();
}

// publishConfig publishes a configuration. A change of permissions first asks the person.
async function publishConfig(config, { opener, onPublished, onError }) {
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
  if (workflowEditorState) {
    workflowEditorState.savedWorkflowName = workflowName;
  }
  await adoptConfig(response, fallbackConfig);
  try {
    renderSnapshot(await loadSnapshot());
  } catch {
    // Feed loop will refresh snapshot if busy.
  }
  $("workflow-drawer").close();
  setWorkflowsFeedback(
    isNew ? t("workflows.saved_new", { name: workflowName }) : t("workflows.saved_edit", { name: workflowName }),
    "green",
  );
}

async function submitWorkflowDrawer(event) {
  event.preventDefault();
  if (!currentConfig || !workflowEditorState) return;
  clearWorkflowDrawerErrors();
  pendingWorkflowAuthority = null;

  workflowEditorState.name = workflowEditorState.isNew
    ? $("workflow-name").value.trim()
    : workflowEditorState.originalName;

  if (!validateWorkflowFormBeforePublish()) return;

  const isNew = workflowEditorState.isNew;
  const workflowName = workflowEditorState.name;
  let nextConfig;
  try {
    nextConfig = GoWorkerLogic.applyWorkflowEdit(
      currentConfig,
      editorStateToEditPayload(workflowEditorState, false),
    );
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
  publishBtn.disabled = true;
  publishBtn.textContent = t("workflows.drawer.publishing");
  await publishConfig(nextConfig, {
    opener: publishBtn,
    onPublished: (response) => finishWorkflowSave(response, nextConfig, workflowName, isNew),
    onError: (error) => handleWorkflowSaveError(error, workflowName),
  });
  publishBtn.disabled = false;
  publishBtn.textContent = t("workflows.drawer.publish");
}

function openWorkflowAuthorityModal(pending) {
  pendingWorkflowAuthority = pending;
  renderAuthorityChanges($("workflow-authority-changes"), pending.changes, pending.stops);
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
    const response = await request("./config", post(JSON.stringify({
      expected: pending.expected,
      config: pending.config,
      confirm: true,
    })));
    pendingWorkflowAuthority = null;
    $("workflow-authority-dialog").close();
    await pending.onConfirmed(response);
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
        renderWorkflowDrawerFromState();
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
    publishBtn.textContent = publishBtn.disabled
      ? t("workflows.drawer.publishing")
      : t("workflows.drawer.publish");
  }
}

function initWorkflowsView() {
  $("workflow-start-icon").append(icon("start"));
  $("workflow-new-button").addEventListener("click", () => openTemplatePicker($("workflow-new-button")));
  $("workflow-add-card").addEventListener("click", () => openTemplatePicker($("workflow-add-card")));
  $("workflows-go-home").addEventListener("click", () => {
    setTab("cockpit");
    $("onboarding-project-root")?.focus();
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
    if (workflowEditorState && workflowEditorState.isNew) {
      workflowEditorState.name = $("workflow-name").value;
    }
  });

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
  $("workflow-yaml-close").addEventListener("click", () => $("workflow-yaml-dialog").close());
  $("workflow-yaml-done").addEventListener("click", () => $("workflow-yaml-dialog").close());
  $("workflow-yaml-copy").addEventListener("click", copyYamlToClipboard);
  $("workflow-yaml-dialog").addEventListener("close", () => {
    if ($("workflow-drawer").open) {
      $("workflow-view-yaml").focus();
    }
  });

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
    let focusTarget = null;
    if (targetName) {
      for (const btn of $("workflows-grid").querySelectorAll(".workflow-edit-button")) {
        if (btn.dataset.editWorkflow === targetName) {
          focusTarget = btn;
          break;
        }
      }
    }
    if (!focusTarget && state?.triggerEl?.isConnected) {
      focusTarget = state.triggerEl;
    }
    if (!focusTarget && !$("workflows-grid").hidden) {
      focusTarget = $("workflow-new-button");
    }
    focusTarget?.focus();
  });
}
