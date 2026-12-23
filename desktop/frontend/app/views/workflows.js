"use strict";

let workflowUidCounter = 1;
let choosingTemplate = false;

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
  return type || "step";
}

function stepKindGlyph(type) {
  if (type === "agent") return "◈";
  if (type === "check") return "✓";
  if (type === "approval") return "◎";
  return "•";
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
  });
  field.append(crossHint, problem);
  return field;
}

function buildMiniStepPill(step, displayMap) {
  const type = ["agent", "check", "approval"].includes(step?.type) ? step.type : "agent";
  const pill = element("span", `mini-step mini-step-${type}`);
  const glyph = element("span", "mini-step-glyph", stepKindGlyph(type));
  glyph.setAttribute("aria-hidden", "true");
  let text = stepKindLabel(type);
  if (type === "agent" && (step?.profile || step?.role)) {
    const shortName = step.profile ? (displayMap.get(step.profile)?.shortLabel ?? step.profile) : step.role;
    text = `${text} · ${shortName}`;
  }
  pill.append(glyph, element("span", "mini-step-text", text));
  return pill;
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
    const stepBadge = element("span", "badge tone-neutral", tn("workflows.steps_count", { count: steps.length }));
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

    if (steps.length > 0) {
      const flow = element("ol", "workflow-mini-steps");
      steps.forEach((step, idx) => {
        const li = element("li", "workflow-mini-item");
        li.append(buildMiniStepPill(step, displayMap));
        if (idx < steps.length - 1) {
          const arrow = element("span", "mini-step-arrow", "→");
          arrow.setAttribute("aria-hidden", "true");
          li.append(arrow);
        }
        flow.append(li);
      });
      card.append(flow);
    }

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

function openTemplatePicker(triggerEl) {
  if (!currentConfig) return;
  setWorkflowsFeedback("");
  workflowTemplateTrigger = triggerEl || null;
  choosingTemplate = false;
  const dialog = $("workflow-template-dialog");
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
  const type = ["agent", "check", "approval"].includes(step?.type) ? step.type : "agent";
  const outputFields = Array.isArray(step?.output?.fields)
    ? step.output.fields.map((f) => schemaToEditorField(f.name || "", f, false))
    : [];
  return {
    uid: nextEditorUid(),
    id: step?.id || "",
    type,
    profile: step?.profile || "",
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
  };
}

function buildInitialEditorState(workflowName, templateKind, triggerEl) {
  const isNew = !workflowName;
  const source = isNew
    ? GoWorkerLogic.workflowTemplate(templateKind || "fix-issue", currentConfig)
    : (currentConfig?.workflows?.[workflowName] ?? {});

  const inputsMap = source.inputs && typeof source.inputs === "object" ? source.inputs : {};
  const inputNames = isNew
    ? Object.keys(inputsMap)
    : Object.keys(inputsMap).sort((a, b) => a.localeCompare(b));

  return {
    isNew,
    originalName: isNew ? "" : workflowName,
    savedWorkflowName: "",
    name: isNew ? (source.name ?? "") : workflowName,
    projects: Array.isArray(source.projects) ? [...source.projects] : [],
    inputs: inputNames.map((inName) => schemaToEditorField(inName, inputsMap[inName], isNew)),
    steps: (Array.isArray(source.steps) ? source.steps : []).map(stepToEditorStep),
    triggerEl: triggerEl || null,
  };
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

function pruneForwardStepRefs(steps) {
  const seenIds = new Set();
  for (const step of steps) {
    if (Array.isArray(step.from)) {
      step.from = step.from.filter((ref) => seenIds.has(ref));
    }
    if (Array.isArray(step.of)) {
      step.of = step.of.filter((ref) => seenIds.has(ref));
    }
    if (step.id) seenIds.add(step.id);
  }
}

function renderStepRefsCheckboxes(earlierSteps, selectedIds, onToggle, emptyKey) {
  const wrap = element("div", "step-refs-list");
  if (earlierSteps.length === 0) {
    wrap.append(element("small", "chip-empty", t(emptyKey)));
    return wrap;
  }
  const selected = new Set(selectedIds);
  for (const item of earlierSteps) {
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
      },
      { defaultMaxPlaceholder: "2000" },
    );
    container.append(row);
  });
}

