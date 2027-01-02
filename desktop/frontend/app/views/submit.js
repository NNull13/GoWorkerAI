"use strict";

function randomKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

// workflowName shows the big-goal workflow of the first run in plain words.
function workflowName(id, workflow) {
  return GoWorkerLogic.isBigGoalWorkflow(id, workflow) ? t("workflow.name.big_goal") : id;
}

// "Ask the team" sends one brief to the coordinator flow; "Advanced" is the explicit workflow form.
let submitMode = "ask";
let askTarget = null;
let askKey = "";

// What a person wrote in New task and did not send yet, one draft for each mode and the mode written last.
const draftsKey = "goworker.new_task";
let drafts = storedDrafts(draftsKey);

// The request ID stays with its draft: sending again after a lost answer must not create a second task.
function keepDraft(mode, draft) {
  drafts = { ...drafts, last: mode, [mode]: draft };
  storeDrafts(draftsKey, drafts);
}

function dropDraft(mode) {
  drafts = { ...drafts, [mode]: undefined };
  if (!drafts.ask && !drafts.advanced) drafts = {};
  storeDrafts(draftsKey, drafts);
}

// inputField builds the control that a workflow input needs, and the empty label that holds it.
function inputField(name, schema) {
  const choices = schema.enum ?? (schema.type === "boolean" ? ["true", "false"] : []);
  const control = element(choices.length ? "select" : schema.type === "string" ? "textarea" : "input");
  if (choices.length) {
    control.append(option("", schema.required ? t("submit.choose") : t("submit.unset")), ...choices.map((value) => option(value)));
  } else if (schema.type === "integer") {
    control.inputMode = "numeric";
  } else if (schema.type === "decimal") {
    control.inputMode = "decimal";
  } else {
    control.rows = GoWorkerLogic.isLongInput(schema) ? 5 : 1;
  }
  control.required = schema.required;
  control.dataset.input = name;
  return { control, field: element("label", schema.type === "string" && !choices.length ? "form-field is-wide" : "form-field") };
}

function taskWorkflows(snapshot) {
  return Object.fromEntries(Object.entries(snapshot?.workflows ?? {})
    .filter(([, workflow]) => workflow.projects?.length));
}

