"use strict";

// The triggers of the workflow that the editor has open. They are part of it until it is published:
// each one is a card before the start of the graph, and all are published with the steps.

// draftTriggers reads the published triggers of a workflow. A draft keeps what it fills in by the uid
// of each input, so a new name of an input does not lose it.
function draftTriggers(name, inputs) {
  return Object.entries(currentConfig?.triggers ?? {}).filter(([, { target }]) => target?.workflow === name)
    .map(([id, trigger]) => ({ uid: nextEditorUid(), id, trigger, fills: fillsByUid(trigger, inputs) }));
}

function fillsByUid(trigger, inputs) {
  const uids = new Map(inputs.map(({ uid, name }) => [name.trim(), uid]));
  return Object.fromEntries(Object.entries(trigger.target?.inputs ?? {}).map(([name, text]) => [uids.get(name) ?? "", text]));
}

// draftDefinition is a draft as the configuration writes it, for the workflow as it is in the editor.
function draftDefinition({ trigger, fills }, workflow) {
  const inputs = Object.fromEntries(workflowEditorState.inputs.filter(({ uid }) => fills[uid]).map(({ uid, name }) => [name.trim(), fills[uid]]));
  return { ...trigger, target: { ...trigger.target, workflow, inputs } };
}

// withDraftTriggers puts the triggers of the editor in a configuration and gives an ID to the new ones.
function withDraftTriggers(config, workflow) {
  const { triggers, originalName } = workflowEditorState;
  let next = config;
  for (const [id, { target }] of Object.entries(config.triggers ?? {})) {
    if (target?.workflow === originalName && !triggers.some((draft) => draft.id === id)) next = GoWorkerLogic.withTrigger(next, id, null);
  }
  for (const draft of triggers) {
    draft.publishAs = draft.id ?? GoWorkerLogic.newTriggerID(next.triggers, workflow, draft.trigger.source);
    next = GoWorkerLogic.withTrigger(next, draft.publishAs, draftDefinition(draft, workflow));
  }
  return next;
}

// editedWorkflow is the workflow of the editor as a trigger sees it: what it asks for and where it runs.
function editedWorkflow() {
  const payload = editorStateToEditPayload(workflowEditorState, true);
  const config = GoWorkerLogic.applyWorkflowEdit({ ...currentConfig, workflows: { ...currentConfig.workflows } }, payload);
  return { name: payload.name, definition: config.workflows[payload.name] };
}

function draftTriggerText({ id, trigger }) {
  return triggerText(id ?? "", trigger.source, trigger);
}

// openDraftTrigger opens the form of a trigger of the editor, or of a new one.
function openDraftTrigger(draft, opener) {
  if (!draft && !workflowEditorState.projects.length) return;
  let edited;
  try {
    edited = editedWorkflow();
  } catch (error) {
    $("workflow-drawer-error").hidden = false;
    $("workflow-drawer-error").textContent = error.message;
    return;
  }
  const trigger = draft && draftDefinition(draft, edited.name);
  showTriggerForm({ workflow: edited.name, definition: edited.definition, id: draft?.id ?? null, trigger: trigger ?? null, opener, draft: draft ?? {} });
}

// saveDraftTrigger keeps what the form says until the workflow is published.
function saveDraftTrigger(draft, trigger, password) {
  const { triggers, inputs } = workflowEditorState;
  changeTriggers(t(draft.uid ? "flow.trigger.changed" : "flow.trigger.added", { text: draftTriggerText({ id: draft.id, trigger }) }), () => {
    const next = { ...draft, uid: draft.uid ?? nextEditorUid(), id: draft.id ?? null, trigger, fills: fillsByUid(trigger, inputs), password: password || draft.password };
    workflowEditorState.triggers = draft.uid ? triggers.map((one) => (one.uid === draft.uid ? next : one)) : [...triggers, next];
  });
}

function removeDraftTrigger(uid) {
  const draft = workflowEditorState.triggers.find((one) => one.uid === uid);
  changeTriggers(t("triggers.removed", { text: draftTriggerText(draft) }), () => {
    workflowEditorState.triggers = workflowEditorState.triggers.filter((one) => one !== draft);
  });
}

function changeTriggers(text, change) {
  const before = workflowEditorState.triggers;
  change();
  renderEditorSteps();
  offerUndo(text, () => {
    workflowEditorState.triggers = before;
    renderEditorSteps();
  });
  announceFlow(text);
}

