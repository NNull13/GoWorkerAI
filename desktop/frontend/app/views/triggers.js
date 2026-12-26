"use strict";

// Triggers in the Workflows tab: each card names what starts its workflow, and a
// list below the cards watches, pauses and runs all the triggers.

let currentTriggers = null;
let triggersRequest = null;
const triggerActionsPending = new Set();
// The triggers whose history is open. The cards are drawn again with each change.
const openTriggerHistories = new Set();

const originGlyphs = { operator: "●", agent: "↳", workflow: "⇉", token: "⇢", recovery: "↺", trigger: "⏱" };

async function loadTriggers() {
  if (triggersRequest) return triggersRequest;
  triggersRequest = (async () => {
    try {
      currentTriggers = await request("./triggers");
      if (currentTriggers.some(({ source }) => source === "webhook")) await loadWebhooks();
    } catch {
      // Keep the last list; the cards say "By hand" when none is known.
    } finally {
      triggersRequest = null;
    }
    if (activeTab === "workflows") renderWorkflowTriggers();
  })();
  return triggersRequest;
}

// taskOriginNode names who started a task, with a shape for each kind.
function taskOriginNode(task) {
  const origin = GoWorkerLogic.taskOrigin(task.source);
  const node = element("span", `task-origin origin-${origin.kind}`);
  const glyph = element("span", "task-origin-glyph", originGlyphs[origin.kind]);
  glyph.setAttribute("aria-hidden", "true");
  node.append(glyph, t(`origin.${origin.kind}`, { trigger: origin.trigger ?? "", token: origin.token ?? "" }));
  return node;
}

const weekdayName = (day) => dateFormatter({ weekday: "long", timeZone: "UTC" }).format(new Date(Date.UTC(2026, 1, 1 + Number(day))));

// triggerText says in plain words what starts a trigger.
function triggerText(id, source, config) {
  if (source === "git") return t("triggers.when.git", { branch: config?.branch ?? id });
  if (source === "github") return t("triggers.when.github", { label: config?.label ?? id, repository: config?.repository ?? "GitHub" });
  if (source === "pull_request") return t("triggers.when.pull_request", { branch: config?.branch ?? id, repository: config?.repository ?? "GitHub" });
  if (source === "workflow") return t(`triggers.when.workflow.${config?.outcome ?? "succeeded"}`, { workflow: config?.after ?? id });
  if (source === "mail") return t("triggers.when.mail", { address: config?.mail?.address ?? id });
  if (source === "webhook") return t("triggers.when.webhook");
  if (source !== "schedule" || !config) return t(source === "fire" ? "triggers.when.fire" : "triggers.when.schedule", { id });
  const choice = GoWorkerLogic.readCron(config.cron);
  const text = t(`triggers.when.${choice.repeat}`, { ...choice, weekday: weekdayName(choice.weekday) });
  return config.timezone === localTimezone() || choice.repeat === "hourly" ? text : `${text} (${config.timezone})`;
}

function localTimezone() {
  return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
}

function triggerStateText(trigger) {
  if (trigger.paused) return t("triggers.state.paused");
  if (trigger.last_error) return t("triggers.state.error", { error: triggerErrorWords(trigger.last_error) });
  if (trigger.deferred) return t(`triggers.state.${trigger.deferred}`);
  if (trigger.source === "webhook" && currentWebhooks && !currentWebhooks.reach) return t("webhooks.off");
  if (trigger.source === "webhook" && currentWebhooks?.error) return t("webhooks.state.error", { error: currentWebhooks.error });
  if (trigger.next_at) return t("triggers.state.next_at", { time: formatDate(trigger.next_at) });
  const last = GoWorkerLogic.triggerLastEvent(trigger);
  // A source that could not be read and answers again is ready.
  const recovered = last?.kind === "trigger_error" && /^source polling failed/.test(last.data?.reason ?? "");
  if (last?.at && !recovered && has(`triggers.event.${last.kind}`)) {
    const skips = { conditions: "autonomy.skip.conditions", sender_not_verified: "autonomy.skip.sender_not_verified", own_chain: "autonomy.skip.own_chain" };
    const skip = last.kind === "trigger_skipped" ? skips[last.data?.reason] : null;
    return t("triggers.state.last", { event: t(skip ?? `triggers.event.${last.kind}`), time: formatDate(last.at) });
  }
  return t("triggers.state.ready");
}

// mailErrorText puts in words the two errors of a mailbox that the person can fix.
function mailErrorText(message) {
  if (/refused the address or the password/.test(message)) return t("triggers.error.mail_login");
  return /has no password yet/.test(message) ? t("triggers.error.mail_password") : null;
}