function renderSubmitForm(snapshot) {
  const workflows = taskWorkflows(snapshot);
  const key = JSON.stringify(workflows);
  refreshAskTarget();
  if (catalogKey === key) return;
  catalogKey = key;
  const form = $("submit-form");
  const workflow = $("submit-workflow");
  const project = $("submit-project");
  const idempotency = $("submit-key");
  const ids = Object.keys(workflows).sort();
  const acceptance = $("submit-acceptance");
  const previous = workflow.value || drafts.advanced?.workflow;
  workflow.replaceChildren(...ids.map((id) => option(id, workflowName(id, workflows[id]))));
  // The workflow of the newest task is the likely one, not the first by name.
  const likely = previous || GoWorkerLogic.newestTask((snapshot.tasks ?? []).filter((task) => ids.includes(task.workflow)))?.workflow;
  if (ids.includes(likely)) workflow.value = likely;
  applySubmitMode();
  if (!ids.length) {
    workflow.onchange = null;
    form.onsubmit = null;
    openReferences = null;
    return;
  }
  if (!idempotency.value) idempotency.value = drafts.advanced?.key || randomKey();
  if (!acceptance.value) acceptance.value = drafts.advanced?.acceptance ?? "";

  let fields = [];
  function renderFields() {
    const selected = workflows[workflow.value];
    const hint = $("submit-workflow-hint");
    hint.textContent = selected.description || (GoWorkerLogic.isBigGoalWorkflow(workflow.value, selected) ? t("workflow.hint.big_goal") : "");
    hint.hidden = !hint.textContent;
    $("submit-map").replaceChildren(flowMap(selected.steps, { label: t("flow.map.label"), pathText: pathName }));
    $("submit-who").textContent = whoText(selected.steps);
    const previousProject = project.value || drafts.advanced?.project;
    project.replaceChildren(...selected.projects.map((id) => option(id)));
    if (selected.projects.includes(previousProject)) project.value = previousProject;
    const inputs = $("submit-inputs");
    const more = $("submit-more");
    inputs.replaceChildren();
    more.replaceChildren();
    openReferences = null;
    const entries = GoWorkerLogic.sortInputs(Object.entries(selected.inputs ?? {}));
    // The form asks for what the workflow needs; the rest waits in the advanced options.
    const needed = entries.filter(([, schema]) => schema.required);
    const shownFirst = new Set((needed.length ? needed : entries.slice(0, 1)).map(([name]) => name));
    fields = entries.map(([name, schema]) => {
      const { control, field: fieldLabel } = inputField(name, schema);
      const shown = inputLabelText(name);
      const labelText = element("span", "", schema.required ? shown : t("submit.field_optional", { name: shown }));
      const picker = name === "board_id" && control.tagName !== "SELECT" ? referencePicker(control, shown) : null;
      fieldLabel.append(labelText, ...(picker ? [picker.select] : []), control);
      const about = schema.description || (has(`input.hint.${name}`) ? t(`input.hint.${name}`) : "");
      if (about) {
        const help = element("small", "", about);
        fieldLabel.append(help);
        addHint(fieldLabel, help);
      }
      if (schema.max_bytes) {
        const room = element("small");
        room.hidden = true;
        control.addEventListener("input", () => {
          const left = GoWorkerLogic.inputRoom(control.value, schema.max_bytes);
          room.hidden = left === null;
          room.textContent = left === null ? "" : left < 0
            ? t("submit.over_limit", { count: formatNumber(-left) }) : t("submit.near_limit", { count: formatNumber(left) });
        });
        fieldLabel.append(room);
      }
      (shownFirst.has(name) ? inputs : more).append(fieldLabel);
      return { name, schema, control, picker };
    });
    if (drafts.advanced?.workflow === workflow.value) restoreInputs(fields, drafts.advanced.inputs);
  }
  workflow.onchange = renderFields;
  renderFields();

  const keep = () => keepDraft("advanced", {
    workflow: workflow.value, project: project.value, key: idempotency.value, acceptance: acceptance.value,
    inputs: Object.fromEntries(fields.map(({ name, control }) => [name, control.value])),
  });
  // A new workflow counts at its change event, once its own fields are drawn.
  form.oninput = (event) => { if (event.target !== workflow) keep(); };
  form.onchange = keep;

  form.onsubmit = async (event) => {
    event.preventDefault();
    const feedback = $("submit-feedback");
    const button = $("submit-button");
    feedback.textContent = "";
    const entries = [];
    for (const { name, schema, control, picker } of fields) {
      const value = control.value;
      // Spaces alone are no text: the daemon would take them for a value.
      if (schema.type === "string" && !value.trim()) {
        if (schema.required) {
          feedback.textContent = t("submit.field_required", { name: inputLabelText(name) });
          focusField({ control, picker });
          return;
        }
        continue;
      }
      if (!value && !schema.required) continue;
      try {
        entries.push(`${JSON.stringify(name)}:${inputJSON(schema, value)}`);
      } catch (error) {
        feedback.textContent = `INPUT_INVALID ${t("submit.at", { path: `inputs.${name}` })}: ${error.message}`;
        focusField({ control, picker });
        return;
      }
    }
    await postTask({ workflow: workflow.value, project: project.value, key: idempotency.value, entries, acceptance, feedback, button, fields,
      renewKey: () => {
        dropDraft("advanced");
        idempotency.value = randomKey();
        for (const { control, picker } of fields) {
          control.value = "";
          control.dispatchEvent(new Event("input"));
          picker?.refresh();
        }
      } });
  };
}

// restoreInputs writes the draft back in the fields, and unfolds the optional ones that it fills.
function restoreInputs(fields, inputs) {
  for (const { name, control, picker } of fields) {
    if (!inputs?.[name]) continue;
    control.value = inputs[name];
    control.dispatchEvent(new Event("input"));
    picker?.restore();
    if ($("submit-more").contains(control)) $("submit-advanced").open = true;
  }
}

// whoText says what the workflow takes: how many agents, whether the person reviews the work, and
// each action with when it asks first. It marks what only some routes do.
function whoText(steps = []) {
  const tree = GoWorkerLogic.flowTree(steps);
  const stepText = ({ type, action, approval }) => {
    if (type === "approval") return t("submit.flow.review");
    return type === "action" ? t(`submit.flow.action.${approval ?? "always"}`, { action: actionName(action) }) : "";
  };
  const agents = GoWorkerLogic.countOnRoutes(tree, ({ type }) => type === "agent");
  const all = steps.flatMap((step) => [step, ...(step.branches ?? []).flatMap((branch) => branch.steps)]);
  const reviews = all.filter(({ type }) => type === "approval");
  const texts = new Set([...reviews, ...all].map(stepText).filter(Boolean));
  const parts = [...texts].map((text) => {
    const everyRoute = GoWorkerLogic.countOnRoutes(tree, (step) => stepText(step) === text).min > 0;
    return everyRoute ? text : t("submit.flow.may_skip", { step: text });
  });
  if (agents.max) parts.unshift(tn(agents.min < agents.max ? "submit.flow.up_to" : "submit.flow.agents", { count: agents.max }));
  return parts.join(" · ");
}

