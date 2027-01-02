"use strict";

let onboardingStep = 1;
let onboardingStart = "sample";
// What a person can add to the ready workflows starts without a tick.
const onboardingExcludedWorkflows = new Set(GoWorkerLogic.extraStarters);
// The folders that the person chose.
let onboardingPicker = null;
let onboardingProviders = null;
let onboardingProvidersError = null;
let onboardingProvidersLoading = false;
let onboardingPublishing = false;
// The team so far; null is the recommended one. A member without a provider follows the proposal.
let onboardingMembers = null;

function clearOnboardingErrors() {
  onboardingPicker.refuse("");
  $("onboarding-error").hidden = true;
  $("onboarding-error").textContent = "";
}

// onboardingTeam lists the members with their providers and their place in the list that the person
// edits.
function onboardingTeam() {
  const members = onboardingMembers ?? GoWorkerLogic.recommendedTeam();
  return GoWorkerLogic.proposeTeam(GoWorkerLogic.providerChoices(onboardingProviders), members)
    .map((member, index) => ({ ...member, index }));
}

function changeOnboardingTeam(change) {
  onboardingMembers = change(structuredClone(onboardingMembers ?? GoWorkerLogic.recommendedTeam()));
  renderOnboardingTeam();
}

function onboardingMemberRow(member, team, choices) {
  const name = t(`onboarding.role.${member.role}`);
  const row = element("li", "onboarding-member");
  const tool = element("select");
  tool.id = `onboarding-member-${member.index}`;
  tool.setAttribute("aria-label", t("onboarding.tool_label", { role: name }));
  const providers = GoWorkerLogic.starterProviders(choices, member.role);
  tool.append(...providers.map((id) => option(id, onboardingProviderName(id))));
  // With two or more, they can also share the work, the current one first.
  const first = member.provider === "fake" ? providers[0] : member.provider;
  const sharing = [first, ...providers.filter((id) => ![first, "fake"].includes(id))];
  if (sharing.length > 1) {
    const names = sharing.map(onboardingProviderName);
    tool.append(option(`${first}/rotate`, t("team.provider.in_turns", { names: joinNames(names) })),
      option(`${first}/fallback`, t("onboarding.by_priority", { names: names.join(" → ") })));
  }
  tool.value = member.share ? `${member.provider}/${member.share}` : member.provider;
  tool.addEventListener("change", () => {
    const [provider, share] = tool.value.split("/");
    changeOnboardingTeam((members) => members.with(member.index, { role: member.role, provider, share }));
    $(tool.id).focus();
  });
  const words = element("div", "onboarding-member-words");
  words.append(element("strong", "", name), element("small", "", t(`onboarding.role.${member.role}_${member.role === "coordinator" && member.provider === "fake" ? "off" : "desc"}`)));
  row.append(words, tool);
  if (GoWorkerLogic.canRemoveMember(team, team.indexOf(member))) {
    const remove = element("button", "icon-close", "×");
    remove.type = "button";
    remove.setAttribute("aria-label", t("onboarding.remove_member", { role: name }));
    remove.addEventListener("click", () => {
      changeOnboardingTeam((members) => members.toSpliced(member.index, 1));
      $("onboarding-add").querySelector("button")?.focus();
    });
    row.append(remove);
  }
  return row;
}

function renderOnboardingMembers(team, choices) {
  $("onboarding-members").replaceChildren(...team.map((member) => onboardingMemberRow(member, team, choices)));
  $("onboarding-add").replaceChildren(...GoWorkerLogic.addableRoles(team).map((role) => {
    const name = t(`onboarding.role.${role}`);
    const add = element("button", "action-button", t("onboarding.add_member", { role: name }));
    add.type = "button";
    add.setAttribute("aria-label", t("onboarding.add_label", { role: name }));
    add.addEventListener("click", () => {
      changeOnboardingTeam((members) => [...members, { role }]);
      $(`onboarding-member-${onboardingMembers.length - 1}`).focus();
    });
    return add;
  }));
  $("onboarding-recommended").hidden = !onboardingMembers;
  const hints = [t("onboarding.parallel", { count: team.length })];
  if (!team.some(({ role }) => role === "reviewer")) hints.unshift(t("onboarding.no_reviewer"));
  $("onboarding-parallel").textContent = hints.join(" ");
}

