"use strict";

let onboardingStep = 1;
let onboardingNameTouched = false;

function syncOnboardingRadios() {
  const form = $("onboarding-form");
  if (!form) return;
  for (const card of form.querySelectorAll(".provider-card, .permission-card")) {
    const input = card.querySelector('input[type="radio"]');
    card.classList.toggle("is-selected", Boolean(input?.checked));
  }
  const modeChecked = form.querySelector('input[name="onboarding_mode"]:checked')?.value || "fake";
  $("onboarding-cli-group").hidden = modeChecked !== "cli";
}

function clearOnboardingErrors() {
  for (const id of ["error-onboarding-root", "error-onboarding-name", "onboarding-error"]) {
    const el = $(id);
    if (el) {
      el.hidden = true;
      el.textContent = "";
    }
  }
  $("onboarding-project-root")?.removeAttribute("aria-invalid");
  $("onboarding-project-name")?.removeAttribute("aria-invalid");
}

function setOnboardingStep(step) {
  onboardingStep = step === 2 ? 2 : 1;
  $("onboarding-kicker").textContent = t("onboarding.step_kicker", { step: onboardingStep });
  $("onboarding-pill-1").classList.toggle("is-active", onboardingStep === 1);
  $("onboarding-pill-1").classList.toggle("is-done", onboardingStep === 2);
  $("onboarding-pill-2").classList.toggle("is-active", onboardingStep === 2);
  $("onboarding-step-1").hidden = onboardingStep !== 1;
  $("onboarding-step-2").hidden = onboardingStep !== 2;

  if (onboardingStep === 2) {
    const root = $("onboarding-project-root").value.trim();
    const name = $("onboarding-project-name").value.trim();
    $("onboarding-project-summary").textContent = t("onboarding.project_summary", { name, root });
    syncOnboardingRadios();
  }
}

function renderOnboarding() {
  const card = $("onboarding-card");
  if (!card) return;
  const shouldShow = homeConfigChecked && currentConfig === null;
  if (!shouldShow) {
    card.hidden = true;
    onboardingStep = 1;
    return;
  }
  const wasHidden = card.hidden;
  card.hidden = false;
  if (wasHidden) {
    setOnboardingStep(1);
    syncOnboardingRadios();
  } else {
    $("onboarding-kicker").textContent = t("onboarding.step_kicker", { step: onboardingStep });
  }
}

function advanceOnboardingStep() {
  clearOnboardingErrors();
  const rootInput = $("onboarding-project-root");
  const nameInput = $("onboarding-project-name");
  const root = rootInput.value.trim();

  if (!GoWorkerLogic.isAbsoluteProjectPath(root)) {
    const err = $("error-onboarding-root");
    err.hidden = false;
    err.textContent = t("onboarding.root_invalid");
    rootInput.setAttribute("aria-invalid", "true");
    rootInput.focus();
    return false;
  }

  if (!nameInput.value.trim()) {
    nameInput.value = GoWorkerLogic.projectIdFromPath(root);
  }
  const name = nameInput.value.trim();
  if (!GoWorkerLogic.isValidManifestId(name)) {
    const err = $("error-onboarding-name");
    err.hidden = false;
    err.textContent = t("onboarding.name_invalid");
    nameInput.setAttribute("aria-invalid", "true");
    nameInput.focus();
    return false;
  }

  setOnboardingStep(2);
  const modeRadio = $("onboarding-form").querySelector('input[name="onboarding_mode"]:checked');
  modeRadio?.focus();
  return true;
}

function handleOnboardingError(error) {
  const code = error instanceof RequestError ? error.payload?.code : "";
  if (code === "REVISION_CONFLICT") {
    checkHomeConfig(true);
    request("./snapshot.json").then(renderSnapshot).catch(() => {});
    return;
  }
  if (code === "CONFIG_INVALID") {
    const path = error.payload?.path ?? "";
    const detail = error.payload?.message || t("errors.CONFIG_INVALID");
    if (path.startsWith("projects.") && path.endsWith(".root")) {
      setOnboardingStep(1);
      const err = $("error-onboarding-root");
      err.hidden = false;
      err.textContent = detail;
      $("onboarding-project-root").setAttribute("aria-invalid", "true");
      $("onboarding-project-root").focus();
      return;
    }
    if (path === "projects" || path.startsWith("projects.")) {
      setOnboardingStep(1);
      const err = $("error-onboarding-name");
      err.hidden = false;
      err.textContent = detail;
      $("onboarding-project-name").setAttribute("aria-invalid", "true");
      $("onboarding-project-name").focus();
      return;
    }
    const banner = $("onboarding-error");
    banner.hidden = false;
    banner.textContent = path ? `${t("submit.at", { path })}: ${detail}` : detail;
    return;
  }
  const banner = $("onboarding-error");
  banner.hidden = false;
  banner.textContent = errorText(error);
}

