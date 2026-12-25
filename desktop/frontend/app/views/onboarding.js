"use strict";

let onboardingStep = 1;
// The last folder sent to the backend: {path, pending, info, error}.
let onboardingProject = null;
// The repository root the language and commands were filled from.
let onboardingFilledRoot = "";
let onboardingProviders = null;
let onboardingProvidersError = null;
let onboardingProvidersLoading = false;
let onboardingPublishing = false;
// The team so far; null is the recommended one. A member without a provider follows the proposal.
let onboardingMembers = null;

const onboardingFields = {
  root: ["onboarding-project-root", "error-onboarding-root"],
  check: ["onboarding-check", "error-onboarding-check"],
  setup: ["onboarding-setup", "error-onboarding-setup"],
};

function setOnboardingFieldError(field, message) {
  const [inputId, errorId] = onboardingFields[field];
  const error = $(errorId);
  error.hidden = !message;
  error.textContent = message;
  if (message) $(inputId).setAttribute("aria-invalid", "true");
  else $(inputId).removeAttribute("aria-invalid");
}

function failOnboardingField(field, message) {
  setOnboardingStep(1);
  if (field !== "root") $("onboarding-commands").open = true;
  setOnboardingFieldError(field, message);
  $(onboardingFields[field][0]).focus();
}

function clearOnboardingErrors() {
  for (const field of Object.keys(onboardingFields)) setOnboardingFieldError(field, "");
  $("onboarding-error").hidden = true;
  $("onboarding-error").textContent = "";
}

// inspectFolder asks the backend about the folder in the path field.
function inspectFolder() {
  const path = $("onboarding-project-root").value.trim();
  if (onboardingProject?.path === path && !onboardingProject.error) return onboardingProject.pending;
  const project = { path, info: null, error: null };
  onboardingProject = project;
  setOnboardingFieldError("root", "");
  renderOnboardingProject();
  project.pending = (path ? request("./project/inspect", post(JSON.stringify({ path }))) : Promise.resolve(null))
    .then((info) => { project.info = info; }, (error) => { project.error = error; })
    .then(() => {
      if (onboardingProject === project) renderOnboardingProject();
      return project;
    });
  return project.pending;
}

function inspectErrorText(error) {
  const code = error instanceof RequestError ? error.payload?.code : "";
  if (!code?.startsWith("PROJECT_") || !has(`errors.${code}`)) return errorText(error);
  const detail = error.payload.message ?? "";
  // Git explains refusals such as an unsafe directory better than the catalog does.
  if (code === "PROJECT_NOT_REPOSITORY" && !detail.includes("not a git repository")) return `${t(`errors.${code}`)} ${detail}`;
  return t(`errors.${code}`);
}

function renderOnboardingProject() {
  const info = onboardingProject?.info;
  $("onboarding-found").hidden = !info;
  if (onboardingProject?.error) setOnboardingFieldError("root", inspectErrorText(onboardingProject.error));
  if (!info) return;
  $("onboarding-repository").textContent = t(info.subfolder ? "onboarding.subfolder" : "onboarding.repository", { name: info.name, root: info.root });
  const language = $("onboarding-language");
  const chosen = language.value;
  language.replaceChildren(...info.languages.map(({ id, name }) => option(id, name)), option("", t("onboarding.language_other")));
  language.value = chosen;
  if (info.root !== onboardingFilledRoot) {
    onboardingFilledRoot = info.root;
    $("onboarding-language").value = info.language;
    fillOnboardingCommands();
    $("onboarding-commands").open = !info.language;
  }
  renderOnboardingCommands();
}

function onboardingLanguage() {
  return onboardingProject?.info?.languages.find(({ id }) => id === $("onboarding-language").value);
}

// fillOnboardingCommands puts the usual commands of the chosen language, which the person can change.
function fillOnboardingCommands() {
  const language = onboardingLanguage();
  $("onboarding-setup").value = language?.setup?.join(" ") ?? "";
  $("onboarding-check").value = language?.check.join(" ") ?? "";
}

