package main

import (
	"testing"
)

func TestTriggerForm(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const win = makeWindow();
const {context, $} = win;
const run = (code) => vm.runInContext(code, context);
context.CSS = {escape: String};
vm.runInContext('let currentConfig = null;', context);
load(context, process.argv[1]);
const text = (name, required) => ({name, schema: {type: "string", required}, control: {tagName: "TEXTAREA", value: ""}});
context.form = {definition: {}, rules: [], match: "all", fields: [text("issue", true), text("summary", false)], source: "schedule", textField: null};
$("trigger-sources").children = [];
$("trigger-match").children = [];
$("trigger-form").querySelectorAll = () => [];
run('triggerForm = form; syncTriggerRepeat = syncTriggerMail = () => {}; element = () => ({});');
const values = () => context.form.fields.map(({control}) => control.value);

run('setTriggerSource("git")');
assert.deepEqual(values(), ["triggers.default.git", "{{.title}}"], "commits propose a text");
run('setTriggerSource("github")');
assert.deepEqual(values(), ["triggers.default.github", "{{.title}}"], "a proposed text follows the source");
context.form.fields[0].control.value = "Mine";
run('setTriggerSource("git")');
assert.deepEqual(values(), ["Mine", "{{.title}}"], "what the person wrote stays");
// A condition on what the other source does not have moves to its first field.
context.form.rules.push({field: "files", is: "contains", value: "docs/"});
run('renderTriggerRules = () => {}; setTriggerSource("github")');
assert.equal(context.form.rules[0].field, "title");
run('setTriggerSource("git")');
run('setTriggerSource("schedule")');
assert.deepEqual(values(), ["Mine", ""], "a schedule proposes nothing");
run('setTriggerSource("mail")');
assert.deepEqual(values(), ["Mine", "{{.subject}}"], "a mail has a subject, not a title");

// A workflow that starts from a pull request gets its number and not a text.
context.form.definition.starts_from = "issue";
context.form.fields[0].control.value = "";
run('setTriggerSource("pull_request")');
assert.equal(values()[0], "{{.number}}");
context.form.definition = {};
context.form.fields[0].control.value = "Mine";

// A webhook proposes a limit per day, asks for it, and says nothing of a title that it may not have.
const limits = () => [$("trigger-max-open").value, $("trigger-max-day").value, $("trigger-max-day").required];
Object.assign($("trigger-max-open"), {value: "1"});
context.GoWorkerLogic = {sampleValues: (text) => text ? ["data.customer"] : []};
$("trigger-sample").value = "{}";
run('setTriggerSource("webhook")');
assert.deepEqual(values(), ["Mine", ""]);
assert.deepEqual(limits(), ["", "20", true]);
assert.equal($("trigger-values").children.length, 4, "the words, the fields of the example and the two of any request");
run('setTriggerSource("mail")');
assert.deepEqual(limits(), ["1", "", false]);
$("trigger-max-day").value = "5";
run('setTriggerSource("webhook")');
assert.deepEqual(limits(), ["", "5", true], "a limit that the person wrote stays");

context.errorText = () => "general";
const errorFor = (payload) => { context.payload = payload; return run('triggerErrorText({payload})'); };
assert.equal(errorFor({code: "CONFIG_INVALID", message: "cron requires five fields"}), "triggers.error.cron");
assert.equal(errorFor({code: "CONFIG_INVALID", message: "branch must name a local branch"}), "branch must name a local branch");
assert.equal(errorFor({code: "REVISION_CONFLICT", message: "x"}), "general");
`, "app/views/trigger_form.js")
}

func TestTriggerPassword(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const win = makeWindow();
const {context, $} = win;
const run = (code) => vm.runInContext(code, context);
load(context, process.argv[1]);
context.GoWorkerLogic = {needsMailServer: () => false};
context.errorText = () => "general";
context.mailErrorText = (message) => message === "refused" ? "wrong password" : null;
context.post = (body) => body;
context.loadTriggers = () => {};
const sent = [];
context.request = async (url, body) => { sent.push([url, body]); if (context.failure) throw context.failure; };
const fill = (address, server, password) => { for (const [name, value] of Object.entries({address, server, password, verifier: ""})) $("trigger-" + name).value = value; };
context.trigger = {source: "mail", mail: {address: "me@gmail.com", from: ["a@b.co"]}};

run('triggerForm = {source: "mail", trigger: null}');
fill("me@gmail.com", "", "");
run('syncTriggerMail()');
assert.equal($("trigger-password").required, true, "a new mailbox needs its password");
run('triggerForm = {source: "mail", id: "in", trigger}; syncTriggerMail()');
assert.equal($("trigger-password").required, false, "an edit keeps the password");
fill("me@gmail.com", "imap.other.com", "");
run('syncTriggerMail()');
assert.equal($("trigger-password").required, true, "another server needs it again");

(async () => {
  assert.equal(await run('saveTriggerPassword("in", trigger)'), true);
  assert.deepEqual(sent, [], "an empty password is not sent");
  fill("me@gmail.com", "", "abcd efgh");
  assert.equal(await run('saveTriggerPassword("in", trigger)'), true);
  assert.deepEqual(sent, [["./triggers/in/password", JSON.stringify({password: "abcd efgh"})]]);

  run('triggerForm = {source: "mail", trigger: null}');
  context.failure = {payload: {message: "refused"}};
  assert.equal(await run('saveTriggerPassword("in", trigger)'), false);
  assert.equal(run('triggerForm.id'), "in", "the form goes on with the saved trigger, so trying again adds no second one");
  assert.equal($("trigger-password").required, true);
  assert.equal($("trigger-save").disabled, false);
  assert.match($("trigger-error").textContent, /mail_kept/);
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/views/trigger_form.js")
}

func TestPublishedTriggerCannotBeCreatedByEditing(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
let opened = false;
context.currentConfig = { workflows: { deploy: {} }, triggers: {} };
context.publishConfig = () => { throw new Error("should not publish a missing trigger"); };
load(context, process.argv[1]);
context.showTriggerForm = () => { opened = true; };
const run = (code) => vm.runInContext(code, context);
run('openTriggerDialog("deploy", null, $("opener"))');
assert.equal(opened, false);
run('triggerForm = { id: "gone", workflow: "deploy" };');
run('publishTrigger("gone", { source: "schedule" }, "")').then(() => {
  assert.equal($("trigger-error").textContent, "triggers.error.gone");
}).catch((error) => { console.error(error); process.exit(1); });
`, "app/views/trigger_form.js")
}
