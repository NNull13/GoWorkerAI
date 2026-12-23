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

function renderSubmitForm(snapshot) {
  const workflows = snapshot.workflows ?? {};
  const key = JSON.stringify(workflows);
  refreshAskTarget();
  if (catalogKey === key) return;
  catalogKey = key;
  const form = $("submit-form");
  const workflow = $("submit-workflow");
  const project = $("submit-project");
  const idempotency = $("submit-key");
  const ids = Object.keys(workflows).sort();
  const previous = workflow.value;
  workflow.replaceChildren(...ids.map((id) => option(id, workflowName(id, workflows[id]))));
  // The workflow of the newest task is the likely one, not the first by name.
  const likely = previous || GoWorkerLogic.newestTask((snapshot.tasks ?? []).filter((task) => ids.includes(task.workflow)))?.workflow;
  if (ids.includes(likely)) workflow.value = likely;
  $("submit-empty").hidden = ids.length > 0;
  applySubmitMode();
  if (!ids.length) return;
  if (!idempotency.value) idempotency.value = randomKey();

  let fields = [];
  function renderFields() {
    const selected = workflows[workflow.value];
    const hint = $("submit-workflow-hint");
    hint.hidden = !GoWorkerLogic.isBigGoalWorkflow(workflow.value, selected);
    hint.textContent = hint.hidden ? "" : t("workflow.hint.big_goal");
    const previousProject = project.value;
    project.replaceChildren(...selected.projects.map((id) => option(id)));
    if (selected.projects.includes(previousProject)) project.value = previousProject;
    const inputs = $("submit-inputs");
    inputs.replaceChildren();
    fields = GoWorkerLogic.sortInputs(Object.entries(selected.inputs ?? {})).map(([name, schema]) => {
      const choices = schema.enum ?? (schema.type === "boolean" ? ["true", "false"] : []);
      const control = element(choices.length ? "select" : schema.type === "string" ? "textarea" : "input");
      if (choices.length) {
        control.append(option("", schema.required ? t("submit.choose") : t("submit.unset")),
          ...choices.map((value) => option(value)));
      } else if (schema.type === "integer") {
        control.inputMode = "numeric";
      } else {
        control.rows = GoWorkerLogic.isLongInput(schema) ? 5 : 1;
      }
      control.required = schema.required;
      control.dataset.input = name;
      const shown = inputLabelText(name);
      const labelText = element("span", "", schema.required ? t("submit.field_required", { name: shown }) : shown);
      const fieldLabel = element("label", schema.type === "string" && !choices.length ? "form-field is-wide" : "form-field");
      fieldLabel.append(labelText, control);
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
      inputs.append(fieldLabel);
      return { name, schema, control };
    });
  }
  workflow.onchange = renderFields;
  renderFields();

  form.onsubmit = async (event) => {
    event.preventDefault();
    const feedback = $("submit-feedback");
    const button = $("submit-button");
    feedback.textContent = "";
    const entries = [];
    for (const { name, schema, control } of fields) {
      const value = control.value;
      // Spaces alone are no text: the daemon would take them for a value.
      if (schema.type === "string" && !value.trim()) {
        if (schema.required) {
          feedback.textContent = t("submit.field_required", { name: inputLabelText(name) });
          control.focus();
          return;
        }
        continue;
      }
      if (!value && !schema.required) continue;
      try {
        entries.push(`${JSON.stringify(name)}:${inputJSON(schema, value)}`);
      } catch (error) {
        feedback.textContent = `INPUT_INVALID ${t("submit.at", { path: `inputs.${name}` })}: ${error.message}`;
        control.focus();
        return;
      }
    }
    await postTask({ workflow: workflow.value, project: project.value, key: idempotency.value, entries, feedback, button, fields,
      renewKey: () => {
        idempotency.value = randomKey();
        for (const { control } of fields) {
          control.value = "";
          control.dispatchEvent(new Event("input"));
        }
      } });
  };
}

// postTask submits a task and reports the daemon's answer next to the form that sent it.
async function postTask({ workflow, project, key, entries, feedback, button, fields, renewKey }) {
  // Keep integer values exact, including values larger than Number can hold.
  const requestBody = JSON.stringify({ workflow, project, key });
  const body = `${requestBody.slice(0, -1)},"inputs":{${entries.join(",")}}}`;
  button.disabled = true;
  try {
    const task = await request("./tasks", post(body));
    feedback.textContent = task.deduplicated ? t("submit.deduplicated", { id: task.id }) : t("submit.submitted", { id: task.id });
    $("new-task-dialog").close();
    setFeedback(feedback.textContent, "green");
    feedback.textContent = "";
    renewKey();
    setTab("work");
    if (currentSnapshot.tasks.some((item) => item.id === task.id)) selectTask(task.id, false);
    else submittedTaskId = task.id;
  } catch (error) {
    const problem = error.payload;
    const detail = has(`errors.${problem?.code}`) ? t(`errors.${problem.code}`) : problem?.message;
    feedback.textContent = problem
      ? [problem.code, problem.path && t("submit.at", { path: problem.path }), detail && `— ${detail}`].filter(Boolean).join(" ")
      : t("errors.backend_unreachable");
    const field = fields?.find(({ name }) => `inputs.${name}` === problem?.path);
    if (field) field.control.focus();
  } finally {
    button.disabled = false;
  }
}

function refreshAskTarget() {
  askTarget = GoWorkerLogic.coordinatorFlow(currentSnapshot?.workflows, currentMembers);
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
  const previous = project.value;
  project.replaceChildren(...flow.projects.map((id) => option(id)));
  if (flow.projects.includes(previous)) project.value = previous;
  $("ask-routing").textContent = GoWorkerLogic.isBigGoalWorkflow(target.workflow, flow)
    ? t("workflow.hint.big_goal")
    : t("ask.routing", { workflow: target.workflow });
  $("ask-form").onsubmit = submitAsk;
  if (!askKey) askKey = randomKey();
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
  await postTask({ workflow, project: $("ask-project").value, key: askKey, entries: [entry], feedback, button: $("ask-button"),
    renewKey: () => { askKey = randomKey(); brief.value = ""; } });
}

function applySubmitMode() {
  const hasWorkflows = Object.keys(currentSnapshot?.workflows ?? {}).length > 0;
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
// A named workflow opens in Advanced with that workflow selected.
async function openNewTask(workflowId) {
  const dialog = $("new-task-dialog");
  if (!dialog.open) dialog.showModal();
  if (!currentMembers) await loadRoster();
  submitMode = workflowId ? "advanced" : "ask";
  refreshAskTarget();
  const workflow = $("submit-workflow");
  if (workflowId && workflow.value !== workflowId) {
    workflow.value = workflowId;
    workflow.onchange?.();
  }
  ($("ask-form").hidden ? workflow : $("ask-brief")).focus();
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
    default:
      throw new Error(t("input.unsupported"));
  }
}
