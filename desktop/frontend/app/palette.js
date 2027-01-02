"use strict";

// The palette: one box that goes anywhere and starts anything. Cmd+K or Ctrl+K opens it.
let paletteChoice = 0;

// paletteCommands lists what a person can do now. What waits for them comes first.
function paletteCommands() {
  const tasks = currentSnapshot?.tasks ?? [];
  const waiting = (task) => ["awaiting_approval", "paused"].includes(task.status);
  const command = (group, kind, name, detail, run) => ({ group, kind, name, detail, run });
  return [
    ...tasks.filter(waiting).map((task) => command("palette.waiting", "approval", taskTitle(task), label(GoWorkerLogic.taskStatus(task)), () => openTask(task.id))),
    command("palette.do", "start", t("palette.new_task"), "", () => $("new-task-button").click()),
    command("palette.do", "decision", t("palette.new_flow"), "", () => { setTab("workflows"); $("workflow-new-button").click(); }),
    command("palette.do", "agent", t("palette.new_member"), "", () => { setTab("team"); $("team-add-card").click(); }),
    command("palette.do", "code", t("tools.new.title"), "", () => { setTab("tools"); openNewTool($("tools-add")); }),
    ...tabNames.map((name) => command("palette.go", "go", $("tab-" + name).textContent.trim(), "", () => { setTab(name); $("tab-" + name).focus(); })),
    command("palette.go", "go", t("notices.title"), "I", openNotices),
    command("palette.go", "go", t("settings.title"), "", openSettings),
    command("palette.go", "go", t("guide.copy"), "", () => { openSettings(); $("guide-copy").focus(); }),
    command("palette.go", "go", t("shortcuts.title"), "?", openShortcuts),
    ...Object.keys(currentConfig?.workflows ?? {}).map((name) => command("palette.flows", "decision", name, t("palette.edit"), () => { setTab("workflows"); openWorkflowEditor(name); })),
    ...tasks.filter((task) => !waiting(task)).map((task) => command("palette.tasks", "check", taskTitle(task), label(GoWorkerLogic.taskStatus(task)), () => openTask(task.id))),
  ];
}

function renderPalette() {
  const words = GoWorkerLogic.plainText($("palette-input").value).split(/\s+/).filter(Boolean);
  const found = paletteCommands().filter((command) => {
    const text = GoWorkerLogic.plainText(`${command.name} ${command.detail} ${t(command.group)}`);
    return words.every((word) => text.includes(word));
  }).slice(0, 12);
  paletteChoice = Math.max(0, Math.min(paletteChoice, found.length - 1));
  const rows = [];
  found.forEach((command, index) => {
    if (command.group !== found[index - 1]?.group) {
      const heading = element("li", "palette-group", t(command.group));
      heading.setAttribute("role", "presentation");
      rows.push(heading);
    }
    const row = element("li", `palette-row flow-${command.kind}`);
    row.id = `palette-row-${index}`;
    row.setAttribute("role", "option");
    row.setAttribute("aria-selected", String(index === paletteChoice));
    row.append(icon(command.kind), element("span", "palette-name", command.name), element("span", "palette-detail", command.detail));
    row.onclick = () => runPalette(command);
    row.onpointermove = () => {
      if (paletteChoice !== index) choosePalette(index);
    };
    rows.push(row);
  });
  $("palette-list").replaceChildren(...rows);
  $("palette-empty").hidden = found.length > 0;
  choosePalette(paletteChoice);
  return found;
}

function choosePalette(index) {
  paletteChoice = index;
  for (const row of $("palette-list").querySelectorAll("[role=option]")) row.setAttribute("aria-selected", String(row.id === `palette-row-${index}`));
  const row = $(`palette-row-${index}`);
  $("palette-input").setAttribute("aria-activedescendant", row?.id ?? "");
  row?.scrollIntoView({ block: "nearest" });
}

function runPalette(command) {
  $("palette").close();
  command.run();
}

function openPalette() {
  // Over another dialog it would leave a half-done form behind.
  if (document.querySelector("dialog[open]")) return;
  paletteChoice = 0;
  $("palette-input").value = "";
  renderPalette();
  $("palette").showModal();
  $("palette-input").focus();
}

const isMac = () => /Mac/.test(navigator.platform);

// openShortcuts shows every key that does something, on one sheet.
function openShortcuts() {
  const command = isMac() ? "⌘" : "Ctrl";
  const keys = [
    ["palette.open", [command, "K"]],
    ["notices.title", ["I"]],
    ["palette.new_task", ["N"]],
    ["approvals.approve", ["A"]],
    ["approvals.request_changes", ["C"]],
    ["approvals.reject", ["R"]],
    ["shortcuts.confirm", [command, "↵"]],
    ["shortcuts.move_step", [isMac() ? "⌥" : "Alt", "↑", "↓"]],
    ["shortcuts.back", ["Esc"]],
    ["shortcuts.title", ["?"]],
  ];
  const list = $("shortcuts-list");
  list.replaceChildren(...keys.map(([text, pressed]) => {
    const row = element("div");
    const value = element("dd");
    value.append(...pressed.map((key) => element("kbd", "", key)));
    row.append(element("dt", "", t(text)), value);
    return row;
  }));
  $("shortcuts-dialog").showModal();
}

function initPalette() {
  $("palette-button").prepend(icon("search"));
  $("palette-key").textContent = isMac() ? "⌘K" : "Ctrl K";
  $("palette-button").onclick = openPalette;
  $("palette-input").addEventListener("input", () => {
    paletteChoice = 0;
    renderPalette();
  });
  $("palette-input").addEventListener("keydown", (event) => {
    const count = $("palette-list").querySelectorAll("[role=option]").length;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      if (count) choosePalette((paletteChoice + (event.key === "ArrowDown" ? 1 : count - 1)) % count);
    } else if (event.key === "Enter" && !event.isComposing && count) {
      event.preventDefault();
      runPalette(renderPalette()[paletteChoice]);
    }
  });
  $("palette").addEventListener("click", (event) => {
    if (event.target === $("palette")) $("palette").close();
  });
  document.addEventListener("keydown", (event) => {
    if ((event.metaKey || event.ctrlKey) && !event.shiftKey && !event.altKey && event.key.toLowerCase() === "k") {
      event.preventDefault();
      if ($("palette").open) $("palette").close();
      else openPalette();
    }
  });
}