// validateDraftTriggers opens the first trigger that does not say what the workflow needs by now.
function validateDraftTriggers() {
  const { triggers, inputs, projects } = workflowEditorState;
  const bad = triggers.find(({ trigger, fills }) => trigger.source !== "fire"
    && (!projects.includes(trigger.project) || inputs.some(({ uid, required }) => required && !fills[uid]?.trim())));
  if (!bad) return true;
  openDraftTrigger(bad, $("workflow-drawer-publish"));
  $("trigger-error").textContent = t("flow.trigger.incomplete");
  return false;
}

// finishDraftTriggers does what is left once the triggers are published: it hands over the passwords
// of the mailboxes, and opens what another program needs to connect. It returns what went wrong.
async function finishDraftTriggers(drafts) {
  const problems = [];
  for (const { id, trigger, password, publishAs } of drafts) {
    if (trigger.source === "webhook" && !id) webhookPanels.set(publishAs, {});
    if (trigger.source !== "mail" || !password) continue;
    try {
      await request(`./triggers/${encodeURIComponent(publishAs)}/password`, post(JSON.stringify({ password })));
    } catch (error) {
      const message = error.payload?.message ?? "";
      problems.push(t("triggers.error.mail_kept", { error: mailErrorText(message) ?? (message || errorText(error)) }));
    }
  }
  if (drafts.length) await loadTriggers();
  return problems.join(" ");
}

// renderEditorTriggers lists in the panel of the start what starts the workflow.
function renderEditorTriggers() {
  const add = $("workflow-add-trigger");
  add.disabled = !workflowEditorState.projects.length;
  add.onclick = () => openDraftTrigger(null, add);
  $("workflow-triggers-list").replaceChildren(...workflowEditorState.triggers.map((draft) => {
    const text = draftTriggerText(draft);
    const item = element("li");
    const name = element("span", "trigger-name");
    name.append(icon(draft.trigger.source), text);
    const remove = flowButton("icon-close", "×", () => removeDraftTrigger(draft.uid));
    remove.setAttribute("aria-label", t("flow.trigger.remove", { text }));
    item.append(name);
    if (draft.trigger.source !== "fire") {
      const edit = flowButton("action-button", t("triggers.edit"), () => openDraftTrigger(draft, edit));
      edit.setAttribute("aria-label", t("triggers.edit_named", { text }));
      item.append(edit);
    }
    item.append(remove);
    return item;
  }));
}

// ---- In the graph --------------------------------------------------------------------

const triggerCard = { w: 200, h: 44, gap: 16, line: 40, more: 130 };

// graphTriggers draws a card for each trigger and one to add more, in a row above the start. The graph
// makes room for them: left and top are what it needs before the start, and right is where they end.
function graphTriggers(start) {
  const { triggers } = workflowEditorState;
  const { w, h, gap, line, more: small } = triggerCard;
  const wide = triggers.length * (w + gap) + small;
  const top = start.y - graphCard.h / 2 - line - h;
  const nodes = [], lines = [];
  let x = start.x - wide / 2;
  const add = (node, real) => {
    const own = real ? w : small;
    node.style.height = `${h}px`;
    nodes.push(place(node, x, top, own));
    lines.push([x + own / 2, real]);
    x += own + gap;
  };
  for (const draft of triggers) {
    const text = draftTriggerText(draft);
    const card = flowButton("graph-node graph-trigger", "", () => {
      if (draft.trigger.source === "fire") openStep("start");
      else openDraftTrigger(draft, card);
    });
    card.dataset.trigger = draft.uid;
    card.title = text;
    const disc = element("span", "flow-disc");
    disc.append(icon(draft.trigger.source));
    card.append(disc, element("span", "graph-trigger-text", text));
    card.setAttribute("aria-keyshortcuts", "Delete");
    card.onkeydown = (event) => {
      if (event.key !== "Delete" && event.key !== "Backspace") return;
      event.preventDefault();
      removeDraftTrigger(draft.uid);
    };
    add(card, true);
  }
  const more = flowButton("graph-node graph-trigger is-new", t("triggers.add"), () => openDraftTrigger(null, more));
  more.dataset.trigger = "new";
  more.disabled = !workflowEditorState.projects.length;
  add(more, false);
  const from = top + h, to = start.y - graphCard.h / 2;
  const paths = lines.map(([at, real]) => svgNode("path", {
    d: `M${at} ${from}C${at} ${(from + to) / 2} ${start.x} ${(from + to) / 2} ${start.x} ${to}`, class: `flow-edge${real ? "" : " is-open"}`,
  }));
  return { nodes, paths, left: 6 + wide / 2 - start.x, top: 6 - top, right: start.x + wide / 2 + 6 };
}
