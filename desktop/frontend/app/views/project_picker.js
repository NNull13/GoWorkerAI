"use strict";

// The folders that a person chooses to work on, each with its language and its commands. The first
// run and Settings both have one.

function inspectErrorText(error) {
  const code = error instanceof RequestError ? error.payload?.code : "";
  if (!code?.startsWith("PROJECT_") || !has(`errors.${code}`)) return errorText(error);
  const detail = error.payload.message ?? "";
  // Git explains refusals such as an unsafe directory better than the catalog does.
  if (code === "PROJECT_NOT_REPOSITORY" && !detail.includes("not a git repository")) return `${t(`errors.${code}`)} ${detail}`;
  return t(`errors.${code}`);
}

// projectPicker runs the picker whose elements start with prefix. existing gives the projects that
// the team has, and changed runs after each change.
function projectPicker(prefix, { existing = () => ({}), changed = () => {} } = {}) {
  let chosen = [];
  const input = $(`${prefix}-folder`);
  const list = $(`${prefix}-list`);

  const refuse = (message) => {
    const error = $(`${prefix}-folder-error`);
    error.hidden = !message;
    error.textContent = message;
    if (message) input.setAttribute("aria-invalid", "true");
    else input.removeAttribute("aria-invalid");
  };

  // add takes a folder in and reports whether it could.
  const add = async (path) => {
    let info;
    try {
      info = await request("./project/inspect", post(JSON.stringify({ path })));
    } catch (error) {
      refuse(inspectErrorText(error));
      return false;
    }
    const roots = [...chosen.map((project) => project.info.root), ...Object.values(existing()).map(({ root }) => root)];
    if (roots.includes(info.root)) {
      refuse(t("projects.repeated", { root: info.root }));
      return false;
    }
    const name = GoWorkerLogic.freeId(info.name, new Set([...chosen.map((project) => project.name), ...Object.keys(existing())]));
    const project = { name, info, language: info.language, open: !info.language };
    fillCommands(project);
    chosen.push(project);
    return true;
  };

  // settle takes in the path that is still in the field. It reports whether nothing is left to correct.
  const settle = async () => {
    const path = input.value.trim();
    refuse("");
    if (!path) return true;
    const ok = await add(path);
    // The person may have gone on typing meanwhile.
    if (ok && input.value.trim() === path) input.value = "";
    render();
    return ok;
  };

  // beside is the folder that holds the other projects, "" without any.
  const beside = () => (chosen.at(-1)?.info.root ?? Object.values(existing())[0]?.root ?? "").replace(/(?<=.)\/[^/]*$|[^/]*$/, "");

  const choose = async () => {
    refuse("");
    try {
      const from = input.value.trim() || beside();
      for (const path of await chooseFolders({ from })) await add(path);
    } catch (error) {
      refuse(errorText(error));
    }
    render();
  };

  const clone = async () => {
    refuse("");
    const path = await cloneRepository(beside());
    if (path) await add(path);
    render();
  };

  const remove = (project) => {
    chosen = chosen.filter((other) => other !== project);
    refuse("");
    render();
    input.focus();
  };

  const render = () => {
    list.hidden = !chosen.length;
    list.replaceChildren(...chosen.map((project) => projectCard(prefix, project, { remove, render, changed })));
    changed();
  };

  input.addEventListener("input", () => refuse(""));
  input.addEventListener("keydown", (event) => {
    if (event.key !== "Enter" || !input.value.trim()) return;
    event.preventDefault();
    void settle();
  });
  $(`${prefix}-choose`).addEventListener("click", () => void choose());
  $(`${prefix}-clone`).addEventListener("click", () => void clone());
  render();

  return {
    settle, render, refuse,
    clear: () => { chosen = []; input.value = ""; refuse(""); render(); },
    focus: () => input.focus(),
    // projects gives what starterManifest and withProjects take.
    projects: () => chosen.map(({ name, info, language, setup, check }) => {
      const known = info.languages.find(({ id }) => id === language);
      return { root: info.root, name, setup: GoWorkerLogic.checkArgv(setup, known?.setup), check: GoWorkerLogic.checkArgv(check, known?.check) };
    }),
    // fail shows what the daemon refused at a path of the configuration, and reports whether it was here.
    fail: (path, message, reveal) => {
      const project = chosen.find(({ name }) => path === `projects.${name}` || path.startsWith(`projects.${name}.`));
      if (!project) return false;
      project.error = message;
      project.open = true;
      reveal?.();
      render();
      $(`${prefix}-${path.includes(".setup") ? "setup" : "check"}-${chosen.indexOf(project)}`).focus();
      return true;
    },
  };

  // The card of a project keeps what the person types in the project itself.
  function projectCard(prefix, project, on) {
    const { info } = project;
    const id = (name) => `${prefix}-${name}-${chosen.indexOf(project)}`;
    const card = element("li", "project-card");
    const words = element("div", "project-card-words");
    words.append(element("strong", "", project.name), element("code", "", info.root));
    const removal = element("button", "icon-close", "×");
    removal.type = "button";
    removal.setAttribute("aria-label", t("projects.discard", { name: project.name }));
    removal.addEventListener("click", () => on.remove(project));
    const note = element("p", "cockpit-note");
    const language = element("select");
    language.id = id("language");
    language.setAttribute("aria-label", t("projects.language", { name: project.name }));
    language.append(...info.languages.map((item) => option(item.id, item.name)), option("", t("onboarding.language_other")));
    language.value = project.language;
    language.addEventListener("change", () => {
      project.language = language.value;
      if (!project.language) project.open = true;
      fillCommands(project);
      on.render();
      $(language.id).focus();
    });
    const details = element("details");
    details.open = project.open;
    details.addEventListener("toggle", () => { project.open = details.open; });
    details.append(element("summary", "", t("onboarding.commands_change")));
    for (const name of ["setup", "check"]) {
      const command = element("input", "mono");
      command.id = id(name);
      command.type = "text";
      command.autocomplete = "off";
      command.spellcheck = false;
      command.value = project[name];
      command.addEventListener("input", () => {
        project[name] = command.value;
        project.error = "";
        failure.hidden = true;
        note.textContent = commandsText(project);
        on.changed();
      });
      details.append(cardField(command, t(`onboarding.${name}_label`)), element("p", "cockpit-note", t(`onboarding.${name}_hint`)));
    }
    const failure = element("p", "field-error", project.error ?? "");
    failure.hidden = !project.error;
    failure.setAttribute("role", "alert");
    note.textContent = commandsText(project);
    const head = element("div", "project-card-head");
    head.append(words, language, removal);
    card.append(head);
    if (info.subfolder) card.append(element("p", "cockpit-note", t("projects.subfolder")));
    card.append(note, details, failure);
    return card;
  }
}

function cardField(control, label) {
  const field = element("label", "form-field");
  field.append(element("span", "", label), control);
  return field;
}

// fillCommands puts the usual commands of the chosen language, which the person can change.
function fillCommands(project) {
  const language = project.info.languages.find(({ id }) => id === project.language);
  project.setup = language?.setup?.join(" ") ?? "";
  project.check = language?.check.join(" ") ?? "";
}

// commandsText says what will run, whether or not the fields are in view.
function commandsText({ info, language, ...typed }) {
  const [setup, check] = [typed.setup.trim(), typed.check.trim()];
  let key = check ? "check" : "none";
  if (setup) key = check ? "both" : "setup";
  const words = [t(`onboarding.commands_${key}`, { setup, check })];
  if (language && language === info.language) words.unshift(t("onboarding.language_detected"));
  if (!language && !setup && !check) words.unshift(t("onboarding.language_unknown"));
  return words.join(" ");
}
