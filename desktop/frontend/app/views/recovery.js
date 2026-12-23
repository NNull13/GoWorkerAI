"use strict";

// The banner shows while the hub is paused with interrupted tasks, or while an interrupted task holds
// its project; then only that project waits and the others keep running.
function renderRecoveryBanner(snapshot) {
  const banner = $("recovery-banner");
  const paused = Boolean(snapshot.hub.paused);
  const held = snapshot.hub.held || [];
  const holds = new Map(held.flatMap((project) => project.tasks.map((id) => [id, project.project])));
  const interrupted = snapshot.tasks.filter((item) => item.status === "interrupted" && (paused || holds.has(item.id)));
  const show = interrupted.length > 0;
  banner.hidden = !show;
  if (!show) {
    pendingRecoveryConfirm = null;
    pendingForceConfirm = false;
    recoveryKey = "";
    return;
  }
  const key = JSON.stringify([
    paused,
    held,
    interrupted.map((item) => item.id),
    pendingRecoveryConfirm,
    pendingForceConfirm,
    language,
  ]);
  if (key === recoveryKey) return;
  recoveryKey = key;

  for (const [id, textKey] of [["recovery-title", paused ? "recovery.title" : "recovery.held_title"],
    ["recovery-subtitle", paused ? "recovery.subtitle" : "recovery.held_subtitle"]]) {
    $(id).dataset.i18n = textKey;
    $(id).textContent = t(textKey);
  }
  $("recovery-hub-actions").hidden = !paused;
  $("recovery-held").replaceChildren(...held.map((project) => {
    const line = element("li", "", t("recovery.held_project", { project: project.project }));
    line.append(" ", element("code", "", project.next_actions[1]));
    return line;
  }));

  $("recovery-resume-button").onclick = () => sendAction("./resume", undefined, t("hub.resumed"));
  $("recovery-force-button").onclick = () => {
    pendingForceConfirm = true;
    renderRecoveryBanner(snapshot);
  };

  const forceBox = $("recovery-confirm-force");
  forceBox.hidden = !pendingForceConfirm;
  forceBox.replaceChildren();
  if (pendingForceConfirm) {
    const confirmForce = element("button", "action-button action-danger", t("recovery.confirm"));
    confirmForce.type = "button";
    confirmForce.onclick = async () => {
      pendingForceConfirm = false;
      await sendAction("./resume?force=true", undefined, t("recovery.forced"));
      renderRecoveryBanner(snapshot);
    };
    const cancelForce = element("button", "action-button", t("recovery.cancel"));
    cancelForce.type = "button";
    cancelForce.onclick = () => {
      pendingForceConfirm = false;
      renderRecoveryBanner(snapshot);
    };
    forceBox.append(element("span", "", t("recovery.confirm_force")), confirmForce, cancelForce);
  }

  const list = $("recovery-list");
  list.replaceChildren();
  for (const item of interrupted) {
    const row = element("li", "recovery-item");
    const info = element("div", "recovery-item-info");
    info.append(element("code", "", item.id), element("span", "", taskTitle(item)));
    if (holds.has(item.id)) info.append(element("span", "recovery-holds", t("recovery.holds", { project: holds.get(item.id) })));
    if (item.reason) info.append(element("span", "recovery-reason", reasonText(item.reason)));
    const actions = element("div", "recovery-item-actions");
    const discardBtn = element("button", "action-button action-danger", t("recovery.discard"));
    discardBtn.type = "button";
    discardBtn.onclick = () => {
      pendingRecoveryConfirm = { id: item.id, action: "discard" };
      renderRecoveryBanner(snapshot);
    };
    const keepBtn = element("button", "action-button", t("recovery.keep"));
    keepBtn.type = "button";
    keepBtn.onclick = () => {
      pendingRecoveryConfirm = { id: item.id, action: "keep" };
      renderRecoveryBanner(snapshot);
    };
    const retryBtn = element("button", "action-button action-primary", t("recovery.retry"));
    retryBtn.type = "button";
    retryBtn.onclick = () => sendAction(
      `./tasks/${encodeURIComponent(item.id)}/recovery/retry`,
      undefined,
      t("recovery.done_retry", { id: item.id })
    );
    actions.append(discardBtn, keepBtn, retryBtn);
    row.append(info, actions);

    if (pendingRecoveryConfirm?.id === item.id) {
      const action = pendingRecoveryConfirm.action;
      const confirmBar = element("div", "recovery-confirm");
      const msgKey = action === "discard" ? "recovery.confirm_discard" : "recovery.confirm_keep";
      const okBtn = element("button", "action-button action-danger", t("recovery.confirm"));
      okBtn.type = "button";
      okBtn.onclick = async () => {
        pendingRecoveryConfirm = null;
        await sendAction(
          `./tasks/${encodeURIComponent(item.id)}/recovery/${action}`,
          undefined,
          t(`recovery.done_${action}`, { id: item.id })
        );
        renderRecoveryBanner(snapshot);
      };
      const cancelBtn = element("button", "action-button", t("recovery.cancel"));
      cancelBtn.type = "button";
      cancelBtn.onclick = () => {
        pendingRecoveryConfirm = null;
        renderRecoveryBanner(snapshot);
      };
      confirmBar.append(element("span", "", t(msgKey, { id: item.id })), okBtn, cancelBtn);
      row.append(confirmBar);
    }
    list.append(row);
  }
}
