"use strict";

// The form that chooses when a workflow starts by itself: on a schedule, with
// new commits, with a GitHub issue or pull request, with a mail, when another one ends, or when another
// program asks.

// What each source can fill in, as the daemon names it in templates.
const triggerValues = {
  schedule: ["local_slot"],
  git: ["title", "message", "author", "commit", "previous"],
  github: ["title", "body", "author", "number", "url"],
  pull_request: ["number", "title", "body", "author", "branch", "url"],
  mail: ["subject", "body", "from", "date"],
  workflow: ["title", "result", "reason", "task", "branch", "commit"],
  webhook: ["text", "event"],
};

// What the conditions of each source can look at, and how. A schedule has nothing to look at.
const ruleFields = {
  schedule: [], git: ["title", "message", "author", "files"], github: ["title", "body", "author"],
  pull_request: ["title", "body", "author", "branch"], mail: ["subject", "body", "from"],
  workflow: ["result", "title", "status"], webhook: ["text", "event"],
};
// The limits that a new trigger proposes. Whoever has the key of a webhook could spend without
// end, so it needs one per day; its requests do not wait for the task before.
const triggerLimits = { webhook: { open: "", day: "20" }, other: { open: "1", day: "" } };
const ruleTests = ["contains", "not_contains", "equals", "not_equals", "starts_with", "not_starts_with", "ends_with", "not_ends_with"];
const maxRules = 10;

// triggerForm is the open form: its workflow, the ID of the trigger it edits, and its inputs.
let triggerForm = null;

function openTriggerDialog(workflow, id, opener, { choose = false, source } = {}) {
  const definition = currentConfig?.workflows?.[workflow];
  if (definition) showTriggerForm({ workflow, id, trigger: id ? currentConfig.triggers[id] : null, definition, opener, choose, source });
}

// showTriggerForm shows the form. With a draft, what it says stays in the editor of the workflow.
function showTriggerForm({ workflow, id, trigger, definition, opener, source, choose = false, draft = null }) {
  triggerForm = { workflow, id, trigger, definition, opener, draft, source: trigger?.source ?? source ?? "schedule", fields: [], textField: null,
    match: trigger?.conditions?.match ?? "all", rules: (trigger?.conditions?.rules ?? []).map((rule) => ({ ...rule })) };
  $("trigger-title").textContent = t(trigger ? "triggers.title_edit" : "triggers.title_new", { workflow });
  $("trigger-save").textContent = saveTriggerWords();
  $("trigger-workflow-field").hidden = !choose;
  $("trigger-workflow").replaceChildren(...Object.keys(currentConfig.workflows ?? {}).sort((a, b) => a.localeCompare(b)).map((name) => option(name)));
  $("trigger-workflow").value = workflow;

  const choice = GoWorkerLogic.readCron(trigger?.cron ?? "0 9 * * *");
  $("trigger-weekday").replaceChildren(...[1, 2, 3, 4, 5, 6, 0].map((day) => option(String(day), weekdayName(day))));
  $("trigger-day").replaceChildren(...Array.from({ length: 31 }, (_, day) => option(String(day + 1))));
  const zone = trigger?.timezone ?? localTimezone();
  const zones = new Set([localTimezone(), "UTC", zone, ...(Intl.supportedValuesOf?.("timeZone") ?? [])]);
  $("trigger-timezone").replaceChildren(...[...zones].sort().map((name) => option(name)));
  for (const [name, value] of Object.entries({
    repeat: choice.repeat, weekday: choice.weekday, day: choice.day, time: choice.time, cron: choice.cron, timezone: zone,
    "catch-up": trigger?.catch_up ?? "once",
    branch: trigger?.branch ?? "", repository: trigger?.repository ?? "", label: trigger?.label ?? "",
    address: trigger?.mail?.address ?? "", from: (trigger?.mail?.from ?? []).join(", "), password: "",
    server: trigger?.mail?.server ?? "", verifier: trigger?.mail?.verifier ?? "", folder: trigger?.mail?.folder ?? "",
    sample: trigger?.sample ? JSON.stringify(trigger.sample, null, 2) : "",
    "max-open": trigger ? trigger.limits?.max_open || "" : triggerLimits.other.open, "max-day": trigger?.limits?.max_per_day || "",
  })) $(`trigger-${name}`).value = value;

  $("trigger-drafts").value = trigger?.drafts ? "yes" : "";

  const projects = definition.projects ?? [];
  $("trigger-project").replaceChildren(...projects.map((name) => option(name)));
  $("trigger-project").value = trigger?.project ?? projects[0] ?? "";
  renderTriggerAfter(trigger?.after);
  $("trigger-outcome").value = trigger?.outcome ?? "succeeded";
  $("trigger-advanced").open = false;
  $("trigger-remove").hidden = !trigger;
  disarmTriggerRemoval();
  $("trigger-error").textContent = "";
  renderTriggerInputs();
  setTriggerSource(triggerForm.source);
  if (!$("trigger-dialog").open) $("trigger-dialog").showModal();
  $("trigger-sources").querySelector('[aria-pressed="true"]').focus();
}

