"use strict";

// Requests of other programs: who may send them, in Settings, and how to connect
// one with a trigger, in its card.

// currentWebhooks is what the daemon says about its port, the addresses and the last refusals.
let currentWebhooks = null;
// webhookPanels has, for each card with "Connect" open, the key that was just made. Closing it forgets the key.
const webhookPanels = new Map();

async function loadWebhooks() {
  try {
    currentWebhooks = await request("./webhooks");
  } catch {
    // Keep the last answer; the header says when the daemon is not there.
  }
  renderWebhookState();
  if (webhookPanels.size) renderWorkflowTriggers();
}

// ---- Settings ---------------------------------------------------------------

// openWebhookSettings fills the form with the published configuration.
function openWebhookSettings() {
  const { reach = "", port = 8765, public_url: address = "" } = currentConfig?.webhooks ?? {};
  $("settings-webhooks").hidden = !currentConfig;
  $("webhooks-reach").value = reach;
  $("webhooks-port").value = port;
  $("webhooks-address").value = address;
  $("webhooks-advanced").open = false;
  $("webhooks-error").textContent = "";
  syncWebhookSettings();
  void loadWebhooks();
}

// syncWebhookSettings leaves in sight what the choice needs, and says what it means.
function syncWebhookSettings() {
  const reach = $("webhooks-reach").value;
  const port = $("webhooks-port").value || "8765";
  $("webhooks-hint").textContent = t(`webhooks.hint.${reach || "off"}`);
  $("webhooks-outside").hidden = reach !== "outside";
  $("webhooks-tunnel").textContent = `tailscale funnel ${port}`;
  $("webhooks-advanced").hidden = !reach;
}

function renderWebhookState() {
  const { reach, listening, port, error } = currentWebhooks ?? {};
  const state = $("webhooks-state");
  state.hidden = !reach;
  state.dataset.tone = !reach ? "" : error ? "red" : listening ? "green" : "blue";
  const label = $("webhooks-state-label");
  const text = !reach ? "" : error ? t("webhooks.state.error", { error }) : t(listening ? "webhooks.state.listening" : "webhooks.state.opening", { port });
  if (label.textContent !== text) label.textContent = text;
}

async function saveWebhookSettings(event) {
  event.preventDefault();
  const form = { reach: $("webhooks-reach").value, port: $("webhooks-port").value, address: $("webhooks-address").value };
  $("webhooks-error").textContent = "";
  if (form.reach === "outside" && !form.address.trim()) {
    $("webhooks-error").textContent = t("webhooks.error.address");
    $("webhooks-address").focus();
    return;
  }
  const save = $("webhooks-save");
  const config = GoWorkerLogic.withWebhooks(currentConfig, form);
  save.disabled = true;
  await publishConfig(config, {
    opener: save,
    onPublished: async (response) => {
      await adoptConfig(response, config);
      openWebhookSettings();
      setFeedback(t(form.reach ? "webhooks.saved" : "webhooks.saved_off"), "green");
      // The daemon opens the port within a second.
      setTimeout(loadWebhooks, 1500);
    },
    onError: async (error) => {
      if (error.payload?.code === "REVISION_CONFLICT") await loadWorkflows();
      $("webhooks-error").textContent = webhookErrorText(error);
    },
  });
  save.disabled = false;
}

function webhookErrorText(error) {
  const { code, message = "" } = error.payload ?? {};
  if (code !== "CONFIG_INVALID") return errorText(error);
  if (/webhooks\.public_url/.test(message)) return t("webhooks.error.address");
  return /webhooks\.port/.test(message) ? t("webhooks.error.port") : message;
}

function initWebhookSettings() {
  $("webhooks-form").addEventListener("submit", saveWebhookSettings);
  $("webhooks-reach").addEventListener("change", syncWebhookSettings);
  $("webhooks-port").addEventListener("input", syncWebhookSettings);
  $("webhooks-copy-tunnel").onclick = () => copyText($("webhooks-tunnel").textContent, $("webhooks-copy-tunnel"));
  onLanguageChange(() => {
    syncWebhookSettings();
    renderWebhookState();
  });
}

// ---- "Connect" in the card of a trigger -------------------------------------

function toggleWebhookPanel(trigger) {
  if (!webhookPanels.delete(trigger.id)) webhookPanels.set(trigger.id, {});
  openTriggerHistories.delete(trigger.id);
  renderWorkflowTriggers();
  // A refused request leaves no event, so what is known may be old.
  if (webhookPanels.has(trigger.id)) void loadWebhooks();
}