async function finishOnboardingPublish(response, manifest, projectName) {
  currentConfigRevision = response?.revision ?? "";
  currentConfig = response?.config !== undefined ? response.config : manifest;
  homeConfigChecked = true;
  renderOnboarding();
  try {
    renderSnapshot(await request("./snapshot.json"));
  } catch {
    // Feed loop will refresh snapshot if busy.
  }
  setFeedback(t("onboarding.done", { project: projectName }), "green");
  $("new-task-button")?.focus();
}

async function submitOnboardingForm(event) {
  event.preventDefault();
  if (onboardingStep === 1) {
    advanceOnboardingStep();
    return;
  }

  clearOnboardingErrors();
  const root = $("onboarding-project-root").value.trim();
  const projectName = $("onboarding-project-name").value.trim();
  const form = $("onboarding-form");
  const mode = form.querySelector('input[name="onboarding_mode"]:checked')?.value || "fake";
  const cliAdapter = form.querySelector('input[name="onboarding_cli"]:checked')?.value || "codex";
  const adapter = mode === "cli" ? cliAdapter : "fake";

  let manifest;
  try {
    manifest = GoWorkerLogic.starterManifest({
      projectRoot: root,
      projectName,
      adapter,
    });
  } catch (err) {
    const banner = $("onboarding-error");
    banner.hidden = false;
    banner.textContent = err.message;
    return;
  }

  const publishBtn = $("onboarding-publish");
  const backBtn = $("onboarding-back");
  publishBtn.disabled = true;
  backBtn.disabled = true;
  publishBtn.textContent = t("onboarding.publishing");
  try {
    const response = await request("./config", post(JSON.stringify({
      expected: "none",
      config: manifest,
      confirm: false,
    })));
    await finishOnboardingPublish(response, manifest, projectName);
  } catch (error) {
    if (error instanceof RequestError && error.payload?.code === "AUTHORITY_CONFIRMATION") {
      openWorkflowAuthorityModal({
        expected: "none",
        config: manifest,
        message: error.payload?.message || t("errors.AUTHORITY_CONFIRMATION"),
        opener: publishBtn,
        onConfirmed: (resp) => finishOnboardingPublish(resp, manifest, projectName),
        onError: (err) => handleOnboardingError(err),
      });
    } else {
      handleOnboardingError(error);
    }
  } finally {
    publishBtn.disabled = false;
    backBtn.disabled = false;
    publishBtn.textContent = t("onboarding.publish");
  }
}

function refreshOnboardingLanguage() {
  if (!$("onboarding-card") || $("onboarding-card").hidden) return;
  $("onboarding-kicker").textContent = t("onboarding.step_kicker", { step: onboardingStep });
  if (onboardingStep === 2) {
    const root = $("onboarding-project-root").value.trim();
    const name = $("onboarding-project-name").value.trim();
    $("onboarding-project-summary").textContent = t("onboarding.project_summary", { name, root });
  }
  const publishBtn = $("onboarding-publish");
  publishBtn.textContent = publishBtn.disabled ? t("onboarding.publishing") : t("onboarding.publish");
}

function initOnboardingView() {
  const rootInput = $("onboarding-project-root");
  const nameInput = $("onboarding-project-name");

  rootInput.addEventListener("input", () => {
    $("error-onboarding-root").hidden = true;
    rootInput.removeAttribute("aria-invalid");
    if (!onboardingNameTouched) {
      const val = rootInput.value.trim();
      nameInput.value = val.startsWith("/") && val.replace(/\/+/g, "/") !== "/"
        ? GoWorkerLogic.projectIdFromPath(val)
        : "";
    }
  });

  nameInput.addEventListener("input", () => {
    $("error-onboarding-name").hidden = true;
    nameInput.removeAttribute("aria-invalid");
    onboardingNameTouched = Boolean(nameInput.value.trim());
  });

  $("onboarding-next").addEventListener("click", () => {
    advanceOnboardingStep();
  });

  $("onboarding-back").addEventListener("click", () => {
    clearOnboardingErrors();
    setOnboardingStep(1);
    rootInput.focus();
  });

  for (const radio of $("onboarding-form").querySelectorAll('input[type="radio"]')) {
    radio.addEventListener("change", syncOnboardingRadios);
  }

  $("onboarding-form").addEventListener("submit", submitOnboardingForm);
}
