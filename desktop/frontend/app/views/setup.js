"use strict";

// The whole setup in one file, to give it to a teammate: the team, its skills and tools, and the
// workflows. What belongs to one person or one computer stays out: keys, accounts and folders. Who
// opens the file sees what it brings, gives what is missing, and only then has it.

const setupVersion = 1;
// Triggers that read a mailbox or take requests need an account or an address of their own.
const personalTriggers = ["mail", "webhook"];
const setupParts = ["team", "workflows", "tools", "skills", "triggers"];

let setupForm = null;

// ---- The file ------------------------------------------------------------------------

// setupOf takes out of a configuration what is not for others.
function setupOf(config) {
  const next = structuredClone(config);
  for (const name of ["executables", "webhooks", "language", "keep_awake"]) delete next[name];
  for (const project of Object.values(next.projects ?? {})) delete project.root;
  next.tools = (next.tools ?? []).map((tool) => {
    for (const name of tool.kind === "mail" ? ["address", "recipients", "server"] : []) delete tool[name];
    if (tool.kind === "mcp" && tool.command) tool.command = tool.command.split("/").at(-1);
    return tool;
  });
  next.triggers = Object.fromEntries(Object.entries(next.triggers ?? {}).filter(([, { source }]) => !personalTriggers.includes(source)));
  return { goworker: "setup", version: setupVersion, config: next };
}

function readSetup(text) {
  let file = null;
  try {
    file = JSON.parse(text);
  } catch {
    // The check below says that it is not one.
  }
  if (file?.goworker !== "setup" || typeof file.config !== "object" || !file.config) throw new Error(t("setup.error.file"));
  if (file.version !== setupVersion) throw new Error(t("setup.error.version"));
  return file.config;
}

// asMap gives a part of a configuration by name. The tools are a list there.
function asMap(part) {
  return Array.isArray(part) ? Object.fromEntries(part.map((tool) => [tool.name, tool])) : part ?? {};
}

// setupKind compares a thing of the file with the one of the same name: new, same or different.
function setupKind(part, name, mine, theirs) {
  const own = asMap(mine?.[part])[name];
  if (!own) return "new";
  // What was taken out of the file does not make it different.
  const shown = (config) => {
    const clean = asMap(setupOf(config).config[part])[name];
    if (part === "team") return [clean, config.profiles?.[clean.profile]];
    if (part === "workflows") delete clean.projects;
    if (part === "tools") delete clean.projects;
    return clean;
  };
  return sameValue(shown(mine), shown(theirs)) ? "same" : "different";
}

function sameValue(a, b) {
  if (a === null || b === null || typeof a !== "object" || typeof b !== "object") return a === b;
  const names = Object.keys({ ...a, ...b });
  return names.every((name) => sameValue(a[name], b[name]));
}