function onboardingProviderName(id) {
  return id === "fake" ? t("onboarding.simulated") : t(`team.provider.${id}`);
}

function renderOnboardingWorkflows(team) {
  const { workflows } = GoWorkerLogic.starterManifest({ projects: onboardingPicker.projects(), members: team, excluded: new Set(), say: t });
  const list = $("onboarding-workflows");
  const focused = document.activeElement?.id;
  list.replaceChildren(...Object.keys(workflows).map((id) => {
    const item = element("li");
    const input = element("input");
    input.type = "checkbox";
    input.id = `onboarding-workflow-${id}`;
    input.disabled = id === "implement";
    input.checked = input.disabled || !onboardingExcludedWorkflows.has(id);
    input.addEventListener("change", () => {
      if (input.checked) onboardingExcludedWorkflows.delete(id);
      else onboardingExcludedWorkflows.add(id);
    });
    const label = element("label");
    label.htmlFor = input.id;
    label.append(element("strong", "", t(`onboarding.workflow.${id}`)), element("small", "", t(`onboarding.workflow.${id}_desc`)));
    item.append(input, label);
    return item;
  }));
  if (focused?.startsWith("onboarding-workflow-")) document.getElementById(focused)?.focus();
}

function onboardingCopy({ id, command }) {
  const button = element("button", "text-button", t("onboarding.provider.copy"));
  button.type = "button";
  button.setAttribute("aria-label", t("onboarding.provider.copy_label", { tool: onboardingProviderName(id) }));
  button.addEventListener("click", () => void copyText(command, button));
  return button;
}

function renderOnboardingTeam() {
  const empty = onboardingStart === "empty";
  $("onboarding-sample-details").hidden = empty;
  renderOnboardingPublish();
  if (empty || onboardingStep !== 2) return;

  const choices = GoWorkerLogic.providerChoices(onboardingProviders);
  const list = $("onboarding-providers");
  if (onboardingProvidersLoading) {
    list.replaceChildren(element("li", "", t("onboarding.providers_checking")));
  } else if (onboardingProvidersError) {
    list.replaceChildren(element("li", "tone-red", t("onboarding.providers_failed", { detail: errorText(onboardingProvidersError) })));
  } else {
    const ready = choices.length > 1 && choices.every(({ state }) => state === "ready");
    const tones = { ready: "tone-green", unchecked: "tone-amber", signed_out: "tone-amber" };
    list.replaceChildren(...(ready ? [element("li", "tone-green", t("onboarding.providers_ready", { tools: joinNames(choices.map(({ id }) => onboardingProviderName(id))) }))] : choices.map((choice) => {
      const item = element("li", tones[choice.state] ?? "");
      item.append(element("strong", "", onboardingProviderName(choice.id)), element("span", "", t(`onboarding.provider.${choice.state}`)));
      if (choice.command) item.append(element("code", "", choice.command), onboardingCopy(choice));
      return item;
    })));
  }

  $("onboarding-providers-next").hidden = onboardingProvidersLoading || Boolean(onboardingProvidersError) || GoWorkerLogic.usableProviders(choices).length > 0;

  const team = onboardingTeam();
  renderOnboardingMembers(team, choices);
  renderOnboardingWorkflows(team);
  const trial = $("onboarding-trial");
  trial.hidden = onboardingProvidersLoading || team.some(({ provider }) => provider !== "fake");
  trial.textContent = t(GoWorkerLogic.usableProviders(choices).length === 0 ? "onboarding.trial_no_tools" : "onboarding.trial");
  renderOnboardingMap();
}

