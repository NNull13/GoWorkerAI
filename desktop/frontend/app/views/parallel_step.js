"use strict";

// A step whose branches work at the same time, each one with steps of its own. The steps after it read
// how the branches ended, and never what is inside one.

function newBranch(fields) {
  return { uid: nextEditorUid(), name: "", label: "", title: "", steps: [], folded: false, renaming: false, ...fields };
}

function newParallel() {
  return { name: "", branches: [newBranch(), newBranch()], goOn: false, outputFields: batchFields(batchResults, []) };
}

// parallelToEditor reads the branches of a parallel step of the configuration.
function parallelToEditor(step) {
  const branches = (step.branches ?? []).map(({ name = "", label = "", steps }) => newBranch({ name, label, title: label || GoWorkerLogic.inputLabel(name), steps: (steps ?? []).map(stepToEditorStep) }));
  return { ...newParallel(), name: decisionName(step.id), branches, goOn: step.on_failure === "continue" };
}

// parallelPayload writes a parallel step for applyWorkflowEdit.
function parallelPayload(step, stepPayload) {
  const names = GoWorkerLogic.pathNames(step.branches, "branch");
  return {
    id: step.id, originalId: step.originalId, type: "parallel",
    branches: step.branches.map((branch, index) => {
      const title = pathTitle(step, branch);
      return { name: names[index], label: title === GoWorkerLogic.inputLabel(names[index]) && title !== branch.label ? "" : title, steps: branch.steps.map(stepPayload) };
    }),
    on_failure: step.goOn ? "continue" : "stop",
  };
}

// renameParallel gives the step the ID that its name makes, and the steps that read it follow.
function renameParallel(step, name) {
  const old = step.id;
  renameDecision(step, name, "parallel");
  followStepId(old, step.id);
}

// parallelProblem says what a parallel step still needs, as {branch, text}, or null.
function parallelProblem(step) {
  if (step.branches.length < GoWorkerLogic.minBranches) return { branch: step.branches[0] ?? null, text: t("flow.branch.few") };
  const empty = step.branches.find(({ steps }) => !steps.length);
  return empty ? { branch: empty, text: t("flow.branch.empty", { branch: pathTitle(step, empty) }) } : null;
}

// parallelFields is the inside of the card of a parallel step.
function parallelFields(step, around) {
  const name = element("input", "decision-name");
  name.type = "text";
  name.maxLength = 60;
  name.autocomplete = "off";
  name.placeholder = stepKindLabel("parallel");
  name.value = step.name;
  name.oninput = () => renameParallel(step, name.value);
  name.onchange = () => renderEditorMap();

  const branches = element("div", "decision-paths");
  branches.append(...step.branches.map((branch) => branchCard(step, branch, around)));
  const add = flowButton("action-button add-step-btn add-branch", t("flow.branch.add"), () => addBranch(step));
  add.hidden = step.branches.length >= GoWorkerLogic.maxBranches;
  const fails = flowSelect(t("flow.parallel.fails"), [["stop", t("flow.parallel.fails.stop")], ["continue", t("flow.parallel.fails.continue")]], step.goOn ? "continue" : "stop", (value) => {
    step.goOn = value === "continue";
  });
  fails.className = "parallel-fails";
  return [
    element("p", "tool-hint", t("flow.parallel.about")), ...turnsNote(), flowField(t("flow.parallel.name"), name), branches, add,
    flowField(t("flow.parallel.fails"), fails), stepProblem("tool"),
    stepBlock("tool-step-out", t("tool_step.out"), t("flow.parallel.out_hint"), element("p", "tool-step-fields", step.outputFields.map((field) => field.name).join(", "))),
  ];
}