// triggerErrorWords says why a trigger fails, in the words of the window when it has them.
function triggerErrorWords(message) {
  const cause = message.replace(/^source polling failed: /, "");
  if (/\bgh (is not installed|api failed)/.test(cause)) return t("triggers.error.github");
  if (/github resource not found/.test(cause)) return t("triggers.error.repository");
  const branch = /^branch (.+) does not exist$/.exec(cause)?.[1];
  if (branch) return t("triggers.error.branch", { branch });
  return mailErrorText(cause) ?? reasonText(cause);
}

// editWorkflowTrigger opens the owner and selects the published trigger in its graph.
function editWorkflowTrigger(workflow, id, opener) {
  if (!currentConfig?.workflows?.[workflow] || currentConfig.triggers?.[id]?.target?.workflow !== workflow) return;
  openWorkflowEditor(workflow, null, opener);
  const draft = workflowEditorState.triggers.find((item) => item.id === id);
  if (!draft) return;
  const card = $("workflow-map").querySelector(`[data-trigger="${draft.uid}"]`);
  openDraftTrigger(draft, card ?? $("workflow-add-trigger"));
}

// showTrigger opens a trigger from another tab.
async function showTrigger(workflow, id) {
  setTab("workflows");
  await loadWorkflows();
  editWorkflowTrigger(workflow, id, $("tab-workflows"));
}

async function triggerAction(trigger, action, button, body) {
  const key = `${trigger.id}/${action}`;
  if (triggerActionsPending.has(key)) return;
  triggerActionsPending.add(key);
  button.disabled = true;
  const messages = {
    pause: t("triggers.paused_feedback", { id: trigger.id }),
    resume: t("triggers.resumed_feedback", { id: trigger.id }),
    fire: t("triggers.fired_feedback", { id: trigger.id }),
    start: t("triggers.fired_feedback", { id: trigger.id }),
  };
  try {
    const result = await request(`./triggers/${encodeURIComponent(trigger.id)}/${action}`, post(body && JSON.stringify(body)));
    const started = result?.deduplicated ? "triggers.started_before" : "triggers.fired_task";
    setWorkflowsFeedback(result?.id ? t(started, { id: trigger.id, task: result.id }) : messages[action]);
    return result;
  } catch (error) {
    setWorkflowsFeedback(errorText(error), "red");
  } finally {
    triggerActionsPending.delete(key);
    await loadTriggers();
  }
}

// triggerHistoryNode says what the trigger did with each item, and why.
function triggerHistoryNode(trigger) {
  const list = element("ul", "trigger-history");
  const entries = GoWorkerLogic.triggerHistory(trigger);
  if (!entries.length) list.append(element("li", "", t("triggers.history.empty")));
  for (const entry of entries) {
    const row = element("li");
    const words = {
      trigger_skipped: () => (entry.skipKey ? t(entry.skipKey) : entry.reason),
      trigger_error: () => triggerErrorWords(entry.reason),
      trigger_resumed: () => t(entry.reason === "recovered" ? "triggers.history.recovered" : "triggers.event.trigger_resumed"),
      rail_blocked_admission: () => t("triggers.reason.paths_deny"),
    }[entry.kind] ?? (() => t(`triggers.event.${entry.kind}`));
    const text = element("span", `trigger-history-text${entry.kind === "trigger_error" ? " is-error" : ""}`);
    if (entry.title) text.append(element("strong", "", entry.title), " ");
    if (entry.taskId) {
      const open = element("button", "text-button", t("triggers.history.task", { task: entry.taskId }));
      open.type = "button";
      open.onclick = () => openTask(entry.taskId);
      text.append(open);
    } else {
      text.append(words(), entry.count > 1 ? ` (${t("triggers.history.times", { count: entry.count })})` : "");
    }
    row.append(text, element("time", "", formatDate(entry.at)));
    list.append(row);
  }
  return list;
}

// cardTriggersNode names on the card of a workflow what starts it. Each one opens its form.
function cardTriggersNode(workflow) {
  const node = element("div", "card-triggers");
  node.dataset.workflow = workflow;
  const triggers = GoWorkerLogic.workflowTriggers(currentTriggers, workflow);
  if (!triggers.length) node.append(element("span", "card-trigger is-manual", t("triggers.manual")));
  for (const { id, source, paused, last_error: failure } of triggers) {
    const config = currentConfig?.triggers?.[id];
    const text = triggerText(id, source, config);
    const state = paused ? t("triggers.state.paused") : failure ? t("triggers.line.failing") : "";
    const editable = source !== "fire" && config;
    const chip = editable ? flowButton("card-trigger", "", () => openTriggerDialog(workflow, id, chip)) : element("span", "card-trigger");
    if (state) chip.classList.add(paused ? "is-paused" : "has-error");
    chip.append(icon(source), element("span", "", text));
    if (state) chip.append(element("small", "", state));
    chip.title = text;
    if (editable) chip.setAttribute("aria-label", [t("triggers.edit_named", { text }), state].filter(Boolean).join(". "));
    node.append(chip);
  }
  return node;
}

