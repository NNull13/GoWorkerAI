"use strict";

// The commands of a project, in Settings: what prepares each copy of it and what tests a change.

// An example in each field of what goes there.
const commandExamples = { setup: "npm ci", check: "npm test", lint: "npm run lint" };

// openCommandSettings fills the form with the published configuration.
function openCommandSettings() {
  const ids = Object.keys(currentConfig?.projects ?? {}).sort((a, b) => a.localeCompare(b));
  const select = $("commands-project");
  const chosen = select.value;
  $("settings-commands").hidden = !ids.length;
  $("commands-project-row").hidden = ids.length < 2;
  select.replaceChildren(...ids.map((id) => option(id, id)));
  select.value = ids.includes(chosen) ? chosen : ids[0] ?? "";
  $("commands-advanced").open = false;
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
  else if (running) key = "tests_stop";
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
  const { own } = GoWorkerLogic.projectTests(currentConfig, id);
  const before = GoWorkerLogic.commandMinutes(currentConfig.projects[id].check?.timeout);
  $("commands-state").textContent = "";
  $("commands-error").textContent = "";
  if (!form.check.trim()) {
    if (own.length) return refuseCommands("check", t("commands.error.own", { workflows: joinNames(own) }));
    if (form.lint.trim()) return refuseCommands("lint", t("commands.error.lint"));
  } else if (Number(form.minutes) !== before && !(/^\d+$/.test(form.minutes) && form.minutes >= 1 && form.minutes <= 1440)) {
    return refuseCommands("minutes", t("commands.error.minutes"));
  }
  const save = $("commands-save");
  const config = GoWorkerLogic.withProjectCommands(currentConfig, id, form, $("commands-start").checked);
  save.disabled = true;
  await publishConfig(config, {
    opener: save,
    onPublished: async (response) => {
      await adoptConfig(response, config);
      fillCommandSettings();
      $("commands-state").textContent = t("commands.saved");
    },
    onError: async (error) => {
      const { code, message } = error.payload ?? {};
      if (code === "REVISION_CONFLICT") await loadWorkflows();
      $("commands-error").textContent = code === "CONFIG_INVALID" && message ? message : errorText(error);
    },
  });
  save.disabled = false;
}

function initCommandSettings() {
  for (const [name, example] of Object.entries(commandExamples)) $(`commands-${name}`).placeholder = example;
  $("commands-form").addEventListener("submit", saveCommandSettings);
  $("commands-project").addEventListener("change", fillCommandSettings);
  $("commands-check").addEventListener("input", renderCommandTests);
  onLanguageChange(() => {
    $("commands-state").textContent = "";
    renderCommandTests();
  });
}