// setupKeys lists the keys that a tool signs in with.
function setupKeys(tool) {
  const named = [tool.credential, ...Object.values(tool.env ?? {})].map((source) => /^secret:(.+)$/.exec(source ?? "")?.[1]);
  const inCode = [...(tool.source ?? "").matchAll(/(?:Getenv|LookupEnv|getenv|environ\.get)\(\s*["']([A-Z][A-Z0-9_]*)["']|environ\[\s*["']([A-Z][A-Z0-9_]*)["']/g)].map(([, a, b]) => (a ?? b).toLowerCase());
  return [...named, ...inCode].filter(Boolean);
}

// withSetup adds a file to a configuration, which can be empty. projects says what each project of
// the file is here: the name of one that is there, or a folder. With replace, what has the same name
// becomes the one of the file. The tools of without stay out, and nobody gets them.
function withSetup(mine, { ...theirs }, { projects, tools, triggers, replace, without = [] }) {
  const next = structuredClone(mine ?? {});
  theirs.tools = (theirs.tools ?? []).filter(({ name }) => !without.includes(name));
  theirs.profiles = Object.fromEntries(Object.entries(theirs.profiles ?? {}).map(([name, profile]) => {
    const grants = profile.tools?.filter((grant) => !without.some((tool) => GoWorkerLogic.isGrantOf(grant, tool)));
    return [name, { ...profile, tools: grants?.length ? grants : undefined }];
  }));
  const renamed = {};
  next.projects ??= {};
  for (const [name, { id, root }] of Object.entries(projects)) {
    renamed[name] = id ?? GoWorkerLogic.freeId(name, new Set(Object.keys(next.projects)));
    if (!id) next.projects[renamed[name]] = { ...theirs.projects[name], root };
  }
  const every = [...new Set(Object.values(renamed))];
  const here = (names) => {
    const kept = [...new Set((names ?? []).map((name) => renamed[name]).filter(Boolean))];
    return kept.length ? kept : every;
  };
  const merge = (part, change = (value) => value) => {
    const added = Object.entries(asMap(theirs[part])).filter(([name]) => replace || !asMap(mine?.[part])[name]);
    if (added.length) next[part] = { ...asMap(next[part]), ...Object.fromEntries(added.map(([name, value]) => [name, change(structuredClone(value), name)])) };
  };
  merge("skills");
  merge("profiles");
  merge("team");
  merge("workflows", (workflow) => {
    for (const step of GoWorkerLogic.manifestSteps(workflow.steps)) if (step.project) [step.project] = here([step.project]);
    return { ...workflow, projects: here(workflow.projects) };
  });
  merge("tools", (tool, name) => ({ ...tool, ...tools[name], ...(tool.projects && { projects: here(tool.projects) }) }));
  if (next.tools) next.tools = Object.values(asMap(next.tools));
  // A coordinator that was here can launch the workflows that come in.
  const launch = next.tools?.find(({ name }) => name === "task.submit");
  for (const source of [asMap(mine?.tools)["task.submit"], asMap(theirs.tools)["task.submit"]]) {
    if (launch?.workflows && source?.workflows) launch.workflows = [...new Set([...launch.workflows, ...source.workflows])];
  }
  if (triggers) merge("triggers", (trigger) => ({ ...trigger, project: here([trigger.project])[0] }));
  // The rules and limits of the file are for who starts from it. Whoever has a team keeps their own.
  if (!mine) for (const [name, value] of Object.entries(theirs)) if (!(name in next) && name !== "triggers") next[name] = structuredClone(value);
  return next;
}

// ---- What it brings ------------------------------------------------------------------------

// setupText is what a person reads of a thing before it is theirs.
function setupText(part, value, config) {
  if (part === "team") return [value.description, config.profiles?.[value.profile]?.instructions].filter(Boolean).join("\n\n");
  if (part === "skills") return (value.files ?? []).map(({ path, data }) => `${path}\n\n${new TextDecoder().decode(GoWorkerLogic.fromBase64(data))}`).join("\n\n");
  if (value.source && part === "tools") return value.source;
  if (part === "tools" && (value.command || value.url)) return [value.url ?? value.command, ...(value.args ?? [])].join(" ");
  return JSON.stringify(value, null, 2);
}

// runsHere says whether a tool runs something on this computer.
function runsHere(tool) {
  return Boolean(tool.source || tool.command || tool.argv);
}

function renderSetupParts(config, mine) {
  const parts = setupParts.map((part) => {
    // The tool that launches tasks belongs to the workflows.
    const items = Object.entries(asMap(config[part])).filter(([name]) => name !== "task.submit").sort(([a], [b]) => a.localeCompare(b));
    if (!items.length) return null;
    return build("section", { "data-key": part }, element("h3", "", `${t(`setup.part.${part}`)} · ${formatNumber(items.length)}`),
      build("ul", { className: "setup-items" }, items.map(([name, value]) => {
        const kind = mine === undefined ? "" : setupKind(part, name, mine, config);
        return build("li", {}, build("details", {}, build("summary", {}, element("span", "", name),
          part === "tools" && runsHere(value) && element("small", "tool-outside", t(value.source ? "setup.code" : "setup.program")),
          kind && kind !== "new" && element("small", "", t(`setup.kind.${kind}`))), element("pre", "", setupText(part, value, config))));
      })));
  });
  $("setup-parts").replaceChildren(...parts.filter(Boolean));
}

// ---- Giving it ------------------------------------------------------------------------

function openSetup(title, note, opener) {
  $("setup-title").textContent = title;
  $("setup-note").textContent = note;
  $("setup-error").textContent = "";
  const dialog = $("setup-dialog");
  dialog.onclose = () => {
    setupForm = null;
    opener.focus();
  };
  dialog.showModal();
}

async function openSetupExport() {
  if (!currentConfig) await loadWorkflows();
  if (!currentConfig) return;
  const file = setupOf(currentConfig);
  setupForm = { file };
  $("setup-needs").replaceChildren();
  $("setup-save").textContent = t("setup.export.save");
  renderSetupParts(file.config);
  openSetup(t("setup.export.title"), t("setup.export.note"), $("setup-export"));
}

// ---- Taking it ------------------------------------------------------------------------

async function openSetupImport(file, opener) {
  let theirs;
  try {
    theirs = readSetup(await file.text());
  } catch (error) {
    setFeedback(error.message, "red");
    return;
  }
  const mine = currentConfig;
  const [providers, secrets] = await Promise.all(["./providers", "./secrets"].map((path) => request(path).catch(() => null)));
  setupForm = { theirs, mine, kept: secrets?.names ?? [] };
  $("setup-save").textContent = t("setup.import.save");
  renderSetupParts(theirs, mine ?? {});
  renderSetupNeeds(providers?.providers ?? []);
  openSetup(t("setup.import.title"), t(mine ? "setup.import.note" : "setup.import.note_first"), opener);
}

function setupInput(id, label, props = {}, hint = "") {
  return build("label", { className: "form-field" }, element("span", "", label), build("input", { id, type: "text", autocomplete: "off", spellcheck: "false", ...props }), hint && element("small", "", hint));
}

function setupCheck(id, text, checked, onchange) {
  return build("label", { className: "role-workflow" }, build("input", { id, type: "checkbox", checked, onchange }), element("span", "", text));
}

// leftOut lists the services that the person does not want.
function leftOut() {
  return [...$("setup-accounts").querySelectorAll("[data-bring]")].filter(({ checked }) => !checked).map(({ dataset }) => dataset.bring);
}

// newTools are the tools that the file adds or changes here.
function newTools() {
  const { theirs, mine } = setupForm;
  const replace = $("setup-replace")?.checked;
  const without = leftOut();
  return (theirs.tools ?? []).filter(({ name }) => {
    if (without.includes(name)) return false;
    const kind = setupKind("tools", name, mine, theirs);
    return kind === "new" || (kind === "different" && replace);
  });
}

// renderSetupNeeds asks for what the file cannot bring.
function renderSetupNeeds(providers) {
  const { theirs, mine } = setupForm;
  const roots = Object.entries(mine?.projects ?? {});
  const folders = Object.entries(theirs.projects ?? {}).map(([name, project], index) => {
    const id = `setup-folder-${index}`;
    const known = mine?.projects?.[name] ?? (roots.length === 1 ? roots[0][1] : null);
    const input = build("input", { id, className: "mono", type: "text", autocomplete: "off", spellcheck: "false", value: known?.root ?? "", placeholder: t("onboarding.root_placeholder"), "data-project": name });
    if (roots.length) input.setAttribute("list", "setup-roots");
    const commands = [project.setup, project.check, project.check?.lint].map((command) => GoWorkerLogic.commandText(command?.argv)).filter(Boolean);
    return build("div", { className: "form-field" }, build("label", { htmlFor: id }, name),
      build("div", { className: "onboarding-folder" }, flowButton("action-button", t("setup.choose"), () => void chooseSetupFolder(input)), input),
      commands.length > 0 && element("small", "", t("setup.commands", { commands: commands.join(" · ") })));
  });
  const different = setupParts.flatMap((part) => Object.keys(asMap(theirs[part])).filter((name) => name !== "task.submit" && setupKind(part, name, mine, theirs) === "different"));
  const triggers = Object.keys(theirs.triggers ?? {});
  const wanted = new Set(Object.values(theirs.profiles ?? {}).flatMap(({ adapter, alternates }) => [adapter, ...(alternates ?? []).map((one) => one.adapter)]));
  const missing = providers.filter(({ id, installed }) => wanted.has(id) && !installed).map(({ id }) => providerName(id));
  $("setup-needs").replaceChildren(...[
    build("datalist", { id: "setup-roots" }, roots.map(([, { root }]) => option(root, root))),
    build("section", {}, element("h3", "", t("setup.folders")), element("p", "tool-hint", t("setup.folders_hint")), ...folders),
    different.length && setupCheck("setup-replace", t("setup.replace", { names: joinNames(different) }), false, renderSetupAccounts),
    build("div", { id: "setup-accounts" }),
    triggers.length && setupCheck("setup-triggers", t("setup.triggers", { names: joinNames(triggers) }), false),
    missing.length && element("p", "tool-outside", t("setup.missing", { names: joinNames(missing) })),
    build("div", { id: "setup-consent" }),
  ].filter(Boolean));
  renderSetupAccounts();
}

// renderSetupAccounts asks for the accounts and the keys of the tools that come in, and for a look at what runs here.
function renderSetupAccounts() {
  const given = [...$("setup-needs").querySelectorAll("#setup-accounts input, #setup-consent input")].map(({ id, value, checked }) => ({ id, value, checked }));
  $("setup-accounts").replaceChildren();
  const tools = newTools();
  // A service that does not work here can stay out.
  const mails = tools.filter(({ kind }) => ["mail", "webhook", "mcp"].includes(kind)).flatMap(({ name, kind }) => {
    const row = setupCheck(`setup-bring-${name}`, t("setup.bring", { name }), true);
    row.children[0].dataset.bring = name;
    return [row, ...(kind === "mail" ? [
      setupInput(`setup-address-${name}`, t("setup.address", { name }), { type: "email" }), setupInput(`setup-recipients-${name}`, t("setup.recipients", { name }), {}, t("connections.recipients_hint")),
      setupInput(`setup-server-${name}`, t("setup.server", { name }), {}, t("connections.server_hint")),
    ] : [])];
  });
  const wanted = [...new Set(tools.flatMap(setupKeys))];
  const kept = wanted.filter((name) => setupForm.kept.includes(name));
  const keys = wanted.filter((name) => !kept.includes(name)).map((name) => setupInput(`setup-key-${name}`, t("setup.key", { name }), { type: "password", "data-key": name }));
  // Code from someone else must not get a key of this person without a word.
  if (kept.length) keys.push(element("p", "tool-outside", t("setup.kept", { names: joinNames(kept) })));
  $("setup-accounts").replaceChildren(...(mails.length + keys.length ? [element("h3", "", t("setup.accounts")), element("p", "tool-hint", t("setup.accounts_hint")), ...mails, ...keys] : []));
  const commands = Object.values(setupForm.theirs.projects ?? {}).some(({ setup, check }) => setup || check);
  $("setup-consent").replaceChildren(...(tools.some(runsHere) || commands ? [setupCheck("setup-read", t("setup.read"), false)] : []));
  // What the person already gave stays.
  for (const { id, value, checked } of given) if ($(id)) Object.assign($(id), { value, checked });
}

async function chooseSetupFolder(input) {
  try {
    const [path] = await chooseFolders({ from: input.value.trim(), single: true });
    if (path) input.value = path;
  } catch (error) {
    $("setup-error").textContent = errorText(error);
  }
  input.focus();
}

function refuseSetup(message, control) {
  $("setup-error").textContent = message;
  control?.focus();
  return null;
}

// setupProjects reads the folders. A project without one stays out.
async function setupProjects() {
  const projects = {};
  const taken = new Map(Object.entries(setupForm.mine?.projects ?? {}).map(([id, { root }]) => [root, { id }]));
  const inputs = [...$("setup-needs").querySelectorAll("[data-project]")];
  for (const input of inputs) {
    const path = input.value.trim();
    if (!path) continue;
    let root = path;
    if (!taken.has(path)) {
      try {
        ({ root } = await request("./project/inspect", post(JSON.stringify({ path }))));
      } catch (error) {
        return refuseSetup(inspectErrorText(error), input);
      }
    }
    const other = Object.values(projects).find((one) => one.root === root);
    if (other) return refuseSetup(t("projects.repeated", { root }), input);
    projects[input.dataset.project] = { root, ...taken.get(root) };
  }
  return Object.keys(projects).length ? projects : refuseSetup(t("setup.error.folder"), inputs[0]);
}

// setupTools completes the tools that need an account, or a program of this computer.
async function setupTools() {
  const done = {};
  const secrets = Object.fromEntries([...$("setup-accounts").querySelectorAll("[data-key]")].map((input) => [input.dataset.key, input.value.trim()]).filter(([, value]) => value));
  for (const tool of newTools()) {
    if (tool.kind === "mail") {
      const [address, recipients] = ["address", "recipients"].map((name) => $(`setup-${name}-${tool.name}`));
      const empty = [address, recipients].find(({ value }) => !value.trim());
      if (empty) return refuseSetup(t("setup.error.mail", { name: tool.name }), empty);
      done[tool.name] = { address: address.value.trim(), server: $(`setup-server-${tool.name}`).value.trim() || mailServers[address.value.trim().split("@")[1]?.toLowerCase()], recipients: parseCommaList(recipients.value) };
    } else if (tool.kind === "mcp" && tool.command) {
      try {
        const { command } = await request("./tools/try", post(JSON.stringify({ tool, secrets })));
        done[tool.name] = { command };
      } catch (error) {
        return refuseSetup(t("setup.error.tool", { name: tool.name, cause: error?.payload?.message ?? errorText(error) }), $("setup-save"));
      }
    }
  }
  return { tools: done, secrets };
}

async function saveSetup(event) {
  event.preventDefault();
  $("setup-error").textContent = "";
  if (setupForm.file) {
    await saveFile("goworker-setup.json", `${JSON.stringify(setupForm.file, null, 2)}\n`);
    $("setup-dialog").close();
    return;
  }
  if ($("setup-read") && !$("setup-read").checked) {
    refuseSetup(t("setup.error.read"), $("setup-read"));
    return;
  }
  const button = $("setup-save");
  button.disabled = true;
  // The daemon builds and tests the code before it takes it, which can last some seconds.
  button.textContent = t("setup.import.saving");
  try {
    await takeSetup();
  } catch (error) {
    refuseSetup(errorText(error), button);
  } finally {
    button.disabled = false;
    button.textContent = t("setup.import.save");
  }
}

async function takeSetup() {
  const projects = await setupProjects();
  const given = projects && await setupTools();
  if (!given) return;
  const { mine, theirs } = setupForm;
  for (const [name, value] of Object.entries(given.secrets)) await request(`./secrets/${encodeURIComponent(name)}`, post(JSON.stringify({ value })));
  const config = withSetup(mine, theirs, { projects, tools: given.tools, triggers: Boolean($("setup-triggers")?.checked), replace: Boolean($("setup-replace")?.checked), without: leftOut() });
  await publishConfig(config, {
    opener: $("setup-save"),
    onPublished: async (response) => {
      await adoptConfig(response, config);
      $("setup-dialog").close();
      if ($("settings-drawer").open) $("settings-drawer").close();
      setTab("team");
      setFeedback(t("setup.done"), "green");
    },
    onError: (error) => refuseSetup(error?.payload?.code === "CONFIG_INVALID" && error.payload.message ? error.payload.message : errorText(error), $("setup-save")),
  });
}

function initSetup() {
  $("setup-export").addEventListener("click", () => void openSetupExport());
  $("setup-form").addEventListener("submit", saveSetup);
  for (const name of ["close", "cancel"]) $(`setup-${name}`).addEventListener("click", () => $("setup-dialog").close());
  for (const id of ["setup-file", "onboarding-setup"]) $(id).addEventListener("change", ({ target }) => {
    if (target.files[0]) void openSetupImport(target.files[0], target);
    target.value = "";
  });
}
