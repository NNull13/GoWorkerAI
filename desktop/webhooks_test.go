package main

import (
	"testing"
)

func TestWebhookPanel(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
const run = (code) => vm.runInContext(code, context);
context.element = (tag, className = "", text = "") => Object.assign(new context.FakeNode(tag), {className, textContent: text});
context.GoWorkerLogic = {webhookExample: (address, key) => address + " " + key};
context.openTriggerHistories = new Set(["in"]);
context.renderWorkflowTriggers = () => {};
context.post = (body) => body;
let settings = 0;
context.openSettings = () => { settings++; };
const sent = [];
let status = {listening: false, addresses: [], triggers: [{id: "in", path: "/hooks/in", has_key: false}]};
context.request = async (url) => { sent.push(url); return url === "./webhooks" ? status : {key: "whsec_new"}; };
load(context, process.argv[1]);
run('renderWebhookState = () => {}');
context.loadTriggers = () => run("loadWebhooks()");
context.trigger = {id: "in", source: "webhook"};
const all = (node) => [node, ...node.children.filter((child) => child.children).flatMap(all)];
const panel = () => all(run("webhookPanelNode(trigger)"));
const texts = () => panel().map((node) => node.textContent).filter(Boolean);
const press = (node) => node.onclick({ currentTarget: node });
const button = (name) => panel().find((node) => node.tag === "button" && node.textContent === name);

(async () => {
  run("toggleWebhookPanel(trigger)");
  await run("loadWebhooks()");
  assert.equal(context.openTriggerHistories.size, 0, "the history gives its place");
  button("webhooks.open_settings").onclick();
  assert.equal(settings, 1);
  assert.equal(button("webhooks.key_create"), undefined, "nothing to connect while it is off");

  status = {...status, reach: "network", listening: true, addresses: ["https://10.0.0.2:8765", "https://127.0.0.1:8765"], certificate: "PEM"};
  await run("loadWebhooks()");
  assert.ok(texts().includes("https://10.0.0.2:8765/hooks/in"));
  assert.ok(button("webhooks.certificate_copy"));
  await press(button("webhooks.key_create"));
  assert.equal(sent.at(-2), "./triggers/in/key");
  assert.ok(texts().includes("whsec_new"), "the key shows once it is made");

  status.triggers = [{id: "in", path: "/hooks/in", has_key: true, refused: "wrong_key", refused_at: "x"}];
  run("toggleWebhookPanel(trigger); toggleWebhookPanel(trigger)");
  await run("loadWebhooks()");
  assert.ok(!texts().some((text) => text.includes("whsec_new")), "a closed panel forgets the key");
  assert.ok(texts().some((text) => text.includes("webhooks.refused.wrong_key")));

  sent.length = 0;
  await press(button("webhooks.key_replace"));
  assert.deepEqual(sent, [], "the first press only asks");
  await press(button("webhooks.key_replace_confirm"));
  assert.equal(sent[0], "./triggers/in/key");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/webhooks.js")
}

func TestWebhookSettings(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
const run = (code) => vm.runInContext(code, context);
let status = {};
context.request = async () => status;
context.setTimeout = () => {};
vm.runInContext('let currentConfig = null;', context);
load(context, process.argv[1]);
const published = [];
context.publishConfig = async (config, handlers) => { published.push(config); await (context.failure ? handlers.onError(context.failure) : handlers.onPublished({})); };
context.adoptConfig = async (response, config) => { context.next = config; run("currentConfig = next"); };
context.GoWorkerLogic = {withWebhooks: (config, form) => ({webhooks: form.reach ? {reach: form.reach, port: Number(form.port), public_url: form.address} : undefined})};
const save = () => run("saveWebhookSettings({preventDefault() {}})");

(async () => {
  run("openWebhookSettings()");
  assert.equal($("settings-webhooks").hidden, true, "nothing to choose before there is a configuration");
  run("currentConfig = {}; openWebhookSettings()");
  assert.equal($("webhooks-reach").value, "", "off by default");
  assert.equal($("webhooks-outside").hidden, true);

  $("webhooks-reach").value = "outside";
  $("webhooks-port").value = "9000";
  run("syncWebhookSettings()");
  assert.equal($("webhooks-tunnel").textContent, "tailscale funnel 9000");
  await save();
  assert.equal(published.length, 0, "the internet needs the address of the tunnel");
  assert.equal($("webhooks-error").textContent, "webhooks.error.address");
  assert.equal(focused.at(-1), $("webhooks-address"), "keyboard focus moves to the missing address");

  $("webhooks-reach").value = "computer";
  await save();
  assert.equal(published[0].webhooks.reach, "computer");
  const rendered = async (next) => {
    status = next;
    await run("loadWebhooks()");
    return [$("webhooks-state").hidden, $("webhooks-state").dataset.tone, $("webhooks-state-label").textContent];
  };
  const listening = {reach: "computer", port: 8765};
  assert.deepEqual(await rendered(listening), [false, "blue", 'webhooks.state.opening{"port":8765}']);
  assert.deepEqual(await rendered({...listening, error: "port cannot be opened"}), [false, "red", 'webhooks.state.error{"error":"port cannot be opened"}']);
  assert.deepEqual(await rendered({...listening, listening: true}), [false, "green", 'webhooks.state.listening{"port":8765}']);
  assert.deepEqual(await rendered({}), [true, "", ""], "turning requests off clears the old state");

  context.failure = {payload: {code: "CONFIG_INVALID", message: "INVALID_VALUE at webhooks.port: port must be 1024 to 65535"}};
  await save();
  assert.equal($("webhooks-error").textContent, "webhooks.error.port");
  assert.equal($("webhooks-save").disabled, false);
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/webhooks.js")
}