// renderOnboardingMap shows the way of every change, with who does each step once the person chose.
function renderOnboardingMap() {
  if (onboardingStep === 2 && onboardingStart === "empty") return;
  const team = onboardingStep === 2 && !onboardingProvidersLoading ? onboardingTeam() : null;
  const tools = (role) => [...new Set((team ?? []).filter((member) => member.role === role).flatMap(({ provider, partners = [] }) => [provider, ...partners].map(onboardingProviderName)))].join(", ");
  const projects = onboardingPicker?.projects() ?? [];
  const commands = [...new Set(projects.map(({ check }) => GoWorkerLogic.commandText(check)).filter(Boolean))];
  const steps = [
    { id: "implementer", type: "agent", name: t("onboarding.role.implementer"), by: tools("implementer") },
    // Until a folder is known, its tests are part of the promise. Each project has its own.
    ...(commands.length || !projects.length ? [{ id: "check", type: "check", name: t("onboarding.map.tests"), by: commands.length === 1 ? commands[0] : "" }] : []),
    ...(!team || tools("reviewer") ? [{ id: "reviewer", type: "agent", name: t("onboarding.role.reviewer"), by: tools("reviewer") }] : []),
    { id: "approval", type: "approval", name: t("onboarding.map.you"), by: t("onboarding.map.decide") },
  ];
  $(onboardingStep === 1 ? "onboarding-map" : "onboarding-sample-map").replaceChildren(flowMap(steps, {
    label: steps.map(({ name, by }) => [name, by].filter(Boolean).join(": ")).join(", "),
    name: (step) => [step.name, step.by ?? ""], pathText: pathName,
  }));
}

function renderOnboardingPublish() {
  const button = $("onboarding-publish");
  button.disabled = onboardingStep === 2 && (onboardingPublishing || (onboardingStart === "sample" && onboardingProvidersLoading));
  for (const start of ["sample", "empty"]) $(`onboarding-${start}`).disabled = onboardingPublishing;
  $("onboarding-sample-details").inert = onboardingPublishing;
  button.textContent = t(onboardingPublishing ? "onboarding.publishing" : "onboarding.publish");
  $("onboarding-back").disabled = onboardingPublishing;
}

async function loadOnboardingProviders(refresh) {
  if (onboardingProvidersLoading) return;
  onboardingProvidersLoading = true;
  onboardingProvidersError = null;
  renderOnboardingTeam();
  try {
    onboardingProviders = await request(refresh ? "./providers?refresh=1" : "./providers");
  } catch (error) {
    onboardingProviders = null;
    onboardingProvidersError = error;
  }
  onboardingProvidersLoading = false;
  renderOnboardingTeam();
}

function renderOnboardingHeading() {
  $("onboarding-kicker").textContent = t("onboarding.step_kicker", { step: onboardingStep });
  const projects = onboardingPicker.projects();
  $("onboarding-title").textContent = onboardingStep === 1 ? t("onboarding.title")
    : projects.length ? t("onboarding.team_title", { project: joinNames(projects.map(({ name }) => name)) }) : t("onboarding.team_title_no_project");
  $("onboarding-subtitle").textContent = t(onboardingStep === 1 ? "onboarding.subtitle" : "onboarding.team_subtitle");
  renderOnboardingMap();
}

function setOnboardingStep(step) {
  onboardingStep = step;
  $("onboarding-step-1").hidden = step !== 1;
  $("onboarding-step-2").hidden = step !== 2;
  renderOnboardingHeading();
  renderOnboardingPublish();
}

function renderOnboarding() {
  const card = $("onboarding-card");
  if (!card) return;
  const needsProject = Boolean(currentConfig) && !Object.keys(currentConfig.projects ?? {}).length;
  for (const notice of document.querySelectorAll("[data-project-notice]")) notice.hidden = !needsProject;
  if (!homeConfigChecked || currentConfig !== null) {
    card.hidden = true;
    onboardingStep = 1;
    return;
  }
  const wasHidden = card.hidden;
  card.hidden = false;
  if (wasHidden) {
    onboardingStart = "sample";
    $("onboarding-sample").checked = true;
    onboardingMembers = null;
    onboardingExcludedWorkflows.clear();
    for (const id of GoWorkerLogic.extraStarters) onboardingExcludedWorkflows.add(id);
    onboardingProviders = null;
    onboardingProvidersError = null;
    onboardingPicker.clear();
    setOnboardingStep(1);
  }
}

async function advanceOnboardingStep(withoutProject = false) {
  clearOnboardingErrors();
  if (!withoutProject && !await onboardingPicker.settle()) {
    onboardingPicker.focus();
    return;
  }
  if (!withoutProject && !onboardingPicker.projects().length) {
    onboardingPicker.refuse(t("onboarding.root_required"));
    onboardingPicker.focus();
    return;
  }
  if (withoutProject) onboardingPicker.clear();
  setOnboardingStep(2);
  renderOnboardingTeam();
  $(`onboarding-${onboardingStart}`).focus();
  if (onboardingStart === "sample") await loadOnboardingProviders(false);
}