// renderTriggerAfter offers the other workflows of the chosen project.
function renderTriggerAfter(chosen = $("trigger-after").value) {
  const names = Object.entries(currentConfig.workflows)
    .filter(([name, { projects }]) => name !== triggerForm.workflow && (projects ?? []).includes($("trigger-project").value))
    .map(([name]) => name).sort();
  $("trigger-after").replaceChildren(...names.map((name) => option(name)));
  $("trigger-after").value = names.includes(chosen) ? chosen : names[0] ?? "";
}

// renderTriggerInputs asks for what the workflow needs in each task. Only what it
// requires is in sight; the rest waits in the advanced options.
function renderTriggerInputs() {
  const { definition, trigger } = triggerForm;
  const entries = GoWorkerLogic.sortInputs(Object.entries(definition.inputs ?? {}));
  const needed = entries.filter(([, schema]) => schema.required);
  const first = new Set((needed.length ? needed : entries.slice(0, 1)).map(([name]) => name));
  $("trigger-inputs").replaceChildren();
  $("trigger-more").replaceChildren();
  triggerForm.fields = entries.map(([name, schema]) => {
    const { control, field } = inputField(name, schema);
    const title = inputLabelText(name);
    control.value = trigger?.target?.inputs?.[name] ?? "";
    field.append(element("span", "", schema.required ? title : t("submit.field_optional", { name: title })), control);
    if (has(`input.hint.${name}`)) {
      const help = element("small", "", t(`input.hint.${name}`));
      field.append(help);
      addHint(field, help);
    }
    if (control.tagName === "TEXTAREA") control.addEventListener("focus", () => { triggerForm.textField = control; });
    $(first.has(name) ? "trigger-inputs" : "trigger-more").append(field);
    return { name, schema, control };
  });
  // The values go into the text that says what to do until another field is in use.
  triggerForm.textField = triggerForm.fields.find(({ control }) => control.tagName === "TEXTAREA")?.control ?? null;
}

// triggerDefaults is the text that a source proposes: the whole request, and the title as summary.
function triggerDefaults(source) {
  const texts = triggerForm.fields.filter(({ control }) => control.tagName === "TEXTAREA");
  const main = texts.find(({ schema }) => schema.required) ?? texts[0];
  if (!main || source === "schedule") return {};
  const defaults = { [main.name]: t(`triggers.default.${source}`) };
  if (triggerForm.definition.starts_from === main.name) defaults[main.name] = source === "pull_request" ? "{{.number}}" : "";
  if (source !== "webhook" && main.name !== "summary" && texts.some(({ name }) => name === "summary")) defaults.summary = source === "mail" ? "{{.subject}}" : "{{.title}}";
  return defaults;
}

function setTriggerSource(source) {
  // A text that the person did not write follows the source.
  const before = triggerDefaults(triggerForm.source);
  const after = triggerDefaults(source);
  for (const { name, control } of triggerForm.fields) {
    if (!control.value || control.value === before[name]) control.value = after[name] ?? "";
  }
  if (triggerForm.trigger?.source === source) {
    for (const { name, control } of triggerForm.fields) control.value ||= triggerForm.trigger.target?.inputs?.[name] ?? "";
  }
  const limits = [triggerForm.source, source].map((name) => triggerLimits[name] ?? triggerLimits.other);
  for (const name of ["open", "day"]) {
    const control = $(`trigger-max-${name}`);
    if (!triggerForm.trigger && String(control.value) === limits[0][name]) control.value = limits[1][name];
  }
  // A limit per hour, which only the configuration file sets, also bounds a webhook.
  $("trigger-max-day").required = source === "webhook" && !triggerForm.trigger?.limits?.max_per_hour;
  triggerForm.source = source;
  for (const button of $("trigger-sources").children) button.setAttribute("aria-pressed", String(button.dataset.source === source));
  for (const part of $("trigger-form").querySelectorAll("[data-for]")) part.hidden = !part.dataset.for.split(" ").includes(source);
  $("trigger-branch-hint").textContent = t(source === "pull_request" ? "triggers.field.into_hint" : "triggers.field.branch_hint");
  $("trigger-branch-name").textContent = t(source === "pull_request" ? "triggers.field.into" : "triggers.field.branch");
  renderTriggerValues();
  const fields = ruleFields[source];
  $("trigger-conditions").hidden = !fields.length;
  for (const rule of triggerForm.rules) if (fields.length && !fields.includes(rule.field)) rule.field = fields[0];
  renderTriggerRules();
  syncTriggerRepeat();
  syncTriggerMail();
}