// focusField shows a field that is folded away before it takes the focus.
function focusField({ control, picker }) {
  if ($("submit-more").contains(control)) $("submit-advanced").open = true;
  (picker && control.hidden ? picker.select : control).focus();
}

// No reference can be this value, so it stands for "write another one".
const otherReference = " ";
let openReferences = null;

// referencePicker offers the references that earlier tasks used, and the text field for a new one.
function referencePicker(control, name) {
  const select = element("select");
  select.required = control.required;
  select.setAttribute("aria-label", name);
  control.setAttribute("aria-label", name);
  const refresh = () => {
    const used = GoWorkerLogic.usedReferences(currentSnapshot?.tasks);
    const empty = option("", t(control.required ? "submit.choose" : "submit.no_reference"));
    select.replaceChildren(empty, option(otherReference, t("submit.new_reference")), ...used.map(({ code, title }) => option(code, title)));
    select.value = "";
    show();
  };
  const show = () => {
    control.hidden = select.value !== otherReference;
    control.disabled = control.hidden;
  };
  select.onchange = () => {
    control.value = select.value.trim();
    show();
    if (!control.hidden) control.focus();
  };
  // restore shows the reference that the text field already has.
  const restore = () => {
    const known = GoWorkerLogic.usedReferences(currentSnapshot?.tasks).some(({ code }) => code === control.value);
    select.value = known ? control.value : otherReference;
    show();
  };
  refresh();
  // A form that a person already began stays as it is.
  openReferences = () => { if (!select.value) refresh(); };
  return { select, refresh, restore };
}

// postTask submits a task and reports the daemon's answer next to the form that sent it.
async function postTask({ workflow, project, key, entries, acceptance, feedback, button, fields, renewKey }) {
  // Keep integer values exact, including values larger than Number can hold.
  const requestBody = JSON.stringify({ workflow, project, key, acceptance: acceptance.value.trim() || undefined });
  const body = `${requestBody.slice(0, -1)},"inputs":{${entries.join(",")}}}`;
  button.disabled = true;
  try {
    const task = await request("./tasks", post(body));
    feedback.textContent = task.deduplicated ? t("submit.deduplicated", { id: task.id }) : t("submit.submitted", { id: task.id });
    $("new-task-dialog").close();
    setFeedback(feedback.textContent, "green");
    feedback.textContent = "";
    renewKey();
    acceptance.value = "";
    if (currentSnapshot.tasks.some((item) => item.id === task.id)) openTask(task.id, false);
    else submittedTaskId = task.id;
  } catch (error) {
    const problem = error.payload;
    const detail = has(`errors.${problem?.code}`) ? t(`errors.${problem.code}`) : problem?.message;
    feedback.textContent = problem?.path
      ? [problem.code, t("submit.at", { path: problem.path }), detail && `— ${detail}`].filter(Boolean).join(" ")
      : errorText(error);
    const field = fields?.find(({ name }) => `inputs.${name}` === problem?.path);
    if (field) focusField(field);
  } finally {
    button.disabled = false;
  }
}

function refreshAskTarget() {
  askTarget = GoWorkerLogic.coordinatorFlow(taskWorkflows(currentSnapshot), currentMembers);
  if (!askTarget && submitMode === "ask") submitMode = "advanced";
  renderAskForm();
}

function renderAskForm() {
  const target = askTarget;
  $("submit-modes").hidden = !target;
  if (!target) {
    applySubmitMode();
    return;
  }
  const flow = currentSnapshot.workflows[target.workflow];
  const project = $("ask-project");
  const previous = project.value || drafts.ask?.project;
  project.replaceChildren(...flow.projects.map((id) => option(id)));
  if (flow.projects.includes(previous)) project.value = previous;
  $("ask-routing").textContent = GoWorkerLogic.isBigGoalWorkflow(target.workflow, flow)
    ? t("workflow.hint.big_goal")
    : t("ask.routing", { workflow: target.workflow });
  const form = $("ask-form");
  const brief = $("ask-brief");
  const acceptance = $("ask-acceptance");
  if (!askKey) askKey = drafts.ask?.key || randomKey();
  if (!brief.value) brief.value = drafts.ask?.brief ?? "";
  if (!acceptance.value) acceptance.value = drafts.ask?.acceptance ?? "";
  form.onsubmit = submitAsk;
  form.oninput = form.onchange = () => keepDraft("ask", { brief: brief.value, project: project.value, acceptance: acceptance.value, key: askKey });
  applySubmitMode();
}