function renderEditorSteps() {
  const list = $("workflow-steps-list");
  const empty = $("workflow-steps-empty");
  list.replaceChildren();
  if (!workflowEditorState) return;

  const steps = workflowEditorState.steps;
  empty.hidden = steps.length > 0;

  steps.forEach((stepObj, index) => {
    const stepNum = index + 1;
    const card = element("article", `step-builder-card step-kind-${stepObj.type}`);
    card.dataset.stepIndex = String(index);

    const header = element("div", "step-card-header");
    const identity = element("div", "step-card-identity");
    const indexBadge = element("span", "step-number-badge numeric", String(stepNum));
    const kindPill = element("span", `mini-step mini-step-${stepObj.type}`);
    const glyph = element("span", "mini-step-glyph", stepKindGlyph(stepObj.type));
    glyph.setAttribute("aria-hidden", "true");
    kindPill.append(glyph, element("span", "", stepKindLabel(stepObj.type)));
    const idChip = element("code", "step-id-chip", stepObj.id);
    identity.append(indexBadge, kindPill, idChip);

    const controls = element("div", "step-card-controls");
    const upBtn = element("button", "action-button step-move-btn step-move-up", "↑");
    upBtn.type = "button";
    upBtn.disabled = index === 0;
    upBtn.setAttribute("aria-label", t("workflows.step.move_up", { n: stepNum }));
    upBtn.addEventListener("click", () => {
      workflowEditorState.steps = GoWorkerLogic.moveStep(workflowEditorState.steps, index, -1);
      pruneForwardStepRefs(workflowEditorState.steps);
      renderEditorSteps();
      const targetCard = list.querySelectorAll(".step-builder-card")[index - 1];
      const nextFocus = targetCard?.querySelector(".step-move-up:not(:disabled)")
        || targetCard?.querySelector(".step-move-down:not(:disabled)")
        || targetCard?.querySelector(".step-remove-btn");
      nextFocus?.focus();
    });

    const downBtn = element("button", "action-button step-move-btn step-move-down", "↓");
    downBtn.type = "button";
    downBtn.disabled = index === steps.length - 1;
    downBtn.setAttribute("aria-label", t("workflows.step.move_down", { n: stepNum }));
    downBtn.addEventListener("click", () => {
      workflowEditorState.steps = GoWorkerLogic.moveStep(workflowEditorState.steps, index, 1);
      pruneForwardStepRefs(workflowEditorState.steps);
      renderEditorSteps();
      const targetCard = list.querySelectorAll(".step-builder-card")[index + 1];
      const nextFocus = targetCard?.querySelector(".step-move-down:not(:disabled)")
        || targetCard?.querySelector(".step-move-up:not(:disabled)")
        || targetCard?.querySelector(".step-remove-btn");
      nextFocus?.focus();
    });

    const removeBtn = element("button", "action-button step-remove-btn", t("workflows.step.remove"));
    removeBtn.type = "button";
    removeBtn.setAttribute("aria-label", t("workflows.step.remove_aria", { n: stepNum }));
    removeBtn.addEventListener("click", () => {
      workflowEditorState.steps.splice(index, 1);
      pruneForwardStepRefs(workflowEditorState.steps);
      renderEditorSteps();
      const cards = list.querySelectorAll(".step-builder-card");
      if (cards.length > 0) {
        const target = cards[Math.min(index, cards.length - 1)];
        target.querySelector(".step-remove-btn")?.focus();
      } else {
        $("workflow-add-step-agent").focus();
      }
    });

    controls.append(upBtn, downBtn, removeBtn);
    header.append(identity, controls);
    card.append(header);

    const body = element("div", "step-card-body");
    const earlierAll = steps.slice(0, index).map((s, idx) => ({ id: s.id, type: s.type, number: idx + 1 }));

    if (stepObj.type === "agent") {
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

      const fromGroup = element("div", "form-field step-from-group");
      fromGroup.append(element("span", "", t("workflows.step.from_label")));
      const fromChecks = renderStepRefsCheckboxes(
        earlierAll,
        stepObj.from,
        (refId, checked) => {
          const set = new Set(stepObj.from);
          if (checked) set.add(refId);
          else set.delete(refId);
          stepObj.from = earlierAll.map((e) => e.id).filter((id) => set.has(id));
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
        stepObj.outputFields.push({
          uid: nextEditorUid(),
          originalName: "",
          name: "",
          kind: "text",
          integerEnum: false,
          required: true,
          choices: "",
          max_bytes: "",
          advancedOpen: false,
        });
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
      body.append(buildMemberField(stepObj), promptField, adv);
    } else if (stepObj.type === "check") {
      body.append(element("p", "step-check-note", t("workflows.step.check_note")));
    } else if (stepObj.type === "approval") {
      const reviewCandidates = earlierAll.filter(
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

      body.append(ofGroup, adv);
    }

    const cardErr = element("p", "field-error dynamic-field-error step-error-card");
    cardErr.setAttribute("role", "alert");
    cardErr.hidden = true;
    body.append(cardErr);

    card.append(body);
    list.append(card);
  });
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

function openWorkflowEditor(workflowName, templateKind, triggerEl) {
  if (!currentConfig) return;
  setWorkflowsFeedback("");
  clearWorkflowDrawerErrors();
  pendingWorkflowAuthority = null;
  workflowEditorState = buildInitialEditorState(workflowName, templateKind, triggerEl);
  renderWorkflowDrawerFromState();
  const drawer = $("workflow-drawer");
  if (!drawer.open) drawer.showModal();
  if (workflowEditorState.isNew) {
    $("workflow-name").focus();
  } else {
    const firstCtrl = drawer.querySelector("#workflow-projects-list input, .step-profile-select, .step-prompt-textarea, #workflow-drawer-publish");
    firstCtrl?.focus();
  }
}

function appendNewStep(type) {
  if (!workflowEditorState) return;
  const existing = workflowEditorState.steps;
  const id = GoWorkerLogic.nextStepId(type, existing);
  const candidates = profileOptionsList(currentConfig, "");
  const defaultProfile = candidates[0]?.value ?? "";
  const defaultReviewOf = type === "approval"
    ? existing.filter((s) => s.type === "agent").map((s) => s.id)
    : [];

  existing.push({
    uid: nextEditorUid(),
    id,
    type,
    profile: type === "agent" ? defaultProfile : "",
    role: "",
    crossProvider: false,
    prompt: "",
    from: [],
    of: defaultReviewOf,
    outputFields: [],
    outputMaxBytes: "",
    max_fix_attempts: "",
    max_revisions: "",
    fresh_session: false,
    advancedOpen: false,
  });
  renderEditorSteps();

  const cards = $("workflow-steps-list").querySelectorAll(".step-builder-card");
  const added = cards[cards.length - 1];
  if (!added) return;
  const focusTarget = added.querySelector(".step-profile-select, .step-of-group input, .step-remove-btn");
  focusTarget?.focus();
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

  const steps = state.steps.map((s) => {
    if (s.type === "check") {
      return { id: s.id, type: "check" };
    }
    if (s.type === "approval") {
      return {
        id: s.id,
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
  });

  return {
    isNew: forPreview ? undefined : state.isNew,
    originalName: !forPreview && !state.isNew ? state.originalName : undefined,
    name,
    projects: [...state.projects],
    inputs,
    steps,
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

function showTopSectionError(errId, message, focusEl) {
  const el = $(errId);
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

function showStepCardError(stepIndex, field, message, openAdvanced = false) {
  const cards = $("workflow-steps-list").querySelectorAll(".step-builder-card");
  const card = cards[stepIndex];
  if (!card) return false;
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

  for (let i = 0; i < workflowEditorState.steps.length; i++) {
    const step = workflowEditorState.steps[i];
    if (step.type === "agent") {
      if (!step.profile && !step.role) {
        showStepCardError(i, "profile", t("workflows.step.member_required"));
        return false;
      }
      if (step.role && !teamRoleCounts(currentConfig).has(step.role)) {
        showStepCardError(i, "profile", t("workflows.step.role_nobody", { role: step.role }));
        return false;
      }
      const seenOut = new Set();
      const stepCard = $("workflow-steps-list").querySelectorAll(".step-builder-card")[i];
      const outRows = stepCard ? stepCard.querySelectorAll(".output-fields-list .input-row-card") : [];
      for (let j = 0; j < step.outputFields.length; j++) {
        const outItem = step.outputFields[j];
        const outRow = outRows[j];
        const outName = outItem.name.trim();
        if (!outName) {
          step.advancedOpen = true;
          const adv = stepCard?.querySelector("details.step-advanced");
          if (adv) adv.open = true;
          showInputRowError(outRow, "name", t("workflows.step.output_name_required"));
          return false;
        }
        if (!GoWorkerLogic.isValidManifestId(outName)) {
          step.advancedOpen = true;
          const adv = stepCard?.querySelector("details.step-advanced");
          if (adv) adv.open = true;
          showInputRowError(outRow, "name", t("workflows.field.name_invalid"));
          return false;
        }
        if (seenOut.has(outName)) {
          step.advancedOpen = true;
          const adv = stepCard?.querySelector("details.step-advanced");
          if (adv) adv.open = true;
          showInputRowError(outRow, "name", t("workflows.step.output_duplicate", { name: outName }));
          return false;
        }
        seenOut.add(outName);
        if (outItem.kind === "choice") {
          const choices = outItem.choices.split(",").map((c) => c.trim()).filter(Boolean);
          if (choices.length === 0) {
            step.advancedOpen = true;
            const adv = stepCard?.querySelector("details.step-advanced");
            if (adv) adv.open = true;
            showInputRowError(outRow, "enum", t("workflows.inputs.choices_required"));
            return false;
          }
        }
      }
    } else if (step.type === "approval") {
      if (step.of.length === 0) {
        showStepCardError(i, "of", t("workflows.step.of_required"));
        return false;
      }
    }
  }
  return true;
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
        if (showStepCardError(mapped.stepIndex, mapped.field, detail, mapped.advanced)) return;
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
    workflowEditorState.inputs.push({
      uid: nextEditorUid(),
      originalName: "",
      name: "",
      kind: "text",
      integerEnum: false,
      required: true,
      choices: "",
      max_bytes: "",
      advancedOpen: false,
    });
    renderEditorInputs();
    const inputs = $("workflow-inputs-list").querySelectorAll(".field-name-input");
    inputs[inputs.length - 1]?.focus();
  });

  $("workflow-add-step-agent").addEventListener("click", () => appendNewStep("agent"));
  $("workflow-add-step-check").addEventListener("click", () => appendNewStep("check"));
  $("workflow-add-step-approval").addEventListener("click", () => appendNewStep("approval"));

  $("workflow-view-yaml").addEventListener("click", openWorkflowYamlPreview);
  $("workflow-yaml-close").addEventListener("click", () => $("workflow-yaml-dialog").close());
  $("workflow-yaml-done").addEventListener("click", () => $("workflow-yaml-dialog").close());
  $("workflow-yaml-copy").addEventListener("click", copyYamlToClipboard);
  $("workflow-yaml-dialog").addEventListener("close", () => {
    if ($("workflow-drawer").open) {
      $("workflow-view-yaml").focus();
    }
  });

  $("workflow-drawer-close").addEventListener("click", () => $("workflow-drawer").close());
  $("workflow-drawer-cancel").addEventListener("click", () => $("workflow-drawer").close());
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
