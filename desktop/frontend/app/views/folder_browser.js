"use strict";

// The folders of the computer where GoWorkerAI runs. The dialog of the system shows them when there
// is one. In a browser there is none, and the page may be open on another computer, so it lists them itself.

// chooseFolders gives the paths that the person chooses, none when they cancel. from is the folder
// to start in, and single allows only one. With place it is any one folder, to put something in.
async function chooseFolders({ from = "", single = false, place = false } = {}) {
  try {
    return (await request("./project/choose", post())).paths;
  } catch (error) {
    if (error?.payload?.code !== "DIALOG_UNAVAILABLE") throw error;
  }
  return browseFolders(from, single, place);
}

function browseFolders(from, single, anyPlace) {
  const dialog = $("folders-dialog");
  const picked = new Set();
  let place = null;
  let asked = 0;

  const renderChoose = () => {
    if (anyPlace) {
      $("folders-choose").disabled = !place;
      $("folders-choose").textContent = t("folders.use");
      return;
    }
    $("folders-choose").disabled = !picked.size;
    $("folders-choose").textContent = picked.size && !single ? tn("folders.add", { count: picked.size }) : t("folders.none");
  };

  const pickBox = (path, name) => {
    const box = build("input", { type: "checkbox", checked: picked.has(path), "aria-label": t("folders.pick", { name }) });
    box.addEventListener("change", () => {
      if (single) picked.clear();
      if (box.checked) picked.add(path);
      else picked.delete(path);
      if (single) for (const other of $("folders-list").querySelectorAll("input")) other.checked = other === box && box.checked;
      renderChoose();
    });
    return build("label", {}, "Git", box);
  };

  const render = () => {
    $("folders-path").textContent = place?.path ?? "";
    $("folders-up").disabled = !place?.parent;
    $("folders-empty").hidden = !place || place.folders.length > 0;
    $("folders-list").replaceChildren(...[
      !anyPlace && place?.repository && build("li", {}, element("span", "folders-here", t("folders.here")), pickBox(place.path, place.path)),
      ...(place?.folders ?? []).map(({ name, path, repository }) => build("li", {}, buildButton("folders-open", name, () => void open(path)), !anyPlace && repository && pickBox(path, name))),
    ].filter(Boolean));
  };

  // open shows a folder, and reports whether it could. The one in view stays when it cannot.
  const open = async (path) => {
    const turn = ++asked;
    let next;
    try {
      next = await request("./project/folders", post(JSON.stringify({ path })));
    } catch (error) {
      if (turn === asked) $("folders-error").textContent = inspectErrorText(error);
      return false;
    }
    // A later click wins over a slower answer.
    if (turn !== asked) return true;
    place = next;
    $("folders-error").textContent = "";
    render();
    renderChoose();
    $("folders-list").scrollTop = 0;
    $("folders-path").focus();
    return true;
  };

  return new Promise((resolve) => {
    let chosen = [];
    $("folders-title").textContent = t(single || anyPlace ? "folders.title_one" : "folders.title");
    $("folders-hint").textContent = anyPlace ? t("folders.hint_place") : t(single ? "folders.hint_one" : "folders.hint");
    $("folders-error").textContent = "";
    $("folders-up").onclick = () => void open(place.parent);
    $("folders-choose").onclick = () => {
      chosen = anyPlace ? [place.path] : [...picked];
      dialog.close();
    };
    for (const name of ["close", "cancel"]) $(`folders-${name}`).onclick = () => dialog.close();
    dialog.onclose = () => {
      asked++;
      resolve(chosen);
    };
    render();
    renderChoose();
    dialog.showModal();
    // What the person typed may not be a folder yet.
    void open(from).then((ok) => ok || !from || !dialog.open || open(""));
  });
}
