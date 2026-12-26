"use strict";

// The form that clones a repository from its address into the computer where GoWorkerAI runs, with
// the access to Git that computer already has.

const cloneWait = 700;
// Failures that Git explains in its own words.
const gitFailures = ["PROJECT_NO_ACCESS", "PROJECT_UNREACHABLE", "PROJECT_HOST_CHANGED", "PROJECT_CLONE_FAILED"];

// followClone asks how a clone goes until it ends, and gives its folder.
async function followClone(id) {
  for (let missed = 0; ;) {
    await new Promise((resolve) => setTimeout(resolve, cloneWait));
    try {
      const view = await request(`./project/clones/${id}`);
      if (!view.running) return view.path;
      missed = 0;
    } catch (error) {
      // The clone goes on when one question gets lost on the way.
      if (error instanceof RequestError || ++missed > 5) throw error;
    }
  }
}

// cloneRepository gives the folder of the new clone, or "" when the person cancels. from is the
// folder that it proposes to keep it in.
function cloneRepository(from) {
  const dialog = $("clone-dialog");
  const [address, folder] = [$("clone-url"), $("clone-folder")];
  let id = "";
  let cloned = "";
  let closed = false;

  const show = (running) => {
    for (const name of ["url", "folder", "choose", "save"]) $(`clone-${name}`).disabled = running;
    $("clone-save").textContent = t(running ? "clone.running" : "clone.save");
  };
  const refuse = (message, detail = "") => {
    $("clone-error").textContent = message;
    $("clone-detail").hidden = !detail;
    $("clone-output").textContent = detail;
  };

  const save = async (event) => {
    event.preventDefault();
    refuse("");
    if (!address.value.trim()) {
      refuse(t("clone.url_required"));
      address.focus();
      return;
    }
    show(true);
    try {
      ({ id } = await request("./project/clones", post(JSON.stringify({ url: address.value, folder: folder.value }))));
      // The person closed the form before the clone had a number to stop it by.
      if (closed) stop();
      else cloned = await followClone(id);
    } catch (error) {
      if (closed) return;
      const { code, message } = error?.payload ?? {};
      refuse(inspectErrorText(error), gitFailures.includes(code) ? message : "");
    }
    if (closed) return;
    id = "";
    show(false);
    if (cloned) dialog.close();
  };
  const stop = () => void request(`./project/clones/${id}/cancel`, post()).catch(() => {});

  return new Promise((resolve) => {
    address.value = "";
    folder.value = from;
    refuse("");
    show(false);
    $("clone-form").onsubmit = save;
    $("clone-choose").onclick = async () => {
      refuse("");
      try {
        const [path] = await chooseFolders({ from: folder.value.trim(), place: true });
        if (path) folder.value = path;
      } catch (error) {
        refuse(errorText(error));
      }
    };
    for (const name of ["close", "cancel"]) $(`clone-${name}`).onclick = () => dialog.close();
    dialog.onclose = () => {
      closed = true;
      if (id && !cloned) stop();
      resolve(cloned);
    };
    dialog.showModal();
    address.focus();
    // Without a project to be beside, it goes where the list of folders starts.
    if (!from) void request("./project/folders", post(JSON.stringify({ path: "" }))).then(({ path }) => { folder.value ||= path; }, () => {});
  });
}
