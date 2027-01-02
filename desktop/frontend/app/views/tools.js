"use strict";

// The tools: what the team can use besides the project. It is the only place that creates and changes
// them, with code or by connecting a service. The team and the workflows only choose.

// The functions of the daemon with their drafts, and the languages of its computer.
let toolbox = { functions: [], languages: [] };
let toolsLoaded = false;
// What asked for a new tool, such as the form of a member. It gets the tool when it is on.
let toolWanted = null;

async function loadTools() {
  const errNode = $("tools-error");
  try {
    const [list, configData] = await Promise.all([request("./functions"), request("./config")]);
    toolbox = list;
    readHomeConfig(configData);
    toolsLoaded = true;
    errNode.hidden = true;
  } catch (error) {
    errNode.hidden = false;
    errNode.textContent = errorText(error);
  }
  renderTools();
}

// toolItems lists every tool of the team by name: the functions, and the connections of the configuration.
function toolItems() {
  const functions = toolbox.functions.map((fn) => ({ name: fn.name, fn, icon: "code", text: fn.description, outside: fn.outside, on: fn.published, changed: fn.draft && fn.published, unread: fn.unread }));
  const others = connections().map((tool) => ({ name: tool.name, tool, icon: "", text: connectionText(tool), outside: connectionActs(tool), on: true }));
  return [...functions, ...others].sort((a, b) => a.name.localeCompare(b.name));
}

// toolUses says who uses a tool, as [kind, name] pairs. Built-in actions do not use a tool.
function toolUses(name) {
  const usedIn = ({ step }) => step.tool === name ||
    (step.type === "action" && step.action === name && !Object.hasOwn(builtinActions, name));
  const flows = Object.entries(currentConfig?.workflows ?? {}).filter(([, { steps }]) => GoWorkerLogic.placedSteps(steps).some(usedIn));
  return [...connectionMembers(name).map((member) => ["member", member]), ...flows.map(([flow]) => ["workflow", flow])];
}

function toolIcon({ icon: name, tool }) {
  const disc = element("span", "flow-disc flow-tool");
  disc.setAttribute("aria-hidden", "true");
  disc.append(tool ? connectionIcon(tool) : icon(name));
  return disc;
}

function toolStates({ on, changed }) {
  return [element("span", `tool-state ${on ? "is-on" : "is-draft"}`, t(on ? "tools.state.on" : "tools.state.draft")), changed && element("span", "tool-state is-changed", t("tools.state.changed"))].filter(Boolean);
}

function toolRow(item) {
  const uses = toolUses(item.name).map(([, who]) => who);
  const note = item.unread ? t("tools.state.unread") : uses.length ? t("tools.used", { who: uses.join(", ") }) : t("tools.unused");
  const states = toolStates(item);
  states[0].append(icon(item.on ? "done" : "code"));
  states[1]?.append(icon("alert"));
  const row = build("button", { type: "button", className: "tool-row", "data-tool": item.name },
    toolIcon(item),
    build("span", { className: "tool-words" },
      build("span", { className: "tool-identity" },
        build("span", { className: "tool-name" }, item.name),
        build("span", { className: "tool-states" }, states),
        item.outside && build("span", { className: "tool-outside" }, t("tools.outside"))),
      item.unread && build("small", { className: "tool-review" }, icon("alert"), note),
      item.text && build("small", {}, item.text),
      !item.unread && build("small", {}, note)),
    icon("chevron"));
  row.onclick = ({ currentTarget }) => (item.fn ? openTool(item.name) : openConnection(item.tool, currentTarget));
  return build("li", { "data-key": item.name }, row);
}

function renderTools() {
  $("tools-loading").hidden = toolsLoaded;
  const items = toolsLoaded ? toolItems() : [];
  $("tools-empty").hidden = !toolsLoaded || items.length > 0;
  $("tools-add").hidden = !items.length;
  patchChildren($("tools-list"), items.map(toolRow));
}

// openNewTool asks what to create. wanted gets the tool that comes out of it. A step has no use for
// the services that only agents understand.
function openNewTool(opener, wanted = null, forStep = false) {
  toolWanted = wanted;
  for (const button of $("new-tool-services").children) {
    button.disabled = !currentConfig;
    button.hidden = forStep && !connectionActs(button.dataset);
  }
  $("new-tool-no-team").hidden = Boolean(currentConfig);
  $("new-tool-error").textContent = "";
  const dialog = $("new-tool-dialog");
  dialog.onclose = () => opener?.focus();
  dialog.showModal();
}

