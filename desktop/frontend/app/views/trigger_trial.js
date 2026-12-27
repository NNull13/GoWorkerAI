"use strict";

// What the source of a trigger has now: "Try it" in its form and "Run with…" in its card.

// "Try it" in the trigger form: what the trigger would do with the last commits,
// issues or mail, or its next times. It starts nothing and spends no tokens.

// trialRequest counts the trials of the open form, so a late answer is not shown.
let trialRequest = 0;

function clearTriggerTrial() {
  trialRequest++;
  $("trigger-trial").replaceChildren();
  const button = $("trigger-try");
  button.disabled = false;
  button.textContent = t("triggers.try");
}

async function tryTrigger() {
  const trigger = readTrigger();
  if (!trigger) return;
  if (triggerForm.draft && !workflowEditorState.steps.length) {
    $("trigger-error").textContent = t("triggers.error.no_steps");
    return;
  }
  clearTriggerTrial();
  const turn = trialRequest;
  const button = $("trigger-try");
  button.disabled = true;
  button.textContent = t("triggers.trying");
  const { draft, definition } = triggerForm;
  const password = trigger.source === "mail" ? $("trigger-password").value || draft?.password : "";
  try {
    const trial = await request("./triggers/try", post(JSON.stringify({ id: triggerForm.id ?? undefined, trigger, workflow: draft ? definition : undefined, password: password || undefined })));
    if (turn !== trialRequest) return;
    clearTriggerTrial();
    renderTriggerTrial(trigger.source, trial.items ?? []);
  } catch (error) {
    if (turn !== trialRequest) return;
    clearTriggerTrial();
    $("trigger-error").textContent = triggerErrorText(error);
  }
}

function renderTriggerTrial(source, items) {
  const starting = items.filter((item) => item.starts).length;
  const summary = !items.length ? t(`triggers.trial.none.${source}`)
    : source === "schedule" ? tn("triggers.trial.schedule", { count: items.length })
      : t("triggers.trial.summary", { count: starting, total: items.length });
  const list = element("ul", "trigger-trial-list");
  list.append(...items.map((item) => trialRow(item)));
  $("trigger-trial").replaceChildren(element("strong", "", summary), list, element("small", "", t("triggers.trial.note")));
  $("trigger-trial").scrollIntoView({ block: "nearest" });
}

// trialRow says what an item is and whether it starts a task. One that does opens to show the request.
// With a trigger, the person can start a task with it, unless it had one or may not start any.
function trialRow(item, trigger) {
  const row = element("li", `trigger-trial-item ${item.starts ? "tone-green" : "tone-neutral"}`);
  const date = item.at ? formatDate(item.at) : "";
  const head = element("span", "trigger-trial-head");
  const mark = element("span", "trigger-trial-mark", item.starts || item.task_id ? "✓" : "–");
  mark.setAttribute("aria-hidden", "true");
  head.append(mark, element("span", "trigger-trial-title", item.title || item.by || date));
  const does = item.task_id ? t("triggers.history.task", { task: item.task_id })
    : item.starts ? t("triggers.trial.starts") : t(`triggers.reason.${item.reason}`);
  const notes = [trigger && (item.starts || item.task_id) ? "" : does, item.title && item.by, (item.title || item.by) && date];
  const note = element("small", "trigger-trial-note", notes.filter(Boolean).join(" · "));
  if (!item.starts) {
    row.append(head, note);
    if (item.detail) row.append(element("small", "trigger-trial-note", item.detail));
    row.append(...trialActions(item, trigger));
    return row;
  }
  const details = element("details");
  const opener = element("summary");
  opener.append(head, note, element("span", "trigger-trial-show", t("triggers.trial.show")));
  const inputs = element("dl", "trigger-trial-inputs");
  for (const [name, value] of Object.entries(item.inputs ?? {})) inputs.append(element("dt", "", inputLabelText(name)), element("dd", "", String(value)));
  details.append(opener, inputs);
  row.append(details, ...trialActions(item, trigger));
  return row;
}

function trialActions(item, trigger) {
  if (!trigger) return [];
  if (item.task_id) {
    const open = element("button", "text-button", t("triggers.history.task", { task: item.task_id }));
    open.type = "button";
    open.onclick = () => openTask(item.task_id);
    return [open];
  }
  // The person may start one that does not meet the conditions, and nothing else that the trigger refuses.
  if (!item.starts && item.reason !== "conditions") return [];
  const start = element("button", "action-button", t("triggers.fire"));
  start.type = "button";
  start.disabled = trigger.paused;
  start.setAttribute("aria-label", t("triggers.fire_named", { text: item.title || item.by || item.item }));
  start.onclick = async ({ currentTarget }) => {
    const task = await triggerAction(trigger, "start", currentTarget, { item: item.item });
    if (task?.id) item.task_id = task.id;
    renderWorkflowTriggers();
  };
  return [start];
}

// triggerItems has, for each card with "Run with…" open, what its source has: {items} or {error}, or neither while it is read.
const triggerItems = new Map();

async function toggleTriggerItems(trigger) {
  if (triggerItems.delete(trigger.id)) return renderWorkflowTriggers();
  const panel = {};
  triggerItems.set(trigger.id, panel);
  openTriggerHistories.delete(trigger.id);
  renderWorkflowTriggers();
  try {
    panel.items = (await request("./triggers/try", post(JSON.stringify({ id: trigger.id })))).items ?? [];
  } catch (error) {
    panel.error = error;
  }
  if (triggerItems.get(trigger.id) === panel) renderWorkflowTriggers();
}

function triggerItemsNode(trigger) {
  const { items, error } = triggerItems.get(trigger.id);
  const node = element("div", "trigger-trial");
  node.setAttribute("role", "status");
  const text = error ? triggerErrorText(error) : !items ? t("triggers.items.reading")
    : items.length ? t("triggers.items.choose") : t(`triggers.trial.none.${trigger.source}`);
  node.append(element("strong", error ? "is-error" : "", text));
  if (!items?.length) return node;
  const list = element("ul", "trigger-trial-list");
  list.append(...items.map((item) => trialRow(item, trigger)));
  node.append(list);
  return node;
}