function handleOnboardingError(error) {
  const code = error instanceof RequestError ? error.payload?.code : "";
  if (code === "REVISION_CONFLICT") {
    void checkHomeConfig(true);
    loadSnapshot().then(renderSnapshot).catch(() => {});
    return;
  }
  const banner = $("onboarding-error");
  if (code === "CONFIG_INVALID") {
    const path = error.payload?.path ?? "";
    const detail = GoWorkerLogic.configReason(error.payload) || t("errors.CONFIG_INVALID");
    if (onboardingPicker.fail(path, detail, () => setOnboardingStep(1))) return;
    banner.hidden = false;
    banner.textContent = path ? `${t("submit.at", { path })}: ${detail}` : detail;
    banner.focus();
    return;
  }
  banner.hidden = false;
  banner.textContent = errorText(error);
  banner.focus();
}

async function finishOnboardingPublish(response, manifest, start) {
  currentConfigRevision = response?.revision ?? "";
  currentConfig = response?.config !== undefined ? response.config : manifest;
  homeConfigChecked = true;
  renderOnboarding();
  try {
    renderSnapshot(await loadSnapshot());
  } catch {
    // Feed loop will refresh snapshot if busy.
  }
  if (start === "empty" || !Object.keys(manifest.projects ?? {}).length) {
    setTab("team");
    $("tab-team").focus();
    return;
  }
  const names = Object.keys(manifest.projects);
  setFeedback(t(names.length > 1 ? "onboarding.done_many" : "onboarding.done", { project: joinNames(names) }), "green");
  // The roster read before publishing is empty; New task needs the coordinator.
  await loadRoster();
  await openNewTask("implement");
}

async function submitOnboardingForm(event) {
  event.preventDefault();
  if (onboardingStep === 1) {
    await advanceOnboardingStep();
    return;
  }

  const start = onboardingStart;
  if (onboardingPublishing || (start === "sample" && onboardingProvidersLoading)) return;
  clearOnboardingErrors();

  onboardingPublishing = true;
  renderOnboardingPublish();
  try {
    const manifest = GoWorkerLogic.starterManifest({
      projects: onboardingPicker.projects(),
      members: start === "sample" ? onboardingTeam() : [],
      start,
      excluded: onboardingExcludedWorkflows,
      say: t,
    });
    const response = await request("./config", post(JSON.stringify({
      expected: "none",
      config: manifest,
      confirm: true,
    })));
    await finishOnboardingPublish(response, manifest, start);
  } catch (error) {
    handleOnboardingError(error);
  } finally {
    onboardingPublishing = false;
    renderOnboardingPublish();
  }
}

function refreshOnboardingLanguage() {
  if (!$("onboarding-card") || $("onboarding-card").hidden) return;
  clearOnboardingErrors();
  onboardingPicker.render();
  renderOnboardingHeading();
  renderOnboardingTeam();
}

function initOnboardingView() {
  onboardingPicker = projectPicker("onboarding", { changed: renderOnboardingMap });

  $("onboarding-skip-project").addEventListener("click", () => void advanceOnboardingStep(true));
  $("onboarding-next").addEventListener("click", () => void advanceOnboardingStep());
  $("onboarding-back").addEventListener("click", () => {
    clearOnboardingErrors();
    setOnboardingStep(1);
    onboardingPicker.focus();
  });
  for (const start of ["sample", "empty"]) {
    $(`onboarding-${start}`).addEventListener("change", () => {
      onboardingStart = start;
      clearOnboardingErrors();
      renderOnboardingTeam();
      if (start === "sample" && !onboardingProviders && !onboardingProvidersError) void loadOnboardingProviders(false);
    });
  }
  $("onboarding-refresh").addEventListener("click", () => void loadOnboardingProviders(true));
  $("onboarding-recommended").addEventListener("click", () => {
    onboardingMembers = null;
    renderOnboardingTeam();
    $("onboarding-add").querySelector("button")?.focus();
  });

  $("onboarding-form").addEventListener("submit", submitOnboardingForm);
}