// renderTriggerValues offers what the source fills in. A webhook adds the fields of its example, by their names.
function renderTriggerValues() {
  const { source, textField } = triggerForm;
  const own = source === "webhook" ? GoWorkerLogic.sampleValues($("trigger-sample").value) : [];
  const values = $("trigger-values");
  values.hidden = !textField;
  values.replaceChildren(element("span", "", t("triggers.values")), ...[...own, ...triggerValues[source]].map((value) => {
    const button = element("button", "chip-toggle", own.includes(value) ? value.slice("data.".length) : t(`triggers.value.${value}`));
    button.type = "button";
    button.onclick = () => insertTriggerValue(value);
    return button;
  }));
}

function renderTriggerRules() {
  const { rules, source, match } = triggerForm;
  $("trigger-match").hidden = rules.length < 2;
  for (const button of $("trigger-match").children) button.setAttribute("aria-pressed", String(button.dataset.match === match));
  $("trigger-add-rule").hidden = rules.length >= maxRules;
  $("trigger-rules").replaceChildren(...rules.map((rule, index) => {
    const row = element("div", "trigger-rule");
    const field = element("select");
    field.append(...ruleFields[source].map((name) => option(name, t(`triggers.value.${name}`))));
    const test = element("select");
    test.append(...ruleTests.map((name) => option(name, t(`triggers.rule.${name}`))));
    const value = element("input");
    value.required = true;
    value.maxLength = 512;
    value.placeholder = t(`triggers.rule.example.${["files", "author", "from"].includes(rule.field) ? rule.field : "text"}`);
    for (const [control, key, name] of [[field, "field", "triggers.rule.field"], [test, "is", "triggers.rule.test"], [value, "value", "triggers.rule.value"]]) {
      control.value = rule[key];
      control.setAttribute("aria-label", t(name, { number: index + 1 }));
      control.oninput = () => { rule[key] = control.value; };
    }
    field.onchange = renderTriggerRules;
    const remove = element("button", "icon-close", "×");
    remove.type = "button";
    remove.setAttribute("aria-label", t("triggers.rule.remove", { number: index + 1 }));
    remove.onclick = () => {
      rules.splice(index, 1);
      renderTriggerRules();
      $("trigger-add-rule").focus();
    };
    row.append(field, test, value, remove);
    return row;
  }));
}

function addTriggerRule() {
  triggerForm.rules.push({ field: ruleFields[triggerForm.source][0], is: "contains", value: "" });
  renderTriggerRules();
  $("trigger-rules").lastElementChild.querySelector("input").focus();
}

function insertTriggerValue(value) {
  const field = triggerForm.textField;
  field.setRangeText(`{{.${value}}}`, field.selectionStart, field.selectionEnd, "end");
  field.focus();
}

// syncTriggerRepeat leaves in sight only what the chosen repetition needs.
function syncTriggerRepeat() {
  const repeat = $("trigger-repeat").value;
  const cron = $("trigger-cron");
  // Moving to a cron starts from the schedule already chosen.
  if (repeat === "cron" && !cron.value.trim()) cron.value = "0 9 * * *";
  for (const [id, shown] of [
    ["trigger-weekday", repeat === "weekly"], ["trigger-day", repeat === "monthly"],
    ["trigger-time", repeat !== "hourly" && repeat !== "cron"], ["trigger-cron", repeat === "cron"],
  ]) $(id).closest(".form-field").hidden = !shown;
}

// syncTriggerMail asks for a password when none is known for the mailbox, and
// for the server when the address does not tell it.
function syncTriggerMail() {
  const saved = triggerForm.trigger?.mail;
  const same = (name) => (saved?.[name] ?? "") === $(`trigger-${name}`).value.trim();
  const kept = Boolean(saved) && !triggerForm.passwordRefused && same("address") && same("server");
  $("trigger-password").required = !kept;
  $("trigger-password").placeholder = t(kept ? "triggers.password_keep" : "triggers.field.password_placeholder");
  const custom = GoWorkerLogic.needsMailServer($("trigger-address").value) || $("trigger-server").value || $("trigger-verifier").value;
  $("trigger-mail-server").hidden = triggerForm.source !== "mail" || !custom;
}

