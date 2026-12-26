"use strict";

function renderWindowPicker() {
  const buttons = [];
  for (const hours of cockpitWindows) {
    const button = element("button", "cockpit-window-button", t("cockpit.window_option", { hours }));
    button.type = "button";
    button.setAttribute("aria-pressed", String(hours === cockpitWindowHours));
    button.onclick = () => {
      cockpitWindowHours = hours;
      renderCockpit(true);
    };
    buttons.push(button);
  }
  patchChildren($("cockpit-window"), buttons);
}

function renderIntake(intake) {
  $("cockpit-intake-empty").hidden = intake.total > 0;
  const rows = [];
  for (const group of intake.groups) {
    const item = element("li", "cockpit-intake-group");
    item.dataset.key = group.kind + "/" + group.name;
    const name = {
      you: () => t("cockpit.intake.you"),
      agent: () => t("cockpit.intake.agent"),
      trigger: () => t("cockpit.intake.trigger", { name: group.name }),
      token: () => t("cockpit.intake.token", { name: group.name }),
      coordinator: () => t("cockpit.intake.coordinator", { id: group.name }),
      workflow: () => t("cockpit.intake.workflow", { id: group.name }),
    }[group.kind]();
    const head = element("div", "cockpit-intake-head");
    head.append(element("strong", "", name), element("span", "numeric", tn("queue.count", { count: group.count })));
    item.append(head);
    for (const task of group.latest) {
      const open = element("button", "cockpit-link", `${task.id} · ${task.title}`);
      open.type = "button";
      open.dataset.key = task.id;
      open.setAttribute("aria-label", t("cockpit.alert.open_aria", { id: task.id }));
      open.onclick = () => openTask(task.id);
      item.append(open);
    }
    rows.push(item);
  }
  patchChildren($("cockpit-intake"), rows);
}

let logTab = "finished";

function renderFlightLog(input, force) {
  const { tasks, nowMs } = input;
  const region = $("flight-log");
  region.hidden = !tasks.length;
  if (region.hidden) return;
  const windowMs = cockpitWindowHours * 3600000;
  const finished = GoWorkerLogic.whoWorked({ ...input, windowMs, ready: GoWorkerLogic.readyIds(currentInbox) });
  const groups = GoWorkerLogic.groupDecisions(autonomyEvents.filter((event) => Date.parse(event.at) >= nowMs - windowMs), tasks);
  $("log-summary").textContent = tn("log.summary", {
    count: cockpitWindowHours, done: formatNumber(finished.rows.length),
    auto: formatNumber(groups.reduce((sum, group) => sum + group.entries.length, 0)),
  });
  const content = $("log-content");
  const toggle = $("log-toggle");
  toggle.onclick = () => {
    content.hidden = !content.hidden;
    toggle.setAttribute("aria-expanded", String(!content.hidden));
    renderCockpit(true);
  };
  // The newest goes on top, so the lists wait until the pointer is out of them.
  if (content.hidden || (!force && content.matches(":hover"))) return;
  renderWindowPicker();
  patchChildren($("log-tabs"), ["finished", "auto", "origin"].map((key) => {
    $("log-" + key).hidden = key !== logTab;
    return instrumentOption(key, t(`log.${key}`), key === logTab, () => {
      logTab = key;
      renderCockpit(true);
    });
  }));
  if (logTab === "finished") renderWhoWorked(finished);
  if (logTab === "auto") renderDecisions(groups);
  if (logTab === "origin") renderIntake(GoWorkerLogic.intake({ ...input, windowMs }));
}
