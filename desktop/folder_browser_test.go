package main

import (
	"testing"
)

// Without a dialog of the system, the page lists the folders and gives the ones that the person ticks.
func TestFolderBrowser(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
const refused = (code) => Object.assign(new Error(code), { payload: { code } });
const row = (path, repository) => ({ name: path.split("/").at(-1), path, repository });
const places = {
  "": { path: "/home/me", parent: "/home", repository: false, folders: [] },
  "/work": { path: "/work", parent: "/", repository: false, folders: [row("/work/api", true), row("/work/notes", false), row("/work/web", true)] },
  "/work/notes": { path: "/work/notes", parent: "/work", repository: false, folders: [] },
  "/work/api": { path: "/work/api", parent: "/work", repository: true, folders: [row("/work/api/cmd", false)] },
};
let dialogError = "DIALOG_UNAVAILABLE";
Object.assign(context, {
  post: (body) => body, tn: (key, { count }) => key + " " + count, inspectErrorText: (error) => error.payload.code,
  request: async (url, body) => {
    if (url === "./project/choose") {
      if (dialogError) throw refused(dialogError);
      return { paths: ["/native"] };
    }
    const place = places[JSON.parse(body).path];
    if (!place) throw refused("PROJECT_NOT_FOUND");
    return place;
  },
});
load(context, ...process.argv.slice(1));
const dialog = $("folders-dialog");
dialog.showModal = () => { dialog.open = true; };
dialog.close = () => { dialog.open = false; dialog.onclose(); };
const list = $("folders-list");
const all = (node) => [node, ...(node.children ?? []).flatMap(all)];
list.querySelectorAll = (tag) => all(list).filter((node) => node.tag === tag);
const settle = () => new Promise(setImmediate);
const start = async (options) => {
  context.options = options;
  const answer = vm.runInContext("chooseFolders(options)", context);
  await settle();
  return { answer };
};
const box = (path) => list.querySelectorAll("input").find(({ attributes }) => attributes["aria-label"].includes('"' + path + '"'));
const tick = (path, checked = true) => { const node = box(path); node.checked = checked; node.listeners.change(); };
const enter = async (name) => { all(list).find((node) => node.tag === "button" && node.children[0] === name).onclick(); await settle(); };
const same = (got, want, why) => assert.equal(JSON.stringify(got), JSON.stringify(want), why);
(async () => {
  let run = await start({ from: "/work" });
  assert.equal($("folders-path").textContent, "/work");
  assert.equal(list.children.length, 3);
  assert.equal(box("notes"), undefined, "only a repository can be ticked");
  assert.equal($("folders-choose").disabled, true);
  tick("web");
  await enter("api");
  tick("/work/api");
  $("folders-up").onclick();
  await settle();
  assert.equal(box("web").checked && box("api").checked, true, "the ticks stay from folder to folder");
  assert.equal($("folders-choose").disabled, false);
  assert.equal($("folders-choose").textContent, "folders.add 2");
  delete places["/work/api"];
  await enter("api");
  assert.equal($("folders-error").textContent, "PROJECT_NOT_FOUND");
  assert.equal($("folders-path").textContent, "/work", "the folder in view stays");
  $("folders-choose").onclick();
  same(await run.answer, ["/work/web", "/work/api"]);

  run = await start({ from: "/work", single: true });
  tick("web");
  tick("api");
  assert.equal(box("web").checked, false, "only one");
  $("folders-choose").onclick();
  same(await run.answer, ["/work/api"]);

  run = await start({ from: "/work", place: true });
  assert.equal(list.querySelectorAll("input").length, 0, "nothing to tick: the folder in view is the choice");
  await enter("notes");
  assert.equal($("folders-choose").disabled, false);
  $("folders-choose").onclick();
  same(await run.answer, ["/work/notes"]);

  run = await start({ from: "/typed/wrong" });
  assert.equal($("folders-path").textContent, "/home/me", "a wrong start goes home");
  assert.equal($("folders-empty").hidden, false);
  $("folders-cancel").onclick();
  same(await run.answer, []);

  dialogError = "";
  same(await (await start()).answer, ["/native"], "the dialog of the system goes first");
  dialogError = "BAD_REQUEST";
  await assert.rejects(vm.runInContext("chooseFolders()", context));
})().catch((failure) => { console.error(failure); process.exit(1); });
`, "app/ui.js", "app/views/folder_browser.js")
}
