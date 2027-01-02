"use strict";

// heldTasks maps each interrupted task without a decision to the project it holds.
function heldTasks(hub) {
  return new Map((hub.held ?? []).flatMap((project) => project.tasks.map((id) => [id, project.project])));
}

// The banner lists interrupted tasks that still need a recovery decision.
function renderRecoveryBanner(snapshot) {
  const banner = $("recovery-banner");
  const holds = heldTasks(snapshot.hub);
  const paused = Boolean(snapshot.hub.paused) && holds.size > 0;
  // One that is older than the tasks the window has read shows only its ID.
  const interrupted = [...holds.keys(), ...(snapshot.hub.retained ?? [])]
    .map((id) => snapshot.tasks.find((item) => item.id === id) ?? { id, workflow: "" });
  // The daemon says what each one allows: a parallel branch or a conflict resolution cannot be retried.
  const allowed = new Map((currentInbox?.items ?? []).map((item) => [item.task_id, item.next_actions ?? []]));
  const allows = (id, action) => Boolean(allowed.get(id)?.includes(`goworker recover ${action} ${id}`));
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
    [...holds],
    interrupted.map(({ id }) => [id, allowed.get(id)]),
    pendingRecoveryConfirm,
    pendingForceConfirm,
    language,
  ]);
  if (key === recoveryKey) return;
  recoveryKey = key;

  const title = paused ? "recovery.title" : holds.size ? "recovery.held_title" : "recovery.task_title";
  const subtitle = paused ? "recovery.subtitle" : holds.size ? "recovery.held_subtitle" : "recovery.task_subtitle";
  for (const [id, textKey] of [["recovery-title", title], ["recovery-subtitle", subtitle]]) {
    $(id).dataset.i18n = textKey;
    $(id).textContent = t(textKey);
  }
  $("recovery-hub-actions").hidden = !paused;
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
    const discardBtn = element("button", "action-button", t("recovery.discard"));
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
    for (const [action, button] of [["retry", retryBtn], ["keep", keepBtn], ["discard", discardBtn]]) {
      if (allows(item.id, action)) actions.append(button);
    }
    row.append(info, actions);

    if (pendingRecoveryConfirm?.id === item.id) {
      const action = pendingRecoveryConfirm.action;
      const confirmBar = element("div", "recovery-confirm");
      const msgKey = action === "discard" ? "recovery.confirm_discard" : "recovery.confirm_keep";
      const okBtn = element("button", `action-button ${action === "discard" ? "action-danger" : "action-primary"}`, t("recovery.confirm"));
      okBtn.type = "button";
      okBtn.onclick = async () => {
        pendingRecoveryConfirm = null;
        await sendAction(
          `./tasks/${encodeURIComponent(item.id)}/recovery/${action}`,
          undefined,
          (answer) => t(`recovery.done_${action}`, { id: item.id, branch: answer?.branch ?? "" })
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
