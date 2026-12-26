package main

import (
	"testing"
)

// The form follows a clone until it ends, keeps what the person typed when it fails, and stops it
// when the person leaves.
func TestCloneDialog(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
class RequestError extends Error { constructor(payload) { super(payload.message); this.payload = payload; } }
let answers = [];
let sent = [];
let hold = null;
Object.assign(context, {
  RequestError, post: (body) => body ?? "POST", setTimeout: (run) => setImmediate(run),
  inspectErrorText: (error) => error.payload?.code ?? "lost",
  chooseFolders: async ({ from, place }) => { assert.equal(from, "/repos"); assert.equal(place, true); return ["/other"]; },
  request: async (url, body) => {
    if (url === "./project/folders") return { path: "/home/me" };
    sent.push([url, body]);
    if (url.endsWith("/cancel")) return {};
    if (hold) await hold;
    const answer = answers.shift();
    if (answer instanceof Error) throw answer;
    return answer;
  },
});
load(context, ...process.argv.slice(1));
const dialog = $("clone-dialog");
dialog.showModal = () => { dialog.open = true; };
dialog.close = () => { dialog.open = false; dialog.onclose(); };
const settle = async () => { for (let turn = 0; turn < 30; turn++) await new Promise(setImmediate); };
const open = (from) => vm.runInContext("cloneRepository", context)(from);
const submit = async (url) => { $("clone-url").value = url; void $("clone-form").onsubmit({ preventDefault() {} }); await settle(); };
const running = { id: "1", running: true };
(async () => {
  let answer = open("");
  await settle();
  assert.equal($("clone-folder").value, "/home/me", "without a project it proposes where the list starts");
  await submit(" ");
  assert.equal($("clone-error").textContent, "clone.url_required");
  assert.equal(sent.length, 0);

  answers = [running, new RequestError({ code: "PROJECT_NO_ACCESS", message: "fatal: no" })];
  await submit("git@host:app");
  assert.equal($("clone-error").textContent, "PROJECT_NO_ACCESS");
  assert.equal($("clone-output").textContent, "fatal: no");
  assert.equal($("clone-detail").hidden, false);
  assert.equal($("clone-save").disabled, false, "it can be tried again");
  assert.equal($("clone-url").value, "git@host:app");

  answers = [running, running, new Error("network"), running, { id: "1", running: false, path: "/home/me/app" }];
  await submit("git@host:app");
  assert.equal(await answer, "/home/me/app", "a lost question does not end it");
  assert.equal(dialog.open, false);
  assert.equal(sent.some(([url]) => url.endsWith("/cancel")), false);
  assert.equal(sent[0][1], JSON.stringify({ url: "git@host:app", folder: "/home/me" }));

  answer = open("/repos");
  await $("clone-choose").onclick();
  assert.equal($("clone-folder").value, "/other");
  sent = [];
  answers = Array(40).fill(running);
  void submit("git@host:app");
  await new Promise(setImmediate);
  await new Promise(setImmediate);
  assert.equal($("clone-save").disabled, true);
  $("clone-cancel").onclick();
  assert.equal(await answer, "");
  assert.equal(sent.at(-1)[0], "./project/clones/1/cancel");
  answers = [new RequestError({ code: "PROJECT_CLONE_STOPPED" })];
  await settle();

  sent = [];
  answer = open("/repos");
  let release;
  hold = new Promise((resolve) => { release = resolve; });
  answers = [running];
  void submit("git@host:app");
  dialog.close();
  release();
  await settle();
  assert.equal(await answer, "");
  assert.equal(sent.at(-1)[0], "./project/clones/1/cancel", "it stops even if it started after the form closed");
})().catch((failure) => { console.error(failure); process.exit(1); });
`, "app/ui.js", "app/views/clone_dialog.js")
}
