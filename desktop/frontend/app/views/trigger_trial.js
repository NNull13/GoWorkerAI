"use strict";

// "Try it" in the trigger form: what the trigger would do with the last commits,
// issues or mail, or its next times. It starts nothing and spends no tokens.

// trialRequest counts the trials of the open form, so a late answer is not shown.
let trialRequest = 0;

function clearTriggerTrial() {
  trialRequest++;
  $("trigger-trial").replaceChildren();
  const button = $("trigger-try");
  button.disabled = false;
  button.textContent = t("triggers.try");
}

async function tryTrigger() {
  const trigger = readTrigger();
  if (!trigger) return;
  clearTriggerTrial();
  const turn = trialRequest;
  const button = $("trigger-try");
  button.disabled = true;
  button.textContent = t("triggers.trying");
  const password = trigger.source === "mail" ? $("trigger-password").value : "";
  try {
    const trial = await request("./triggers/try", post(JSON.stringify({ id: triggerForm.id ?? undefined, trigger, password: password || undefined })));
    if (turn !== trialRequest) return;
    clearTriggerTrial();
    renderTriggerTrial(trigger.source, trial.items ?? []);
  } catch (error) {
    if (turn !== trialRequest) return;
    clearTriggerTrial();
    $("trigger-error").textContent = triggerErrorText(error);
  }
}

function renderTriggerTrial(source, items) {
  const starting = items.filter((item) => item.starts).length;
  const summary = !items.length ? t(`triggers.trial.none.${source}`)
    : source === "schedule" ? tn("triggers.trial.schedule", { count: items.length })
      : t("triggers.trial.summary", { count: starting, total: items.length });
  const list = element("ul", "trigger-trial-list");
  list.append(...items.map(trialRow));
  $("trigger-trial").replaceChildren(element("strong", "", summary), list, element("small", "", t("triggers.trial.note")));
  $("trigger-trial").scrollIntoView({ block: "nearest" });
}

// trialRow says what an item is and whether it starts a task. One that does opens to show the request.
function trialRow(item) {
  const row = element("li", `trigger-trial-item ${item.starts ? "tone-green" : "tone-neutral"}`);
  const date = item.at ? formatDate(item.at) : "";
  const head = element("span", "trigger-trial-head");
  const mark = element("span", "trigger-trial-mark", item.starts ? "✓" : "–");
  mark.setAttribute("aria-hidden", "true");
  head.append(mark, element("span", "trigger-trial-title", item.title || item.by || date));
  const notes = [item.starts ? t("triggers.trial.starts") : t(`triggers.reason.${item.reason}`), item.title && item.by, (item.title || item.by) && date];
  const note = element("small", "trigger-trial-note", notes.filter(Boolean).join(" · "));
  if (!item.starts) {
    row.append(head, note);
    if (item.detail) row.append(element("small", "trigger-trial-note", item.detail));
    return row;
  }
  const details = element("details");
  const opener = element("summary");
  opener.append(head, note, element("span", "trigger-trial-show", t("triggers.trial.show")));
  const inputs = element("dl", "trigger-trial-inputs");
  for (const [name, value] of Object.entries(item.inputs ?? {})) inputs.append(element("dt", "", inputLabelText(name)), element("dd", "", String(value)));
  details.append(opener, inputs);
  row.append(details);
  return row;
}