// turnsNote says that the branches will not run together, and where that changes.
function turnsNote() {
  const turns = GoWorkerLogic.takesTurns(currentConfig, workflowEditorState.projects);
  if (!turns) return [];
  const names = turns.projects.length ? tn("flow.parallel.turns.projects", { count: turns.projects.length, projects: joinNames(turns.projects) }) : "";
  return [element("p", "step-input-note parallel-turns", [turns.slots ? t("flow.parallel.turns.slots") : "", names].filter(Boolean).join(" "))];
}

function addBranch(step) {
  const branch = newBranch();
  step.branches.push(branch);
  workflowEditorState.open = branch.uid;
  renderEditorSteps();
  focusFlow(branch.uid, ".path-title");
  announceFlow(t("flow.branch.added", { branch: pathTitle(step, branch) }));
}

// branchCard draws a branch: its name and its steps.
function branchCard(step, branch, around) {
  const card = element("section", "decision-path parallel-branch");
  card.dataset.uid = branch.uid;
  const body = element("div", "decision-path-body");
  body.id = `path-body-${branch.uid}`;
  body.hidden = branch.folded;

  const toggle = flowButton("path-toggle", "", () => {
    branch.folded = !branch.folded;
    body.hidden = branch.folded;
    drawToggle();
  });
  toggle.id = `path-toggle-${branch.uid}`;
  toggle.setAttribute("aria-controls", body.id);
  const drawToggle = () => {
    toggle.setAttribute("aria-expanded", String(!branch.folded));
    const arrow = element("span", "", branch.folded ? "▸ " : "▾ ");
    arrow.setAttribute("aria-hidden", "true");
    const count = GoWorkerLogic.placedSteps(branch.steps).length;
    toggle.replaceChildren(arrow, element("span", "", pathTitle(step, branch)), element("small", "path-when", ` · ${count ? tn("workflows.steps_count", { count }) : t("flow.branch.no_steps")}`));
  };
  drawToggle();
  card.setAttribute("role", "group");
  card.setAttribute("aria-labelledby", toggle.id);
  const head = element("div", "decision-path-head");
  head.append(toggle, branchMenu(step, branch));

  if (branch.renaming || !branch.title) {
    body.append(flowField(t("flow.branch.name"), pathNameField(step, branch, () => {
      drawToggle();
      renderEditorMap();
    })));
  }
  body.append(...laneSteps(branch, [...around, { step, path: branch }]), reviewWarning((gap) => gap.path === branch), pathProblem(branch));
  card.append(head, body);
  return card;
}

// branchMenu is what a person can do with a branch, in the panel and in the graph.
function branchMenu(step, branch) {
  const index = step.branches.indexOf(branch);
  const move = (to) => () => {
    step.branches.splice(to, 0, ...step.branches.splice(index, 1));
    renderEditorSteps();
    focusFlow(branch.uid, "summary");
    announceFlow(t("flow.branch.moved", { branch: pathTitle(step, branch), n: to + 1, total: step.branches.length }));
  };
  return cardMenu(t("flow.path.menu", { path: pathTitle(step, branch) }), [
    [t("flow.path.rename"), () => {
      Object.assign(branch, { renaming: true, folded: false });
      workflowEditorState.open = branch.uid;
      renderEditorSteps();
      focusFlow(branch.uid, ".path-title");
    }],
    ...(index > 0 ? [[t("flow.branch.before"), move(index - 1)]] : []),
    ...(index < step.branches.length - 1 ? [[t("flow.branch.after"), move(index + 1)]] : []),
    [t("flow.branch.delete"), (opener) => deleteBranch(step, branch, opener), "is-danger"],
  ]);
}

// deleteBranch takes a branch away. The last two stay: with one, nothing runs at the same time.
function deleteBranch(step, branch, opener) {
  if (step.branches.length <= GoWorkerLogic.minBranches) {
    openFlowDialog({ title: t("flow.branch.delete_title", { branch: pathTitle(step, branch) }), text: t("flow.branch.few"), actions: [], stay: t("flow.branch.stay"), opener });
    return;
  }
  deletePath(step, branch, opener);
}
