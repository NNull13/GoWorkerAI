"use strict";

// The projects of the team, in Settings: the commands of each one, which prepare a copy of it and test a
// change, and which projects there are.

// An example in each field of what goes there.
const commandExamples = { setup: "npm ci", check: "npm test", lint: "npm run lint" };

// The folders to add.
let settingsPicker = null;

// openCommandSettings fills the form with the published configuration.
function openCommandSettings() {
  const ids = Object.keys(currentConfig?.projects ?? {}).sort((a, b) => a.localeCompare(b));
  const select = $("commands-project");
  const chosen = select.value;
  $("settings-commands").hidden = !currentConfig;
  $("commands-form").hidden = !ids.length;
  $("projects-remove").hidden = ids.length < 2;
  select.replaceChildren(...ids.map((id) => option(id, id)));
  select.value = ids.includes(chosen) ? chosen : ids[0] ?? "";
  $("commands-advanced").open = false;
  $("projects-add").open = false;
  $("projects-error").textContent = "";
  settingsPicker.clear();
  fillCommandSettings();
}

function fillCommandSettings() {
  const { setup, check } = currentConfig?.projects?.[$("commands-project").value] ?? {};
  $("commands-setup").value = GoWorkerLogic.commandText(setup?.argv);
  $("commands-check").value = GoWorkerLogic.commandText(check?.argv);
  $("commands-lint").value = GoWorkerLogic.commandText(check?.lint?.argv);
  $("commands-minutes").value = GoWorkerLogic.commandMinutes(check?.timeout);
  $("commands-start").checked = true;
  $("commands-state").textContent = "";
  $("commands-error").textContent = "";
  renderCommandTests();
}

// renderCommandTests says which workflows run the tests, and offers them to the ones that do not.
function renderCommandTests() {
  const id = $("commands-project").value;
  if (!currentConfig?.projects?.[id]) return;
  const { run, own, could } = GoWorkerLogic.projectTests(currentConfig, id);
  const running = joinNames([...run, ...own]);
  const tests = Boolean($("commands-check").value.trim());
  let key = "tests_none";
  if (tests) key = running ? "tests_run" : "tests_unused";
  else if (running && currentConfig.projects[id].check) key = "tests_stop";
  $("commands-tests").textContent = t(`commands.${key}`, { workflows: running });
  $("commands-start-row").hidden = !tests || !could.length;
  $("commands-start-text").textContent = t("commands.start", { workflows: joinNames(could) });
}

function refuseCommands(field, message) {
  $("commands-error").textContent = message;
  if (field === "lint" || field === "minutes") $("commands-advanced").open = true;
  $(`commands-${field}`).focus();
}

async function saveCommandSettings(event) {
  event.preventDefault();
  const id = $("commands-project").value;
  const form = Object.fromEntries(["setup", "check", "lint", "minutes"].map((name) => [name, $(`commands-${name}`).value]));
  const own = GoWorkerLogic.projectTests(currentConfig, id).own.filter((name) => GoWorkerLogic.testsOnly(currentConfig, name, id));
  const before = GoWorkerLogic.commandMinutes(currentConfig.projects[id].check?.timeout);
  $("commands-state").textContent = "";
  $("commands-error").textContent = "";
  if (!form.check.trim()) {
    if (own.length) return refuseCommands("check", t("commands.error.own", { workflows: joinNames(own) }));
    if (form.lint.trim()) return refuseCommands("lint", t("commands.error.lint"));
  } else if (Number(form.minutes) !== before && !(/^\d+$/.test(form.minutes) && form.minutes >= 1 && form.minutes <= 1440)) {
    return refuseCommands("minutes", t("commands.error.minutes"));
  }
  await saveProjects(GoWorkerLogic.withProjectCommands(currentConfig, id, form, $("commands-start").checked), $("commands-save"), $("commands-error"), () => {
    fillCommandSettings();
    $("commands-state").textContent = t("commands.saved");
  });
}

// saveProjects publishes a change to the projects and says in error what the daemon refused.
async function saveProjects(config, opener, error, done, refused = () => false) {
  opener.disabled = true;
  await publishConfig(config, {
    opener,
    onPublished: async (response) => {
      await adoptConfig(response, config);
      done();
    },
    onError: async (failure) => {
      const { code, message, path } = failure.payload ?? {};
      if (code === "REVISION_CONFLICT") await loadWorkflows();
      if (code === "CONFIG_INVALID" && message && refused(path ?? "", message)) return;
      error.textContent = code === "CONFIG_INVALID" && message ? message : errorText(failure);
    },
  });
  opener.disabled = false;
}

async function addProjects(event) {
  event.preventDefault();
  $("projects-error").textContent = "";
  if (!await settingsPicker.settle()) return settingsPicker.focus();
  const added = settingsPicker.projects();
  if (!added.length) {
    settingsPicker.refuse(t("onboarding.root_required"));
    return settingsPicker.focus();
  }
  const names = added.map(({ name }) => name);
  await saveProjects(GoWorkerLogic.withProjects(currentConfig, added), $("projects-save"), $("projects-error"), () => {
    openCommandSettings();
    $("commands-project").value = names[0];
    fillCommandSettings();
    $("commands-state").textContent = t("projects.added", { names: joinNames(names) });
    $("commands-project").focus(); // the answer is next to it
  }, settingsPicker.fail);
}

async function removeProject() {
  const id = $("commands-project").value;
  $("commands-state").textContent = "";
  $("commands-error").textContent = "";
  const uses = GoWorkerLogic.projectUses(currentConfig, id);
  if (uses.length) {
    $("commands-error").textContent = t("projects.used", { names: joinNames(uses) });
    return;
  }
  await saveProjects(GoWorkerLogic.withoutProject(currentConfig, id), $("projects-remove"), $("commands-error"), () => {
    openCommandSettings();
    $("commands-state").textContent = t("projects.removed", { name: id });
    $("commands-project").focus(); // the answer is next to it
  });
}

function initCommandSettings() {
  for (const button of document.querySelectorAll("[data-connect-project]")) {
    button.onclick = () => {
      if ($("new-task-dialog").open) $("new-task-dialog").close();
      openSettings();
      $("projects-add").open = true;
      settingsPicker.focus();
    };
  }
  for (const [name, example] of Object.entries(commandExamples)) $(`commands-${name}`).placeholder = example;
  settingsPicker = projectPicker("projects", { existing: () => currentConfig?.projects ?? {} });
  $("commands-form").addEventListener("submit", saveCommandSettings);
  $("projects-form").addEventListener("submit", addProjects);
  $("projects-remove").addEventListener("click", () => void removeProject());
  $("commands-project").addEventListener("change", fillCommandSettings);
  $("commands-check").addEventListener("input", renderCommandTests);
  onLanguageChange(() => {
    $("commands-state").textContent = "";
    renderCommandTests();
    settingsPicker.render();
  });
}