async function submitAsk(event) {
  event.preventDefault();
  const feedback = $("ask-feedback");
  const brief = $("ask-brief");
  feedback.textContent = "";
  const value = brief.value.trim();
  if (!value) {
    feedback.textContent = t("ask.required");
    brief.focus();
    return;
  }
  const { workflow, input } = askTarget;
  const schema = currentSnapshot.workflows[workflow].inputs[input];
  let entry;
  try {
    entry = `${JSON.stringify(input)}:${inputJSON(schema, value)}`;
  } catch (error) {
    feedback.textContent = error.message;
    brief.focus();
    return;
  }
  await postTask({ workflow, project: $("ask-project").value, key: askKey, entries: [entry], acceptance: $("ask-acceptance"), feedback, button: $("ask-button"),
    renewKey: () => { dropDraft("ask"); askKey = randomKey(); brief.value = ""; } });
}

function applySubmitMode() {
  const hasWorkflows = Object.keys(taskWorkflows(currentSnapshot)).length > 0;
  const empty = $("submit-empty");
  empty.hidden = hasWorkflows;
  empty.textContent = t(currentSnapshot?.hub?.revision ? "submit.no_workflows" : "submit.empty");
  const ask = hasWorkflows && askTarget !== null && submitMode === "ask";
  $("ask-form").hidden = !ask;
  $("submit-form").hidden = !hasWorkflows || ask;
  $("mode-ask").setAttribute("aria-pressed", String(ask));
  $("mode-advanced").setAttribute("aria-pressed", String(!ask));
}

function setSubmitMode(mode) {
  submitMode = mode;
  applySubmitMode();
  if (!$("ask-form").hidden) $("ask-brief").focus();
}

// New task opens in "Ask the team" when the config has a coordinator flow, otherwise in Advanced.
// A draft opens in the mode where it was written.
// A named workflow opens in Advanced with that workflow selected.
async function openNewTask(workflowId, opener = $("new-task-button")) {
  newTaskOpener = opener;
  const dialog = $("new-task-dialog");
  if (!dialog.open) dialog.showModal();
  if (!currentMembers) await loadRoster();
  submitMode = workflowId || (drafts.last === "advanced" && drafts.advanced) ? "advanced" : "ask";
  refreshAskTarget();
  openReferences?.();
  const workflow = $("submit-workflow");
  if (!$("new-task-dialog").open) return;
  if ($("submit-form").hidden && $("ask-form").hidden) {
    const connect = $("submit-connect-project");
    ($("submit-project-notice").hidden ? $("dialog-close") : connect).focus();
    return;
  }
  if (Object.hasOwn(taskWorkflows(currentSnapshot), workflowId) && workflow.value !== workflowId) {
    workflow.value = workflowId;
    workflow.onchange?.();
  }
  // Who starts a workflow from its card already chose it: what is left is what it asks for.
  const first = workflowId ? $("submit-inputs").querySelector("input, select, textarea") : null;
  ($("ask-form").hidden ? first ?? workflow : $("ask-brief")).focus();
}

$("mode-ask").onclick = () => setSubmitMode("ask");
$("mode-advanced").onclick = () => setSubmitMode("advanced");

function inputJSON(schema, value) {
  switch (schema.type) {
    case "string":
      if (new TextEncoder().encode(value).byteLength > schema.max_bytes) {
        throw new Error(t("input.too_long", { count: formatNumber(schema.max_bytes) }));
      }
      return JSON.stringify(value);
    case "boolean":
      return value === "true" ? "true" : "false";
    case "integer": {
      if (!/^-?\d+$/.test(value) || value.length > 20) throw new Error(t("input.integer"));
      const n = BigInt(value);
      if (n < -9223372036854775808n || n > 9223372036854775807n) {
        throw new Error(t("input.integer"));
      }
      return n.toString();
    }
    case "decimal": {
      const number = GoWorkerLogic.decimalText(value);
      if (number === null) throw new Error(t("input.decimal"));
      return number;
    }
    default:
      throw new Error(t("input.unsupported"));
  }
}
