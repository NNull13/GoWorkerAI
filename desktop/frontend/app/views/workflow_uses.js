"use strict";

// What uses a workflow: its new name goes everywhere, and it goes away only when no step needs it.

// nameTaken reports whether another workflow has the name.
function nameTaken(name, originalName) {
  return name !== originalName && Object.hasOwn(currentConfig?.workflows ?? {}, name);
}

// newWorkflowName is the name that a published workflow gets: the one that the person writes, once it
// can be its name.
function newWorkflowName({ name, originalName }) {
  const written = name.trim();
  return GoWorkerLogic.isValidManifestId(written) && !nameTaken(written, originalName) ? written : originalName;
}

// renamedConfig is the published configuration, with the workflow of the editor under its new name.
function renamedConfig() {
  const { isNew, originalName } = workflowEditorState;
  return isNew ? currentConfig : GoWorkerLogic.renameWorkflow(currentConfig, originalName, newWorkflowName(workflowEditorState));
}

// unfinishedText says what happens to the tasks of a workflow that is not there any more, or is "".
function unfinishedText(name) {
  const count = GoWorkerLogic.unfinishedOf(currentSnapshot.tasks, name).length;
  return count ? tn("workflows.uses.unfinished", { count }) : "";
}

// syncRename says what a new name changes, next to it.
function syncRename() {
  const { isNew, originalName } = workflowEditorState;
  const renamed = !isNew && newWorkflowName(workflowEditorState) !== originalName;
  $("workflow-name-note").textContent = renamed ? [t("workflows.rename.note"), unfinishedText(originalName)].filter(Boolean).join(" ") : "";
}

// askDeleteWorkflow lists what goes away with the workflow of the editor, or says which workflows still
// send work to it.
function askDeleteWorkflow() {
  const { originalName: name } = workflowEditorState;
  const opener = $("workflow-delete");
  const { senders, triggers, waiting, launches } = GoWorkerLogic.workflowUses(currentConfig, name);
  if (senders.length) {
    openFlowDialog({ title: t("workflows.delete.refused", { name }), text: tn("workflows.delete.senders", { count: senders.length, workflows: joinNames(senders) }), actions: [], stay: t("workflows.delete.close"), opener });
    return;
  }
  const members = GoWorkerLogic.launchHolders(currentConfig);
  const items = [
    ...triggers.map((id) => t("workflows.delete.trigger", { text: triggerText(id, currentConfig.triggers[id].source, currentConfig.triggers[id]) })),
    ...waiting.map((id) => t("workflows.delete.waiting", { workflow: currentConfig.triggers[id].target.workflow })),
    ...(launches && members.length ? [t("workflows.delete.launch", { names: joinNames(members) })] : []),
  ];
  openFlowDialog({
    title: t("workflows.delete.title", { name }),
    text: [unfinishedText(name), t(items.length ? "workflows.delete.with" : "workflows.delete.alone")].filter(Boolean).join(" "),
    items, actions: [["action-danger", t("workflows.delete.confirm"), () => void deleteWorkflow(name)]], opener,
  });
}

async function deleteWorkflow(name) {
  clearWorkflowDrawerErrors();
  const next = GoWorkerLogic.withoutWorkflow(currentConfig, name);
  const opener = $("workflow-delete");
  opener.disabled = true;
  await publishConfig(next, {
    opener,
    onPublished: async (response) => {
      await adoptConfig(response, next);
      $("workflow-drawer").close();
      setWorkflowsFeedback(t("workflows.delete.done", { name }), "green");
    },
    onError: (error) => handleWorkflowSaveError(error, name),
  });
  opener.disabled = false;
}

// syncLaunch offers to let the members who launch tasks launch the workflow, or the coordinator while
// nobody does. It gives {members, on, changed}, or null when there is nobody to offer it to. changed says
// that publishing gives the permission or takes it out.
function syncLaunch() {
  const { originalName, steps } = workflowEditorState;
  const members = GoWorkerLogic.workflowLaunchers(currentConfig, steps, originalName);
  $("workflow-launch-row").hidden = !members.length;
  $("workflow-launch-text").textContent = members.length ? tn("workflows.drawer.launch", { count: members.length, name: joinNames(members) }) : "";
  if (!members.length) return null;
  const on = $("workflow-launch").checked;
  return { members, on, changed: on !== GoWorkerLogic.launchable(currentConfig, originalName) };
}

// startLaunch leaves the box as the team has it. For the first workflow that someone can launch it is
// ticked: without it, nobody on the team launches anything.
function startLaunch() {
  $("workflow-launch").checked = !GoWorkerLogic.launchTool(currentConfig) || GoWorkerLogic.launchable(currentConfig, workflowEditorState.originalName);
}