// triggerItem is a trigger in the list: when it starts, which workflow, how it is, and what to do with it.
function triggerItem(trigger) {
  const { workflow } = trigger;
  const config = currentConfig?.triggers?.[trigger.id];
  const text = triggerText(trigger.id, trigger.source, config);
  const item = element("li", `workflow-start${trigger.paused ? " is-paused" : ""}${trigger.last_error ? " has-error" : ""}`);
  const head = element("span", "workflow-start-name");
  head.append(icon(trigger.source), element("strong", "", text), element("span", "workflow-start-target", `→ ${workflow}`));
  const rules = config?.conditions?.rules?.length ?? 0;
  const state = element("span", "workflow-start-state", [rules && tn("triggers.rules", { count: rules }), triggerStateText(trigger)].filter(Boolean).join(" · "));
  const actions = element("span", "workflow-start-actions");
  const toggle = element("button", "action-button", t(trigger.paused ? "triggers.resume" : "triggers.pause"));
  toggle.type = "button";
  toggle.setAttribute("aria-label", t(trigger.paused ? "triggers.resume_named" : "triggers.pause_named", { text }));
  toggle.onclick = () => triggerAction(trigger, trigger.paused ? "resume" : "pause", toggle);
  const opened = openTriggerHistories.has(trigger.id);
  const history = element("button", "action-button", t("triggers.history"));
  history.type = "button";
  history.setAttribute("aria-label", t("triggers.history_named", { text }));
  history.setAttribute("aria-expanded", String(opened));
  history.onclick = () => {
    if (opened) openTriggerHistories.delete(trigger.id);
    else openTriggerHistories.add(trigger.id);
    triggerItems.delete(trigger.id);
    webhookPanels.delete(trigger.id);
    renderWorkflowTriggers();
  };
  // A schedule or a request starts at once; any other source, with an item that the person chooses.
  const chooses = trigger.source !== "schedule" && trigger.source !== "fire";
  const run = element("button", "action-button", t(chooses ? "triggers.start_with" : "triggers.fire"));
  run.type = "button";
  run.disabled = trigger.paused;
  run.setAttribute("aria-label", t(chooses ? "triggers.start_with_named" : "triggers.fire_named", { text }));
  if (chooses) run.setAttribute("aria-expanded", String(triggerItems.has(trigger.id)));
  run.onclick = () => {
    if (chooses) toggleTriggerItems(trigger);
    else if (trigger.source === "fire") void triggerAction(trigger, "fire", run);
    else void triggerAction(trigger, "start", run, {});
  };
  // Only the other program can start this one.
  if (trigger.source === "webhook") {
    run.textContent = t("webhooks.connect");
    run.disabled = false;
    run.setAttribute("aria-label", t("webhooks.connect_named", { id: trigger.id }));
    run.setAttribute("aria-expanded", String(webhookPanels.has(trigger.id)));
    run.onclick = () => toggleWebhookPanel(trigger);
  }
  actions.append(run, history, toggle);
  if (trigger.source !== "fire" && config) {
    const edit = element("button", "action-button", t("triggers.edit"));
    edit.type = "button";
    edit.setAttribute("aria-label", t("triggers.edit_named", { text }));
    edit.onclick = () => editWorkflowTrigger(workflow, trigger.id, edit);
    actions.append(edit);
  }
  item.append(head, state, actions);
  if (opened) item.append(triggerHistoryNode(trigger));
  if (triggerItems.has(trigger.id)) item.append(triggerItemsNode(trigger));
  if (webhookPanels.has(trigger.id)) item.append(webhookPanelNode(trigger));
  return item;
}

// renderWorkflowTriggers redraws the triggers without rebuilding the cards.
function renderWorkflowTriggers() {
  const label = document.activeElement?.closest(".card-triggers, #triggers-list") ? document.activeElement.getAttribute("aria-label") : null;
  for (const node of document.querySelectorAll(".card-triggers")) node.replaceWith(cardTriggersNode(node.dataset.workflow));
  const triggers = (currentTriggers ?? []).filter(({ workflow }) => currentConfig?.workflows?.[workflow])
    .sort((a, b) => a.workflow.localeCompare(b.workflow) || a.id.localeCompare(b.id));
  $("triggers-section").hidden = !Object.values(currentConfig?.workflows ?? {}).some(({ projects }) => projects?.length);
  $("triggers-empty").hidden = triggers.length > 0;
  $("triggers-list").replaceChildren(...triggers.map(triggerItem));
  if (label) $("panel-workflows").querySelector(`[aria-label="${CSS.escape(label)}"]`)?.focus({ preventScroll: true });
}