// renderOnboardingCommands says what will run, whether or not the fields are in view.
function renderOnboardingCommands() {
  const info = onboardingProject?.info;
  if (!info) return;
  const language = $("onboarding-language").value;
  const setup = $("onboarding-setup").value.trim();
  const check = $("onboarding-check").value.trim();
  let key = check ? "check" : "none";
  if (setup) key = check ? "both" : "setup";
  const hints = [t(`onboarding.commands_${key}`, { setup, check })];
  if (language && language === info.language) hints.unshift(t("onboarding.language_detected"));
  if (!language && !setup && !check) hints.unshift(t("onboarding.language_unknown"));
  $("onboarding-language-hint").textContent = hints.join(" ");
  renderOnboardingMap();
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
  tool.append(...providers.map((id) => option(id, providerName(id))));
  // With two or more, they can also share the work, the current one first.
  const first = member.provider === "fake" ? providers[0] : member.provider;
  const sharing = [first, ...providers.filter((id) => ![first, "fake"].includes(id))];
  if (sharing.length > 1) {
    const names = sharing.map(providerName);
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

function providerName(id) {
  return id === "fake" ? t("onboarding.simulated") : t(`team.provider.${id}`);
}

function renderOnboardingTeam() {
  const choices = GoWorkerLogic.providerChoices(onboardingProviders);
  const list = $("onboarding-providers");
  if (onboardingProvidersLoading) {
    list.replaceChildren(element("li", "", t("onboarding.providers_checking")));
  } else if (onboardingProvidersError) {
    list.replaceChildren(element("li", "tone-red", t("onboarding.providers_failed", { detail: errorText(onboardingProvidersError) })));
  } else {
    const ready = choices.length > 1 && choices.every(({ state }) => state === "ready");
    const tones = { ready: "tone-green", unchecked: "tone-green", signed_out: "tone-amber" };
    list.replaceChildren(...(ready ? [element("li", "tone-green", t("onboarding.providers_ready", { tools: joinNames(choices.map(({ id }) => providerName(id))) }))] : choices.map((choice) => {
      const item = element("li", tones[choice.state] ?? "");
      item.append(element("strong", "", providerName(choice.id)), element("span", "", t(`onboarding.provider.${choice.state}`)));
      if (choice.loginCommand) item.append(element("code", "", choice.loginCommand));
      return item;
    })));
  }

  const team = onboardingTeam();
  renderOnboardingMembers(team, choices);
  const trial = $("onboarding-trial");
  trial.hidden = onboardingProvidersLoading || team.some(({ provider }) => provider !== "fake");
  trial.textContent = t(GoWorkerLogic.usableProviders(choices).length === 0 ? "onboarding.trial_no_tools" : "onboarding.trial");
  renderOnboardingMap();
  renderOnboardingPublish();
}

// renderOnboardingMap shows the way of every change, with who does each step once the person chose.
function renderOnboardingMap() {
  const team = onboardingStep === 2 && !onboardingProvidersLoading ? onboardingTeam() : null;
  const tools = (role) => [...new Set((team ?? []).filter((member) => member.role === role).flatMap(({ provider, partners = [] }) => [provider, ...partners].map(providerName)))].join(", ");
  const command = $("onboarding-check").value.trim();
  const steps = [
    { id: "implementer", type: "agent", name: t("onboarding.role.implementer"), by: tools("implementer") },
    // Until the folder is known, its tests are part of the promise.
    ...(command || !onboardingProject?.info ? [{ id: "check", type: "check", name: t("onboarding.map.tests"), by: command }] : []),
    ...(!team || tools("reviewer") ? [{ id: "reviewer", type: "agent", name: t("onboarding.role.reviewer"), by: tools("reviewer") }] : []),
    { id: "approval", type: "approval", name: t("onboarding.map.you"), by: t("onboarding.map.decide") },
  ];
  $("onboarding-map").replaceChildren(flowMap(steps, {
    label: steps.map(({ name, by }) => [name, by].filter(Boolean).join(": ")).join(", "),
    name: (step) => [step.name, step.by ?? ""], pathText: pathName,
  }));
}

function renderOnboardingPublish() {
  const button = $("onboarding-publish");
  button.disabled = onboardingStep === 2 && (onboardingPublishing || onboardingProvidersLoading);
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
  $("onboarding-title").textContent = t(onboardingStep === 1 ? "onboarding.title" : "onboarding.team_title", { project: onboardingProject?.info?.name ?? "" });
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
  if (!homeConfigChecked || currentConfig !== null) {
    card.hidden = true;
    onboardingStep = 1;
    return;
  }
  const wasHidden = card.hidden;
  card.hidden = false;
  if (wasHidden) setOnboardingStep(1);
}

async function advanceOnboardingStep() {
  clearOnboardingErrors();
  const { path, info, error } = await inspectFolder();
  if (path !== $("onboarding-project-root").value.trim()) return;
  if (!info) {
    failOnboardingField("root", error ? inspectErrorText(error) : t("onboarding.root_required"));
    return;
  }
  setOnboardingStep(2);
  await loadOnboardingProviders(false);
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
    const detail = error.payload?.message || t("errors.CONFIG_INVALID");
    if (path === "projects" || path.startsWith("projects.")) {
      let field = "root";
      if (path.includes(".check")) field = "check";
      else if (path.includes(".setup")) field = "setup";
      failOnboardingField(field, detail);
      return;
    }
    banner.hidden = false;
    banner.textContent = path ? `${t("submit.at", { path })}: ${detail}` : detail;
    return;
  }
  banner.hidden = false;
  banner.textContent = errorText(error);
}

// finishOnboardingPublish lands on New task, ready to type the first one.
async function finishOnboardingPublish(response, manifest, projectName) {
  currentConfigRevision = response?.revision ?? "";
  currentConfig = response?.config !== undefined ? response.config : manifest;
  homeConfigChecked = true;
  renderOnboarding();
  try {
    renderSnapshot(await loadSnapshot());
  } catch {
    // Feed loop will refresh snapshot if busy.
  }
  setFeedback(t("onboarding.done", { project: projectName }), "green");
  newTaskOpener = $("new-task-button");
  // The roster read before publishing is empty; New task needs the coordinator.
  await loadRoster();
  await openNewTask("implement");
  $("submit-inputs").querySelector('[data-input="task"]')?.focus();
}

async function submitOnboardingForm(event) {
  event.preventDefault();
  if (onboardingStep === 1) {
    await advanceOnboardingStep();
    return;
  }

  clearOnboardingErrors();
  const info = onboardingProject.info;
  const language = onboardingLanguage();
  const manifest = GoWorkerLogic.starterManifest({
    root: info.root,
    name: info.name,
    setup: GoWorkerLogic.checkArgv($("onboarding-setup").value, language?.setup),
    check: GoWorkerLogic.checkArgv($("onboarding-check").value, language?.check),
    members: onboardingTeam(),
  });

  onboardingPublishing = true;
  renderOnboardingPublish();
  try {
    const response = await request("./config", post(JSON.stringify({
      expected: "none",
      config: manifest,
      // The card shows the whole team and how much it runs at once; Start confirms it.
      confirm: true,
    })));
    await finishOnboardingPublish(response, manifest, info.name);
  } catch (error) {
    handleOnboardingError(error);
  } finally {
    onboardingPublishing = false;
    renderOnboardingPublish();
  }
}

async function chooseOnboardingFolder() {
  try {
    const { path } = await request("./project/choose", post());
    if (!path) return;
    $("onboarding-project-root").value = path;
    await inspectFolder();
  } catch (error) {
    setOnboardingFieldError("root", errorText(error));
  }
}

function refreshOnboardingLanguage() {
  if (!$("onboarding-card") || $("onboarding-card").hidden) return;
  clearOnboardingErrors();
  renderOnboardingProject();
  renderOnboardingHeading();
  renderOnboardingTeam();
}

function initOnboardingView() {
  const rootInput = $("onboarding-project-root");

  rootInput.addEventListener("input", () => {
    onboardingProject = null;
    setOnboardingFieldError("root", "");
    renderOnboardingProject();
  });
  rootInput.addEventListener("change", () => void inspectFolder());
  $("onboarding-choose").addEventListener("click", () => void chooseOnboardingFolder());

  $("onboarding-language").addEventListener("change", () => {
    fillOnboardingCommands();
    if (!onboardingLanguage()) $("onboarding-commands").open = true;
    renderOnboardingCommands();
  });
  for (const field of ["setup", "check"]) {
    $(`onboarding-${field}`).addEventListener("input", () => {
      setOnboardingFieldError(field, "");
      renderOnboardingCommands();
    });
  }

  $("onboarding-next").addEventListener("click", () => void advanceOnboardingStep());
  $("onboarding-back").addEventListener("click", () => {
    clearOnboardingErrors();
    setOnboardingStep(1);
    rootInput.focus();
  });
  $("onboarding-refresh").addEventListener("click", () => void loadOnboardingProviders(true));
  $("onboarding-recommended").addEventListener("click", () => {
    onboardingMembers = null;
    renderOnboardingTeam();
    $("onboarding-add").querySelector("button")?.focus();
  });

  $("onboarding-form").addEventListener("submit", submitOnboardingForm);
}
