package main

import (
	"testing"
)

// The picker takes in several folders, each once, and keeps what the person types in each card.
func TestProjectPicker(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
class RequestError extends Error { constructor(payload) { super(payload.message); this.payload = payload; } }
const go = { id: "go", name: "Go", check: ["go", "test", "./..."] };
const known = (root, language) => ({ root, name: root.split("/").at(-1), subfolder: false, language, languages: [go] });
const folders = { "/work/api": known("/work/api", "go"), "/work/api/cmd": known("/work/api", "go"), "/old/api": known("/old/api", ""), "/work/web": known("/work/web", ""), "/old/tool": known("/old/tool", "go") };
Object.assign(context, {
  RequestError, has: () => true, post: (body) => body, option: (value, text) => ({ value, text }),
  GoWorkerLogic: require(process.argv[1]),
  request: async (url, body) => {
    if (url === "./project/choose") return { paths: context.paths };
    const found = folders[JSON.parse(body).path];
    if (!found) throw new RequestError({ code: "PROJECT_NOT_FOUND" });
    return found;
  },
});
load(context, ...process.argv.slice(2));
const picker = vm.runInContext('projectPicker("pick", { existing: () => ({ web: { root: "/work/web" } }) })', context);
const type = (path) => { $("pick-folder").value = path; return picker.settle(); };
const error = () => $("pick-folder-error").textContent;
const names = () => picker.projects().map(({ name }) => name).join(" ");
(async () => {
  assert.equal($("pick-list").hidden, true);
  assert.equal(await picker.settle(), true, "nothing typed is nothing to correct");
  context.paths = ["/work/api", "/old/api"];
  await $("pick-choose").listeners.click();
  await new Promise(setImmediate);
  assert.equal(names(), "api api-2", "two folders with one name");
  assert.equal(JSON.stringify(picker.projects().map(({ check }) => check)), JSON.stringify([["go", "test", "./..."], null]));
  assert.equal(await type("/work/api/cmd"), false);
  assert.match(error(), /projects.repeated.*\/work\/api/);
  assert.equal(await type("/work/web"), false, "the team has it");
  assert.equal(await type("/nowhere"), false);
  assert.match(error(), /PROJECT_NOT_FOUND/);
  assert.equal($("pick-folder").value, "/nowhere", "what the person typed stays to correct it");
  $("pick-check-1").value = "make test";
  $("pick-check-1").listeners.input();
  picker.render();
  assert.equal($("pick-check-1").value, "make test", "a redraw keeps the words");
  assert.equal(picker.projects()[1].check.join(" "), "make test");
  assert.equal(picker.fail("projects.api-2.check.argv", "no"), true);
  assert.equal(picker.fail("projects.other", "no"), false);
  context.cloneRepository = async (from) => { context.proposed = from; return context.cloned; };
  for (const [cloned, want] of [["", "api api-2"], ["/old/tool", "api api-2 tool"]]) {
    context.cloned = cloned;
    $("pick-clone").listeners.click();
    await new Promise(setImmediate);
    assert.equal(names(), want, "a clone joins the list, a cancelled one does not");
    assert.equal(context.proposed, "/old", "it goes beside the last project");
  }
  picker.clear();
  assert.equal(names(), "");
})().catch((failure) => { console.error(failure); process.exit(1); });
`, "logic.js", "app/ui.js", "app/views/folder_browser.js", "app/views/project_picker.js")
}
