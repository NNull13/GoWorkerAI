package main

import "testing"

func TestCollapsedProvidersKeepsTheOutageVisible(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
const now = Date.parse("2026-12-21T12:00Z");
const tone = new Set();
for (const id of ["cockpit-provider-summary", "cockpit-providers-card"]) {
  $(id).classList = {toggle: (name, on) => on ? tone.add(name) : tone.delete(name)};
}
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), cockpitTime: () => now, clockTime: () => "19:50", providerName: () => "Codex",
  daemonLive: () => true, patchChildren: (node, children) => node.replaceChildren(...children),
  renderCockpitSection: () => false, usageReading: () => undefined,
});
load(context, process.argv[2]);
context.renderCockpitProviders([{id: "codex", members: ["ada"], level: 3, exhausted: true, windows: [], renewsAt: now + 60_000}]);
assert.equal($("cockpit-provider-summary").hidden, false);
assert.equal($("cockpit-provider-summary").textContent, 'Codex · providers.out_until{"time":"19:50"}');
assert.equal($("cockpit-providers").children.length, 0);
assert(tone.has("tone-red"));
assert.equal(context.providerTarget("#providers"), "");
assert.equal(context.providerTarget("#provider-codex"), "codex");
assert.equal(context.providerTarget("#provider-other"), undefined);
`, "logic.js", "app/views/providers.js")
}

func TestReadNowCooldownAndRecovery(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, calls} = makeWindow();
const provider = {id: "codex", state: "ok"};
let live = true, reject = false;
Object.assign(context, {
  cockpitRefreshMs: 30_000, cockpitSoon: () => {}, daemonLive: () => live,
  request: async (url) => {
    calls.push(url);
    if (reject) throw Error("unavailable");
    return {providers: [provider]};
  },
});
load(context, process.argv[1]);
(async () => {
  const read = context.loadLimits(true);
  assert.equal($("quota-read").disabled, true);
  await context.loadLimits(true);
  await read;
  await context.loadLimits(true);
  assert.deepEqual(calls, ["./limits?refresh=1"]);
  reject = true;
  await context.loadLimits();
  assert.equal(vm.runInContext("currentLimits.providers[0].state", context), "unreadable");
  live = false;
  await context.loadLimits();
  assert.equal(vm.runInContext("currentLimits.failed", context), true);
  live = true;
  reject = false;
  await context.loadLimits();
  assert.equal(vm.runInContext("currentLimits.providers[0].state", context), "ok");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/providers.js")
}

func TestProvidersPeriodAndOlderDaemon(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, calls} = makeWindow();
const now = Date.parse("2026-12-21T12:00Z");
const legacy = {totals: [{day: "2026-12-21", provider: "codex", tokens_in: 8, tokens_out: 2, attempts: 1, unknown_attempts: 0}]};
const current = {models: [{...legacy.totals[0], model: "", members: ["ada"], tokens_cached: 0, unknown_cost_attempts: 1}]};
let live = true;
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), cockpitTime: () => now, cockpitSoon: () => {},
  currentMembers: [], currentProviders: {}, providerName: String, ageText: () => "5 min",
  daemonLive: () => live, compactNumber: String,
  instrumentOption: (key, label, selected, run) => ({key, label, selected, onclick: run}),
  noticeButton: (key, run) => Object.assign(new context.FakeNode("button"), {textContent: key, onclick: run}),
  fetch: async (url) => {
    calls.push(url);
    return {ok: true, json: async () => url.endsWith("=1") ? legacy : current};
  },
});
load(context, ...process.argv.slice(2));
context.patchChildren = (node, children) => node.replaceChildren(...children);
const row = {id: "codex", installed: true, members: ["ada"], windows: [], models: new Map([["", ["ada"]]])};
context.currentGauges = () => [row];
(async () => {
  await context.loadUsage(1);
  context.renderProvidersTab();
  assert.deepEqual(calls, ["./usage?days=1"]);
  assert.equal($("providers-model-compat").hidden, false);
  assert.equal($("providers-list").children[0].children.length, 2);
  assert.equal($("providers-chart").open, undefined, "render does not open the chart");
  assert.equal($("providers-unused").hidden, true);
  const unused = {id: "claude", installed: true, signedIn: true, members: [], windows: [{minutes: 300, percent: 5}]};
  context.currentGauges = () => [row, unused];
  context.renderProvidersTab();
  assert.equal($("providers-unused").hidden, false);
  assert.equal($("providers-unused").open, undefined, "render does not open the unused section");
  const card = $("providers-unused-list").children[0];
  assert.equal(card.className, $("providers-list").children[0].className);
  assert.equal(card.dataset.key, "claude");
  assert.equal(card.children[1].className, "provider-windows");
  $("providers-unused").open = true;
  context.renderProvidersTab();
  assert.equal($("providers-unused").open, true);
  unused.signedIn = false;
  context.renderProvidersTab();
  assert.equal($("providers-unused").hidden, true);
  $("providers-period").children[2].onclick();
  await new Promise(setImmediate);
  context.renderProvidersTab();
  assert.deepEqual(calls, ["./usage?days=1", "./usage?days=30"]);
  assert.equal($("providers-model-compat").hidden, true);
  const detail = $("providers-list").children[0];
  assert.equal(detail.children[2].attributes["aria-expanded"], "true");
  assert.equal(detail.children[3].children[0].tag, "table");
  detail.children[2].onclick();
  assert.equal($("providers-list").children[0].children[3].hidden, true);
  live = false;
  context.renderProvidersTab();
  assert.match($("providers-message").textContent, /^providers.offline_age/);
  assert.equal($("quota-read").disabled, true);
})().catch((error) => { console.error(error); process.exit(1); });
`, "logic.js", "app/api.js", "app/ui.js", "app/views/providers.js")
}
