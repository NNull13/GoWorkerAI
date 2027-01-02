package main

import (
	"testing"
)

// Without the daemon the window says whether what it shows is old, and how to start it.
func TestNoticeWithoutConnection(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const classes = { toggle: () => {} };
for (const id of ["load-notice"]) $(id).classList = classes;
vm.runInContext("let connectionError = null, currentSnapshot = null, offlineSince = 0; function clockTime() { return 0; }", context);
load(context, process.argv[1]);
const show = (code) => { vm.runInContext(code + "; renderConnection();", context); return [$("load-notice").hidden, $("load-note").textContent, $("load-command").textContent, $("new-task-button").disabled]; };
const settings = () => [$("settings-daemon-label").textContent, $("settings-daemon").dataset.tone, $("settings-daemon-error").hidden, $("settings-daemon-error").textContent];
assert.deepEqual(show(""), [false, "", "", true], "connecting");
assert.deepEqual(settings(), ["header.connecting", "blue", true, ""]);
assert.deepEqual(show("connectionError = { payload: { command: 'goworker serve' } }"), [false, "load.retrying", "goworker serve", true], "nothing read yet");
assert.deepEqual(settings(), ["header.offline", "red", false, "failed"]);
assert.deepEqual(show("currentSnapshot = {}"), [false, 'cabin.offline{"time":0}', "goworker serve", true], "the last state stays on the page");
assert.deepEqual(show("connectionError = null"), [true, "", "", false], "back again");
assert.deepEqual(settings(), ["header.live", "green", true, ""], "recovery clears the error");
`, "app/views/hub.js")
}

func TestSettingsAutonomyState(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
const run = (code) => vm.runInContext(code, context);
run("let connectionError = null, currentSnapshot = {};");
context.GoWorkerLogic = require(process.argv[2]);
context.refreshState = () => {};
const sent = [];
let succeeds = false;
context.sendAction = async (path) => { sent.push(path); return succeeds; };
load(context, process.argv[1]);
const toggle = $("autonomy-toggle-button");
toggle.classList = {toggle: (name, on) => { toggle.className = on ? name : ""; }};
const reason = $("autonomy-reason");
const state = () => [$("settings-autonomy-label").textContent, $("settings-autonomy-state").dataset.tone, $("autonomy-reason-field").hidden];

(async () => {
  run("renderAutonomySettings(null)");
  assert.deepEqual(state(), ["autonomy.enabled", "green", false]);
  reason.value = "é".repeat(101);
  reason.oninput();
  assert.equal(toggle.disabled, true);
  await toggle.onclick();
  assert.deepEqual(sent, []);
  reason.value = "review";
  reason.oninput();
  await toggle.onclick();
  assert.equal(reason.value, "review", "a failed pause keeps the reason");
  succeeds = true;
  await toggle.onclick();
  assert.equal(reason.value, "");
  assert.deepEqual(sent, ["./autonomy/pause?reason=review", "./autonomy/pause?reason=review"]);
  run("renderAutonomySettings({})");
  assert.deepEqual(state(), ["hub.heading", "amber", true]);
  assert.equal(toggle.className, "action-primary");
  await toggle.onclick();
  assert.equal(sent.at(-1), "./autonomy/resume");
  run("renderAutonomySettings(null)");
  assert.deepEqual(state(), ["autonomy.enabled", "green", false]);
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/hub.js", "logic.js")
}

func TestSettingsDrawerStructure(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const html = fs.readFileSync(process.argv[1], "utf8");
const css = fs.readFileSync(process.argv[2], "utf8");
const drawer = html.match(/<dialog id="settings-drawer"[\s\S]*?<\/dialog>/)[0];
const ordered = (markup, ...parts) => {
  let position = -1;
  for (const part of parts) {
    const next = markup.indexOf(part, position + 1);
    assert.ok(next > position, part);
    position = next;
  }
};
ordered(drawer, 'id="settings-close"', 'id="settings-daemon"', 'id="settings-daemon-error"', 'id="resume-button"',
  'data-i18n="settings.connection_details"', 'id="snapshot-time"', 'id="settings-copy-revision"',
  'id="guide-copy"', 'id="guide-status" class="cockpit-note" role="status"', 'data-lang="en"', 'data-lang="es"', 'id="projects-add"', 'id="commands-form"',
  'id="notify-approval"', 'id="notify-failure"', 'id="notify-pause"', 'id="notify-mission"',
  'id="autonomy-reason"', 'id="autonomy-toggle-button"', 'id="webhooks-state"', 'id="webhooks-form"',
  'id="setup-export"', 'id="setup-file"');
const commands = drawer.match(/<form id="commands-form"[\s\S]*?<\/form>/)[0];
ordered(commands, 'id="commands-project"', 'id="commands-setup"', 'id="commands-check"', 'id="commands-advanced"',
  'id="commands-lint"', 'id="commands-minutes"', 'id="commands-error"', 'id="projects-remove"', 'id="commands-save"');
assert.match(commands, /type="submit" id="commands-save" class="action-button action-primary"/);
assert.equal([...drawer.matchAll(/<details\b[^>]*>\s*<summary\b/g)].length, 5, "every disclosure has a native keyboard target");
assert.doesNotMatch(drawer, /<details\b[^>]*\bopen\b|\btabindex=/, "disclosures start closed and focus follows the markup");
assert.equal([...drawer.matchAll(/class="settings-state-mark" aria-hidden="true"/g)].length, 4);
for (const tone of ["green", "blue", "amber", "red"]) {
  const state = '.settings-state[data-tone="' + tone + '"]';
  assert.ok(css.includes(state + " { color: var(--" + tone + "); }"));
  assert.ok(css.includes(state + ' .settings-state-mark::before { content: "'));
}
assert.match(css, /\.settings-drawer \{ --settings-target: 32px/);
assert.match(css, /\.settings-drawer :is\(button, summary,[^\n]+\{ min-height: var\(--settings-target\)/);
assert.match(css, /@media \(max-width: 519px\) \{\s*\.settings-drawer \{ --settings-target: 44px; width: 100vw/);
assert.match(css, /\.settings-body \.toggle-row:has\(:focus-visible\) \{ outline: 2px solid var\(--accent\)/);
`, "index.html", "style.css")
}

// The system copies the guide, and the page does it where there is no system clipboard.
func TestCopyGuide(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $} = makeWindow();
vm.runInContext("let connectionError = null, currentSnapshot = {};", context);
const post = () => "POST";
let system = true, browser = true, copied = [];
Object.assign(context, {
  post,
  request: async (url, options) => {
    if (url === "./guide" && !options) return {text: "the guide"};
    assert.deepEqual([url, options], ["./guide/copy", "POST"]);
    if (!system) throw new Error("no clipboard");
  },
  navigator: {clipboard: {writeText: async (text) => { if (!browser) throw new Error("denied"); copied.push(text); }}},
});
load(context, process.argv[1]);
const copy = async () => { await vm.runInContext("copyGuide()", context); return [$("guide-status").textContent, copied.splice(0)]; };
(async () => {
  assert.deepEqual(await copy(), ["guide.copied", []]);
  system = false;
  assert.deepEqual(await copy(), ["guide.copied", ["the guide"]]);
  browser = false;
  assert.deepEqual(await copy(), ["guide.copy_failed", []]);
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/hub.js")
}
