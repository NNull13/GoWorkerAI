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

// showMemberRole puts the role of a member in the form, or the first usual one that the team lacks.
function showMemberRole(isNew, role) {
  const has = new Set(Object.values(currentConfig?.team ?? {}).map((member) => GoWorkerLogic.standardRole(member.role)));
  const missing = GoWorkerLogic.STANDARD_ROLES.find((key) => !has.has(key));
  teamDrawerState.filled = {};
  teamDrawerState.role = isNew ? "" : GoWorkerLogic.standardRole(role) || "custom";
  $("member-role").value = role;
  if (isNew) chooseMemberRole(missing ?? "implementer");
  else syncMemberRole();
}

// chooseMemberRole fills in what the role needs, except what the person wrote.
function chooseMemberRole(role) {
  const { isNew, filled } = teamDrawerState;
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
  if (isNew) {
    propose("member-name", usual ? GoWorkerLogic.freeId(role, new Set(Object.keys(currentConfig?.team ?? {}))) : "");
    propose("member-tools", role === "coordinator" && teamSubmitTool() ? "task.submit" : "");
    if (usual) setRadioValue("access", ["implementer", "designer"].includes(role) ? "edit_and_run" : "read_only", "read_only");
    refreshDrawerChips();
  }
  syncMemberRole();
}

function syncMemberRole() {
  const { role, isNew } = teamDrawerState;
  for (const button of $("member-roles").children) button.setAttribute("aria-pressed", String(button.dataset.role === role));
  $("member-role-custom").hidden = role !== "custom";
  $("member-role-note").textContent = role === "custom" ? t("team.field.role_hint") : roleNote(role);
  const workflow = isNew && role !== "custom" && (role === "coordinator" || teamSubmitTool()?.workflows?.length)
    ? GoWorkerLogic.roleWorkflow(currentConfig, role) : null;
  $("member-workflow-row").hidden = !workflow;
  if (workflow) $("member-workflow-text").textContent = t("team.field.role_workflow", { workflow: workflow.id });
}

function teamSubmitTool() {
  return currentConfig?.tools?.find(({ kind, name }) => kind === "hub" && name === "task.submit");
}

// withMemberWorkflow adds the workflow of the role, if the person left it chosen.
function withMemberWorkflow(config, memberName) {
  if ($("member-workflow-row").hidden || !$("member-workflow").checked) return config;
  const next = GoWorkerLogic.addRoleWorkflow(config, teamDrawerState.role);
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
