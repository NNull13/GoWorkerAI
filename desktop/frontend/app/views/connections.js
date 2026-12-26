"use strict";

// The connections: what the team can use outside the project, such as sending mail or the tools of
// another service. Each one is a tool of the configuration, and the daemon keeps its key apart.

// connectionKinds are the usual ones, ready to use. A server has the address that its service publishes.
const connectionKinds = {
  mail: { kind: "mail", icon: "mail" },
  webhook: { kind: "webhook", icon: "webhook" },
  github: { url: "https://api.githubcopilot.com/mcp/", key: "needed", icon: "github" },
  linear: { url: "https://mcp.linear.app/mcp", key: "needed", icon: "check" },
  notion: { command: "npx -y @notionhq/notion-mcp-server", variable: "NOTION_TOKEN", key: "needed", icon: "report" },
  browser: { command: "npx -y @playwright/mcp@latest --headless", icon: "search" },
  docs: { url: "https://mcp.context7.com/mcp", icon: "report" },
  url: { url: "", key: "optional", icon: "webhook" },
  command: { command: "", key: "optional", icon: "agent" },
};

const mailServers = {
  "gmail.com": "smtp.gmail.com:465", "googlemail.com": "smtp.gmail.com:465", "icloud.com": "smtp.mail.me.com:587", "me.com": "smtp.mail.me.com:587",
  "yahoo.com": "smtp.mail.yahoo.com:465", "fastmail.com": "smtp.fastmail.com:465",
};

// An example in each field of what goes there.
const connectionExamples = {
  address: "team@gmail.com",
  url: "https://mcp.example.com/mcp",
  command: "npx -y @example/mcp-server",
  variable: "API_KEY",
  recipients: "me@example.com, @company.com",
  server: "smtp.example.com:465",
};

// The open form: the connection it edits, its kind, what the last trial found and who gets it when it is saved.
let connectionForm = null;

// connections lists the tools of the configuration that are connections.
function connections() {
  return (currentConfig?.tools ?? []).filter(({ kind }) => ["mail", "webhook", "mcp"].includes(kind));
}

// connectionActs says that a connection sends something out of here, which the tools of a server do not say.
function connectionActs({ kind }) {
  return kind === "mail" || kind === "webhook";
}

function connectionIcon(tool) {
  const known = Object.values(connectionKinds).find((kind) => kind.url && kind.url === tool.url);
  return icon(connectionActs(tool) ? tool.kind : known?.icon ?? (tool.url ? "webhook" : "agent"));
}

function connectionText(tool) {
  if (tool.kind === "mail") return t("connections.mail_to", { address: tool.address, to: (tool.recipients ?? []).join(", ") });
  if (tool.kind === "webhook") return tool.description;
  return tn("connections.tools", { count: tool.expose?.length ?? 0 });
}

// connectionMembers names who can use a connection.
function connectionMembers(name) {
  return Object.entries(currentConfig?.team ?? {})
    .filter(([, member]) => (currentConfig.profiles?.[member.profile]?.tools ?? []).some((grant) => GoWorkerLogic.isGrantOf(grant, name)))
    .map(([member]) => member).sort((a, b) => a.localeCompare(b));
}

// memberTools are the ones that a person gives with a press: the connections, and the functions that are on.
function memberTools() {
  return (currentConfig?.tools ?? []).filter((tool) => ["mail", "webhook", "mcp", "code"].includes(tool.kind)).sort((a, b) => a.name.localeCompare(b.name));
}

function grantField(tool) {
  return $(tool.kind === "mcp" ? "member-mcp" : "member-tools");
}

// renderMemberTools offers them in the form of a member. A press gives or takes one.
function renderMemberTools() {
  const outside = [];
  const cards = memberTools().map((tool) => {
    const button = element("button", "connection-chip");
    button.type = "button";
    const given = parseCommaList(grantField(tool).value).some((grant) => GoWorkerLogic.isGrantOf(grant, tool.name));
    const acts = tool.outside || connectionActs(tool);
    if (given && acts) outside.push(tool.name);
    button.setAttribute("aria-pressed", String(given));
    button.append(tool.kind === "code" ? icon("code") : connectionIcon(tool), element("span", "", tool.name));
    if (acts) button.append(element("small", "tool-outside", t("tools.outside")));
    button.onclick = () => {
      grantTool(tool, !given);
      $("member-connections").querySelectorAll("button")[cards.indexOf(button)]?.focus();
    };
    return button;
  });
  $("member-connections").replaceChildren(...cards);
  $("member-outside").textContent = outside.length ? t("tools.member.outside", { tools: outside.join(", ") }) : "";
}