// missingTriggerField is the first visible field that needs a value.
function missingTriggerField() {
  return [...$("trigger-form").querySelectorAll("input, select, textarea")]
    .find((control) => control.required && !control.closest("[hidden]") && !control.value.trim());
}

function readTriggerForm() {
  const value = (name) => $(`trigger-${name}`).value;
  return {
    source: triggerForm.source, workflow: triggerForm.workflow, project: value("project"),
    repeat: value("repeat"), weekday: value("weekday"), day: value("day"), time: value("time"), cron: value("cron"),
    timezone: value("timezone"), catchUp: value("catch-up"),
    branch: value("branch"), repository: value("repository"), label: value("label"), drafts: value("drafts") === "yes",
    address: value("address"), from: value("from"), server: value("server"), verifier: value("verifier"), folder: value("folder"),
    after: value("after"), outcome: value("outcome"), sample: value("sample"),
    match: triggerForm.match, rules: ruleFields[triggerForm.source].length ? triggerForm.rules : [],
    maxOpen: value("max-open"), maxPerDay: value("max-day"),
    inputs: Object.fromEntries(triggerForm.fields.map(({ name, control }) => [name, control.value])),
  };
}

// readTrigger is the trigger that the form describes, or null after saying what is missing.
function readTrigger() {
  $("trigger-error").textContent = "";
  const missing = missingTriggerField();
  if (missing) {
    const field = missing.closest(".form-field");
    const title = missing.getAttribute("aria-label") ?? (field.querySelector(".field-head > :first-child") ?? field.querySelector("span")).textContent;
    $("trigger-error").textContent = t("submit.field_required", { name: title });
    if ($("trigger-advanced").contains(missing)) $("trigger-advanced").open = true;
    missing.focus();
    return null;
  }
  const sample = $("trigger-sample");
  if (triggerForm.source === "webhook" && sample.value.trim() && !GoWorkerLogic.readSample(sample.value)) {
    $("trigger-error").textContent = t("triggers.error.sample");
    sample.focus();
    return null;
  }
  return GoWorkerLogic.buildTrigger(readTriggerForm(), triggerForm.trigger);
}

async function submitTriggerForm(event) {
  event.preventDefault();
  const trigger = readTrigger();
  if (!trigger) return;
  const { workflow, draft } = triggerForm;
  if (draft) {
    const password = trigger.source === "mail" ? $("trigger-password").value : "";
    $("trigger-dialog").close();
    saveDraftTrigger(draft, trigger, password);
    return;
  }
  const id = triggerForm.id ?? GoWorkerLogic.newTriggerID(currentConfig.triggers, workflow, trigger.source);
  await publishTrigger(id, trigger, t("triggers.saved", { workflow, text: triggerText(id, trigger.source, trigger) }));
}

// The first press asks, the second one deletes.
function removeTrigger() {
  const button = $("trigger-remove");
  const { draft } = triggerForm;
  if (draft) {
    // Undo brings it back, so it needs no question.
    $("trigger-dialog").close();
    removeDraftTrigger(draft.uid);
    return;
  }
  if (!button.dataset.armed) {
    button.dataset.armed = "true";
    button.classList.add("action-danger");
    button.textContent = t("triggers.remove_confirm");
    return;
  }
  const { id, trigger } = triggerForm;
  void publishTrigger(id, null, t("triggers.removed", { text: triggerText(id, trigger.source, trigger) }));
}

function saveTriggerWords() {
  return t(!triggerForm.draft ? "triggers.save" : triggerForm.trigger ? "flow.trigger.keep" : "flow.trigger.add");
}

function disarmTriggerRemoval() {
  const button = $("trigger-remove");
  delete button.dataset.armed;
  button.classList.remove("action-danger");
  button.textContent = t("triggers.remove");
}