function freeToolName(name) {
  const taken = new Set([...toolbox.functions, ...(currentConfig?.tools ?? [])].map((tool) => tool.name));
  if (!taken.has(name)) return name;
  let number = 2;
  while (taken.has(`${name}_${number}`)) number++;
  return `${name}_${number}`;
}

async function createTool(name, draft) {
  const free = freeToolName(name);
  try {
    const fn = await request(`./functions/${free}`, post(JSON.stringify(draft)));
    toolbox.functions.push(fn);
    $("new-tool-dialog").close();
    renderTools();
    openTool(free, { fresh: true });
  } catch (error) {
    $("new-tool-error").textContent = toolErrorText(error);
  }
}

function startTool(kind) {
  const start = toolStarts[kind];
  void createTool(start.name, {
    language: "go", source: toolSources[start.source], outside: Boolean(start.outside),
    description: kind === "blank" ? "" : t(`tools.start.${kind}.for`), examples: structuredClone(start.examples),
  });
}

// openToolFile makes a draft from a file. Its code does not run until the person says that they read it.
async function openToolFile(file) {
  const read = readToolFile(file.name, await file.text());
  if (!read) {
    $("new-tool-error").textContent = t("tools.error.file");
    return;
  }
  await createTool(read.name, { ...read.draft, outside: read.draft.outside ?? true, unread: true });
}

// takeFiles lets a node receive a file that is dropped on it.
function takeFiles(node, take) {
  node.addEventListener("dragover", (event) => {
    event.preventDefault();
    node.classList.add("is-over");
  });
  node.addEventListener("dragleave", () => node.classList.remove("is-over"));
  node.addEventListener("drop", (event) => {
    event.preventDefault();
    node.classList.remove("is-over");
    if (event.dataTransfer.files[0]) void take(event.dataTransfer.files[0], event.dataTransfer);
  });
}

// giveTool hands a tool that is on to what asked for it. It answers whether something did.
function giveTool(tool) {
  const wanted = toolWanted;
  toolWanted = null;
  wanted?.(tool);
  return Boolean(wanted);
}

function toolErrorText(error) {
  const code = error?.payload?.code;
  if (code === "NO_ACTIVE_CONFIG") return t("tools.error.no_team");
  const cause = error?.payload?.message;
  return ["CONFIG_INVALID", "INPUT_INVALID"].includes(code) && cause ? cause : errorText(error);
}

// saveFile keeps a text where the person chooses: with the dialog of the system, or as a download in a browser.
async function saveFile(name, text) {
  try {
    const { path } = await request("./files/save", post(JSON.stringify({ name, text })));
    if (path) setFeedback(t("files.saved", { path }), "green");
  } catch (error) {
    if (error?.payload?.code !== "DIALOG_UNAVAILABLE") {
      setFeedback(errorText(error), "red");
      return;
    }
    const link = build("a", { href: URL.createObjectURL(new Blob([text], { type: "text/plain" })), download: name });
    link.click();
    URL.revokeObjectURL(link.href);
  }
}

function initTools() {
  $("tools-add").addEventListener("click", () => openNewTool($("tools-add")));
  $("tools-empty-add").addEventListener("click", () => openNewTool($("tools-empty-add")));
  $("member-new-tool").addEventListener("click", () => openNewTool($("member-new-tool"), (tool) => grantTool(tool, true)));
  $("new-tool-close").addEventListener("click", () => $("new-tool-dialog").close());
  for (const button of $("new-tool-code").children) button.addEventListener("click", () => startTool(button.dataset.start));
  for (const button of $("new-tool-services").children) button.addEventListener("click", () => {
    $("new-tool-dialog").close();
    openConnection(null, $("team-drawer").open ? $("member-new-tool") : $("tools-add"), button.dataset.kind);
  });
  $("new-tool-file").addEventListener("change", (event) => {
    if (event.target.files[0]) void openToolFile(event.target.files[0]);
    event.target.value = "";
  });
  takeFiles($("new-tool-drop"), openToolFile);
  initToolEditor();
}