// webhookPanelNode gives what another program needs to start this trigger.
function webhookPanelNode(trigger) {
  const node = element("div", "webhook-panel");
  const status = currentWebhooks;
  if (!status) return node;
  if (!status.reach || status.error) {
    const open = element("button", "action-button", t("webhooks.open_settings"));
    open.type = "button";
    open.onclick = openSettings;
    node.append(element("p", status.error ? "is-error" : "", status.error ? t("webhooks.state.error", { error: status.error }) : t("webhooks.off")), open);
  }
  const wire = (status.triggers ?? []).find(({ id }) => id === trigger.id);
  const panel = webhookPanels.get(trigger.id);
  if (!wire || !status.reach) return node;
  const addresses = status.addresses.map((address) => address + wire.path);
  for (const [index, address] of addresses.entries()) node.append(copyRow(index ? "" : t("webhooks.address"), address));
  if (panel.key) {
    node.append(copyRow(t("webhooks.key"), panel.key), element("small", "webhook-once", t("webhooks.key_once")));
  } else {
    node.append(keyRow(trigger, panel, wire.has_key));
  }
  if (status.certificate) {
    const copy = copyButton(t("webhooks.certificate_copy"), status.certificate);
    const row = element("div", "webhook-row");
    row.append(element("small", "", t("webhooks.certificate")), copy);
    node.append(row);
  }
  if (wire.refused_at) node.append(element("p", "webhook-refused", t("webhooks.refused", { time: formatDate(wire.refused_at), reason: t(`webhooks.refused.${wire.refused}`) })));
  const example = GoWorkerLogic.webhookExample(addresses[0], panel.key, Boolean(status.certificate));
  const details = element("details");
  details.open = Boolean(panel.example);
  details.ontoggle = ({ currentTarget }) => { panel.example = currentTarget.open; };
  details.append(element("summary", "", t("webhooks.example")), element("pre", "mono", example), copyButton(t("webhooks.copy"), example, t("webhooks.example")),
    element("small", "", t("webhooks.github")));
  node.append(details);
  return node;
}

function copyRow(name, value) {
  const row = element("div", "webhook-row");
  const text = element("span", "webhook-value");
  if (name) text.append(element("small", "", name));
  text.append(element("code", "", value));
  row.append(text, copyButton(t("webhooks.copy"), value, name || value));
  return row;
}

// keyRow makes the key, or replaces it after a second press: the programs that have it stop working.
function keyRow(trigger, panel, hasKey) {
  const row = element("div", "webhook-row");
  const text = element("span", "webhook-value");
  text.append(element("small", "", t("webhooks.key")), element("span", "", t(hasKey ? "webhooks.key_made" : "webhooks.key_none")));
  const name = !hasKey ? "webhooks.key_create" : panel.armed ? "webhooks.key_replace_confirm" : "webhooks.key_replace";
  const button = element("button", `action-button${hasKey ? "" : " action-primary"}${panel.armed ? " action-danger" : ""}`, t(name));
  button.type = "button";
  button.setAttribute("aria-label", `${t(name)}: ${trigger.id}`);
  button.onclick = async ({ currentTarget }) => {
    if (hasKey && !panel.armed) {
      panel.armed = true;
      renderWorkflowTriggers();
      return;
    }
    panel.armed = false;
    currentTarget.disabled = true;
    try {
      panel.key = (await request(`./triggers/${encodeURIComponent(trigger.id)}/key`, post())).key;
    } catch (error) {
      setWorkflowsFeedback(errorText(error), "red");
    }
    await loadTriggers();
  };
  row.append(text, button);
  return row;
}

function copyButton(name, value, what = "") {
  const button = element("button", "action-button", name);
  button.type = "button";
  if (what) button.setAttribute("aria-label", `${name}: ${what}`);
  button.onclick = ({ currentTarget }) => copyText(value, currentTarget);
  return button;
}

// copyText says on the button itself how it went.
async function copyText(value, button) {
  const name = button.textContent;
  let done = "webhooks.copied";
  try {
    await navigator.clipboard.writeText(value);
  } catch {
    done = "webhooks.copy_failed";
  }
  if (button.dataset.copying) return;
  button.dataset.copying = "true";
  button.textContent = t(done);
  setTimeout(() => {
    delete button.dataset.copying;
    button.textContent = name;
  }, 2000);
}