async function publishTrigger(id, trigger, message) {
  const save = $("trigger-save");
  const remove = $("trigger-remove");
  const config = GoWorkerLogic.withTrigger(currentConfig, id, trigger);
  save.disabled = remove.disabled = true;
  save.textContent = t("triggers.saving");
  await publishConfig(config, {
    opener: save,
    onPublished: async (response) => {
      await adoptConfig(response, config);
      if (trigger?.source === "mail" && !await saveTriggerPassword(id, trigger)) return;
      // What is left is to connect the other program.
      if (trigger?.source === "webhook" && !triggerForm.id) {
        webhookPanels.set(id, {});
        renderWorkflowTriggers();
      }
      $("trigger-dialog").close();
      setWorkflowsFeedback(message, "green");
    },
    onError: async (error) => {
      // The next attempt applies this change to the configuration that is there now.
      if (error.payload?.code === "REVISION_CONFLICT") await loadWorkflows();
      $("trigger-error").textContent = triggerErrorText(error);
    },
  });
  save.disabled = remove.disabled = false;
  if (triggerForm) save.textContent = saveTriggerWords();
}

// saveTriggerPassword hands over the password that the person wrote, if any. When
// the server refuses it, the form stays open on the trigger, which is saved by now.
async function saveTriggerPassword(id, trigger) {
  const password = $("trigger-password").value;
  if (!password) return true;
  const save = $("trigger-save");
  save.disabled = true;
  save.textContent = t("triggers.password_saving");
  try {
    await request(`./triggers/${encodeURIComponent(id)}/password`, post(JSON.stringify({ password })));
    return true;
  } catch (error) {
    const message = error.payload?.message ?? "";
    const text = t("triggers.error.mail_kept", { error: mailErrorText(message) ?? (message || errorText(error)) });
    if (!triggerForm) {
      setWorkflowsFeedback(text, "red");
      return false;
    }
    Object.assign(triggerForm, { id, trigger, passwordRefused: true });
    $("trigger-remove").hidden = false;
    syncTriggerMail();
    $("trigger-error").textContent = text;
    $("trigger-password").focus();
    return false;
  } finally {
    save.disabled = false;
    if (triggerForm) save.textContent = saveTriggerWords();
    void loadTriggers();
  }
}

// The daemon says exactly what is wrong with a trigger. A cron is the common slip, so it has its own words.
function triggerErrorText(error) {
  const { code, message = "" } = error.payload ?? {};
  if (code === "INPUT_INVALID" && message) return triggerErrorWords(message);
  if (code !== "CONFIG_INVALID" || !message) return errorText(error);
  if (/would start itself without end/.test(message)) return t("triggers.error.circle");
  return /\bcron\b/.test(message) ? t("triggers.error.cron") : message;
}

function initTriggerForm() {
  for (const button of $("trigger-sources").children) button.addEventListener("click", () => setTriggerSource(button.dataset.source));
  for (const button of $("trigger-match").children) {
    button.addEventListener("click", () => {
      triggerForm.match = button.dataset.match;
      renderTriggerRules();
    });
  }
  $("triggers-add").addEventListener("click", addTrigger);
  $("trigger-workflow").addEventListener("change", ({ target }) => openTriggerDialog(target.value, null, triggerForm.opener, { choose: true, source: triggerForm.source }));
  $("trigger-add-rule").addEventListener("click", addTriggerRule);
  $("trigger-repeat").addEventListener("change", syncTriggerRepeat);
  $("trigger-sample").addEventListener("input", renderTriggerValues);
  $("trigger-project").addEventListener("change", () => renderTriggerAfter());
  for (const name of ["address", "server", "verifier"]) $(`trigger-${name}`).addEventListener("input", syncTriggerMail);
  $("trigger-form").addEventListener("submit", submitTriggerForm);
  $("trigger-try").addEventListener("click", tryTrigger);
  // What was tried is not what the form says anymore.
  for (const kind of ["input", "click"]) {
    $("trigger-form").addEventListener(kind, (event) => {
      if (kind === "click" && !event.target.closest(".choice-grid, .segmented, .trigger-rules, .trigger-values")) return;
      $("trigger-error").textContent = "";
      clearTriggerTrial();
    });
  }
  $("trigger-remove").addEventListener("click", removeTrigger);
  $("trigger-remove").addEventListener("blur", disarmTriggerRemoval);
  $("trigger-close").addEventListener("click", () => $("trigger-dialog").close());
  $("trigger-cancel").addEventListener("click", () => $("trigger-dialog").close());
  $("trigger-dialog").addEventListener("close", () => {
    const { opener } = triggerForm;
    triggerForm = null;
    $("trigger-password").value = "";
    clearTriggerTrial();
    // Saving draws the cards again, so the button that opened the form may be gone.
    const other = $("workflow-drawer").open ? $("workflow-map").querySelector('[data-trigger="new"]') : $("triggers-add");
    (opener.isConnected ? opener : other)?.focus();
  });
}