function grantTool(tool, given) {
  const field = grantField(tool);
  const others = parseCommaList(field.value).filter((grant) => !GoWorkerLogic.isGrantOf(grant, tool.name));
  field.value = (given ? [...others, tool.name] : others).join(", ");
  refreshDrawerChips();
}

// openConnection opens the form with a connection, or for a new one of a kind.
function openConnection(tool, opener, kind = "mail") {
  connectionForm = { tool, opener, kind: "", found: null, command: "", turn: 0 };
  $("connection-title").textContent = tool ? t("connections.title_edit", { name: tool.name }) : t("connections.title_new");
  $("connection-remove").hidden = !tool;
  chooseConnection(tool ? connectionKindOf(tool) : kind);
  $("connection-dialog").showModal();
}

function connectionKindOf(tool) {
  if (connectionActs(tool)) return tool.kind;
  return Object.keys(connectionKinds).find((kind) => tool.url && connectionKinds[kind].url === tool.url) ?? (tool.url ? "url" : "command");
}

function chooseConnection(kind) {
  const { tool } = connectionForm;
  const preset = connectionKinds[kind];
  Object.assign(connectionForm, { kind, found: null, command: "" });
  connectionForm.turn++;
  $("connection-note").textContent = t(`connections.note.${kind}`);
  $("connection-name").value = tool?.name ?? GoWorkerLogic.freeId(kind === "url" || kind === "command" ? "tools" : kind, new Set((currentConfig.tools ?? []).map(({ name }) => name)));
  $("connection-name").disabled = Boolean(tool);
  const variable = Object.keys(tool?.env ?? {})[0] ?? preset.variable ?? "";
  for (const [name, value, shown] of [
    ["address", tool?.address ?? "", kind === "mail"],
    ["recipients", (tool?.recipients ?? []).join(", "), kind === "mail"],
    ["server", tool?.server ?? "", kind === "mail"],
    ["url", tool?.url ?? preset.url ?? "", kind === "url"],
    ["command", tool?.command ? [tool.command, ...(tool.args ?? [])].map(quoteWord).join(" ") : preset.command ?? "", kind === "command"],
    ["variable", variable, kind === "command"],
    ["key", "", connectionActs({ kind }) || Boolean(preset.key)],
    ["description", tool?.description ?? "", kind === "webhook"],
  ]) {
    $(`connection-${name}`).value = value;
    $(`connection-${name}`).closest(".form-field").hidden = !shown;
  }
  $("connection-key").placeholder = tool && connectionReference(tool) ? t("connections.key_kept") : "";
  $("connection-key-label").textContent = t(kind === "mail" ? "connections.field.password" : kind === "webhook" ? "connections.field.webhook" : preset.key === "needed" ? "connections.field.key" : "connections.field.key_optional");
  $("connection-try").textContent = connectionTryText();
  $("connection-error").textContent = "";
  renderFoundTools();
}

// connectionTryText names the trial. The one of a webhook sends a message for real.
function connectionTryText() {
  return t(connectionForm.kind === "webhook" ? "connections.try_webhook" : "connections.try");
}

// connectionReference is how a tool names its key, or "".
function connectionReference(tool) {
  return tool.credential ?? Object.values(tool.env ?? {})[0] ?? "";
}

