"use strict";

// The role of a team member. The usual ones fill in the form with what they need and come with the
// workflow that gives them work. A role of your own is only a name that a step can ask for.

// roleLabel names a role in the language of the window. The configuration has the usual ones in English.
function roleLabel(role) {
  const key = GoWorkerLogic.standardRole(role);
  return key ? t(`onboarding.role.${key}`) : role;
}

// roleNote is the short line of a usual role, which the form proposes as its responsibility.
function roleNote(role) {
  return role === "custom" ? "" : t(`onboarding.role.${role}_desc`);
}

// showMemberRole puts the role of a member or of its copy in the form. Without one, it is the first
// usual role that the team lacks.
function showMemberRole(isNew, role) {
  const has = new Set(Object.values(currentConfig?.team ?? {}).map((member) => GoWorkerLogic.standardRole(member.role)));
  const missing = GoWorkerLogic.STANDARD_ROLES.find((key) => !has.has(key));
  teamDrawerState.filled = {};
  teamDrawerState.role = isNew && !role ? "" : GoWorkerLogic.standardRole(role) || "custom";
  $("member-role").value = role;
  if (isNew && !role) chooseMemberRole(missing ?? "implementer");
  else syncMemberRole();
}

// chooseMemberRole fills in what the role needs, except what the person wrote. A copy keeps what it copied.
function chooseMemberRole(role) {
  const { isNew, filled, source } = teamDrawerState;
  const before = teamDrawerState.role;
  teamDrawerState.role = role;
  const usual = role !== "custom";
  if (usual) $("member-role").value = GoWorkerLogic.roleName(role);
  else if (before && before !== "custom") $("member-role").value = "";
  const own = before && before !== "custom" ? roleNote(before) : "";
  const propose = (id, value) => {
    const field = $(id);
    if (field.value.trim() && field.value !== (filled[id] ?? own)) return;
    field.value = filled[id] = value;
  };
  propose("member-description", roleNote(role));
  if (isNew && !source) {
    propose("member-name", usual ? GoWorkerLogic.freeId(role, new Set(Object.keys(currentConfig?.team ?? {}))) : "");
    propose("member-tools", role === "coordinator" && teamSubmitTool() ? "task.submit" : "");
    if (usual) setRadioValue("access", ["implementer", "designer"].includes(role) ? "edit_and_run" : "read_only", "read_only");
    refreshDrawerChips();
  }
  syncMemberRole();
}

function syncMemberRole() {
  const { role, isNew, source } = teamDrawerState;
  for (const button of $("member-roles").children) button.setAttribute("aria-pressed", String(button.dataset.role === role));
  $("member-role-custom").hidden = role !== "custom";
  $("member-role-note").textContent = role === "custom" ? t("team.field.role_hint") : roleNote(role);
  // A copy with the role of its source brings no workflow by surprise.
  const workflow = isNew && role !== "custom" && $("member-role").value !== source?.member.role ? GoWorkerLogic.roleWorkflow(currentConfig, role, t) : null;
  $("member-workflow-row").hidden = !workflow;
  if (workflow) $("member-workflow-text").textContent = t("team.field.role_workflow", { workflow: workflow.id });
  syncSharedRole();
}

// copyRoleShare reads from the form whether a copy can share its role, or returns null for any other member.
function copyRoleShare() {
  if (!teamDrawerState?.source) return null;
  return GoWorkerLogic.sharedRole(currentConfig, {
    role: $("member-role").value.trim(),
    access: selectedRadioValue("access"),
    adapters: chosenProviders().map(({ adapter }) => adapter),
    tools: parseCommaList($("member-tools").value),
  });
}

// syncSharedRole says in the form who shares the role of a copy, or why the copy needs another one.
function syncSharedRole() {
  const share = copyRoleShare();
  const note = $("member-role-shared");
  const text = share?.names.length
    ? t(`team.field.role_shared.${share.problem || "free"}`, { names: joinNames(share.names), workflows: joinNames(share.workflows) })
    : "";
  note.className = share?.problem ? "cockpit-note tone-amber" : "cockpit-note";
  // The same words again would be read aloud again.
  if (note.textContent !== text) note.textContent = text;
}

function teamSubmitTool() {
  return currentConfig?.tools?.find(({ kind, name }) => kind === "hub" && name === "task.submit");
}

// withMemberWorkflow adds the workflow of the role, if the person left it chosen.
function withMemberWorkflow(config, memberName) {
  if ($("member-workflow-row").hidden || !$("member-workflow").checked) return config;
  const next = GoWorkerLogic.addRoleWorkflow(config, teamDrawerState.role, t);
  if (next !== config && teamDrawerState.role === "coordinator" && !teamSubmitTool()) {
    const profile = next.profiles[next.team[memberName].profile];
    profile.tools = [...new Set([...(profile.tools ?? []), "task.submit"])];
  }
  return next;
}

function initMemberRole() {
  for (const button of $("member-roles").children) button.addEventListener("click", () => {
    chooseMemberRole(button.dataset.role);
    if (button.dataset.role === "custom") $("member-role").focus();
  });
}
