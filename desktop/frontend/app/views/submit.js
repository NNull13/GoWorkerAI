"use strict";

function randomKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

function renderSubmitForm(snapshot) {
  const workflows = snapshot.workflows ?? {};
  const key = JSON.stringify(workflows);
  if (catalogKey === key) return;
  catalogKey = key;
  const form = $("submit-form");
  const workflow = $("submit-workflow");
  const project = $("submit-project");
  const idempotency = $("submit-key");
  const ids = Object.keys(workflows).sort();
  const previous = workflow.value;
  workflow.replaceChildren(...ids.map((id) => option(id)));
  if (ids.includes(previous)) workflow.value = previous;
  form.hidden = !ids.length;
  $("submit-empty").hidden = ids.length > 0;
  if (!ids.length) return;
  if (!idempotency.value) idempotency.value = randomKey();

  let fields = [];
  function renderFields() {
    const selected = workflows[workflow.value];
    const previousProject = project.value;
    project.replaceChildren(...selected.projects.map((id) => option(id)));
    if (selected.projects.includes(previousProject)) project.value = previousProject;
    const inputs = $("submit-inputs");
    inputs.replaceChildren();
    fields = Object.entries(selected.inputs ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([name, schema]) => {
      const choices = schema.enum ?? (schema.type === "boolean" ? ["true", "false"] : []);
      const control = element(choices.length ? "select" : schema.type === "string" ? "textarea" : "input");
      if (choices.length) {
        control.append(option("", schema.required ? t("submit.choose") : t("submit.unset")),
          ...choices.map((value) => option(value)));
      } else if (schema.type === "integer") {
        control.inputMode = "numeric";
      } else {
        control.rows = 2;
      }
      control.required = schema.required;
      const labelText = element("span", "", schema.required ? t("submit.field_required", { name }) : name);
      const fieldLabel = element("label", "form-field");
      fieldLabel.append(labelText, control);
      if (schema.max_bytes) fieldLabel.append(element("small", "", t("submit.max_bytes", { count: formatNumber(schema.max_bytes) })));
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
      if (!value && !schema.required) continue;
      try {
        entries.push(`${JSON.stringify(name)}:${inputJSON(schema, value)}`);
      } catch (error) {
        feedback.textContent = `INPUT_INVALID ${t("submit.at", { path: `inputs.${name}` })}: ${error.message}`;
        control.focus();
        return;
      }
    }
    // Keep integer values exact, including values larger than Number can hold.
    const requestBody = JSON.stringify({ workflow: workflow.value, project: project.value, key: idempotency.value });
    const body = `${requestBody.slice(0, -1)},"inputs":{${entries.join(",")}}}`;
    button.disabled = true;
    try {
      const task = await request("./tasks", post(body));
      feedback.textContent = task.deduplicated ? t("submit.deduplicated", { id: task.id }) : t("submit.submitted", { id: task.id });
      $("new-task-dialog").close();
      setFeedback(feedback.textContent, "green");
      idempotency.value = randomKey();
      if (currentSnapshot.tasks.some((item) => item.id === task.id)) selectTask(task.id, false);
      else submittedTaskId = task.id;
    } catch (error) {
      const problem = error.payload;
      const detail = has(`errors.${problem?.code}`) ? t(`errors.${problem.code}`) : problem?.message;
      feedback.textContent = problem
        ? [problem.code, problem.path && t("submit.at", { path: problem.path }), detail && `— ${detail}`].filter(Boolean).join(" ")
        : t("errors.backend_unreachable");
      const field = fields.find(({ name }) => `inputs.${name}` === problem?.path);
      if (field) field.control.focus();
    } finally {
      button.disabled = false;
    }
  };
}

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