// quoteWord and commandWords write and read a command as a person types it.
function quoteWord(word) {
  return /[\s"]/.test(word) || !word ? `"${word.replaceAll('"', "")}"` : word;
}

function commandWords(text) {
  return [...text.matchAll(/"([^"]*)"|(\S+)/g)].map(([, quoted, plain]) => quoted ?? plain);
}

// readConnection returns the definition that the form describes, or null after saying what is missing.
function readConnection() {
  const { kind, tool, command, found } = connectionForm;
  const value = (name) => $(`connection-${name}`).value.trim();
  const refuse = (field, key) => {
    $("connection-error").textContent = t(key);
    $(`connection-${field}`).focus();
    return null;
  };
  $("connection-error").textContent = "";
  const name = value("name");
  if (!/^[a-z0-9_-]{1,64}$/.test(name)) return refuse("name", "connections.error.name");
  if (!tool && (currentConfig.tools ?? []).some((other) => other.name === name)) return refuse("name", "connections.error.taken");
  const kept = tool ? connectionReference(tool) : "";
  const reference = value("key") || !kept ? `secret:${name}` : kept;
  if (kind === "mail") {
    const address = value("address");
    const recipients = parseCommaList(value("recipients"));
    if (!/^\S+@\S+$/.test(address)) return refuse("address", "connections.error.address");
    const server = value("server") || mailServers[address.split("@")[1].toLowerCase()];
    if (!server) {
      return refuse("server", "connections.error.server");
    }
    if (!recipients.length) return refuse("recipients", "connections.error.recipients");
    if (!value("key") && !kept) return refuse("key", "connections.error.password");
    return { name, kind: "mail", address, server, recipients, credential: reference, effect: false };
  }
  if (kind === "webhook") {
    if (value("key") ? !/^https?:\/\/[^\s/]+\S*$/.test(value("key")) : !kept) return refuse("key", "connections.error.url");
    if (!value("description")) return refuse("description", "connections.error.description");
    return { name, kind: "webhook", description: value("description"), credential: reference, effect: false };
  }
  const preset = connectionKinds[kind];
  if (preset.key === "needed" && !value("key") && !kept) return refuse("key", "connections.error.key");
  const signs = Boolean(value("key") || kept);
  const base = { name, kind: "mcp", mode: "brokered", protocol_version: tool?.protocol_version ?? "2025-06-18", effect: false, expose: found ? chosenTools() : tool?.expose ?? [] };
  if (preset.url !== undefined) {
    const url = value("url");
    if (!/^https?:\/\/\S+$/.test(url)) return refuse("url", "connections.error.url");
    return { ...base, url, ...(signs && { credential: reference }) };
  }
  const [program, ...args] = commandWords(value("command"));
  if (!program) return refuse("command", "connections.error.command");
  const variable = value("variable");
  if (signs && !/^[A-Za-z_][A-Za-z0-9_]*$/.test(variable)) return refuse("variable", "connections.error.variable");
  const env = { ...tool?.env, ...(signs && { [variable]: reference }) };
  return { ...base, command: command || program, ...(args.length && { args }), ...(Object.keys(env).length && { env }) };
}

function chosenTools() {
  return [...$("connection-tools").querySelectorAll("input:checked")].map((box) => box.value);
}

// tryConnection connects for real, and shows the tools to choose from. It answers whether it worked.
async function tryConnection() {
  const definition = readConnection();
  if (!definition) return false;
  const turn = ++connectionForm.turn;
  const button = $("connection-try");
  const key = $("connection-key").value.trim();
  button.disabled = $("connection-save").disabled = true;
  button.textContent = t("connections.trying");
  try {
    const trial = await request("./tools/try", post(JSON.stringify({ tool: definition, secrets: key ? { [definition.name]: key } : undefined })));
    if (turn !== connectionForm?.turn) return false;
    connectionForm.found = trial.tools ?? [];
    connectionForm.command = trial.command ?? "";
    renderFoundTools();
    return true;
  } catch (error) {
    if (turn === connectionForm?.turn) $("connection-error").textContent = connectionErrorText(error);
    return false;
  } finally {
    button.disabled = $("connection-save").disabled = false;
    if (connectionForm) button.textContent = connectionTryText();
  }
}

function connectionErrorText(error) {
  const cause = error?.payload?.message ?? "";
  if (connectionForm.kind === "webhook" && cause) return t("connections.error.webhook", { cause });
  if (/does not accept the (credential|address)/.test(cause)) return t(connectionForm.kind === "mail" ? "connections.error.sign_in" : "connections.error.refused");
  if (/is not installed/.test(cause)) return t("connections.error.program");
  if (/in time/.test(cause)) return t("connections.error.slow");
  return cause ? t("connections.error.other", { cause }) : errorText(error);
}

// renderFoundTools lists what the server offers. A tool that only reads comes chosen; one that can change things does not.
function renderFoundTools() {
  const { found, tool, kind } = connectionForm;
  const list = $("connection-tools");
  $("connection-found").hidden = !found;
  if (!found) return;
  $("connection-found-title").textContent = connectionActs({ kind }) ? t(`connections.${kind}_works`) : tn("connections.found", { count: found.length });
  list.replaceChildren(...found.map((info) => {
    const row = element("label", "connection-tool");
    const box = element("input");
    box.type = "checkbox";
    box.value = info.name;
    box.checked = tool ? tool.expose.includes(info.name) : Boolean(info.read_only);
    const words = element("span", "connection-tool-words");
    const title = element("span", "", info.name);
    if (!info.read_only) title.append(element("small", "connection-changes", t("connections.changes")));
    words.append(title, element("small", "", (info.description ?? "").split("\n")[0]));
    row.title = info.description ?? "";
    row.append(box, words);
    return row;
  }));
  $("connection-all").hidden = found.length < 2;
  $("connection-found").scrollIntoView({ block: "nearest" });
}

// saveConnection keeps the key first, so that the published tool can already sign in.
async function saveConnection(event) {
  event.preventDefault();
  // Saving a webhook sends nothing, because its trial is a message that people read.
  if (connectionForm.kind !== "webhook" && !connectionForm.found && !await tryConnection()) return;
  const definition = readConnection();
  if (!definition) return;
  if (definition.kind === "mcp" && !definition.expose.length) {
    $("connection-error").textContent = t("connections.error.no_tools");
    return;
  }
  const save = $("connection-save");
  const key = $("connection-key").value.trim();
  save.disabled = true;
  try {
    if (key) await request(`./secrets/${encodeURIComponent(definition.name)}`, post(JSON.stringify({ value: key })));
    await publishConnection(definition.name, definition, t("connections.saved", { name: definition.name }));
  } catch (error) {
    $("connection-error").textContent = connectionErrorText(error);
  } finally {
    save.disabled = false;
  }
}

async function publishConnection(name, definition, message) {
  const config = GoWorkerLogic.withTool(currentConfig, name, definition);
  await publishConfig(config, {
    opener: $("connection-save"),
    onPublished: async (response) => {
      const isNew = !connectionForm.tool;
      await adoptConfig(response, config);
      $("connection-dialog").close();
      renderTools();
      if (definition && isNew) giveTool(definition);
      setFeedback(message, "green");
    },
    onError: (error) => { $("connection-error").textContent = errorText(error); },
  });
}

function removeConnection() {
  const { tool } = connectionForm;
  const flows = toolUses(tool.name).filter(([kind]) => kind === "workflow");
  if (flows.length) {
    $("connection-error").textContent = t("tools.in_use.text", { places: joinNames(flows.map(([, flow]) => flow)) });
    return;
  }
  openFlowDialog({
    title: t("connections.remove_title", { name: tool.name }),
    text: t("connections.remove_text"),
    actions: [["action-danger", t("connections.remove"), () => publishConnection(tool.name, null, t("connections.removed", { name: tool.name }))]],
    stay: t("leave.stay"),
    opener: $("connection-remove"),
  });
}

function initConnections() {
  for (const [name, example] of Object.entries(connectionExamples)) $(`connection-${name}`).placeholder = example;
  $("connection-try").addEventListener("click", () => void tryConnection());
  $("connection-form").addEventListener("submit", saveConnection);
  $("connection-remove").addEventListener("click", removeConnection);
  $("connection-close").addEventListener("click", () => $("connection-dialog").close());
  $("connection-cancel").addEventListener("click", () => $("connection-dialog").close());
  $("connection-all").addEventListener("click", () => {
    const boxes = [...$("connection-tools").querySelectorAll("input")];
    const every = boxes.every((box) => box.checked);
    for (const box of boxes) box.checked = !every;
  });
  // What the trial found belongs to what the form said then.
  for (const name of ["url", "command", "variable", "key", "address", "server"]) $(`connection-${name}`).addEventListener("input", () => {
    Object.assign(connectionForm, { found: null, command: "" });
    renderFoundTools();
  });
  $("connection-dialog").addEventListener("close", () => {
    const opener = connectionForm?.opener;
    $("connection-key").value = "";
    connectionForm.turn++;
    opener?.focus();
  });
}
