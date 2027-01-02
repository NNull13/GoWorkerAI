"use strict";

// heldOrder keeps the rows of a list where they are while a person points at it or has the focus in
// it, with the new ones last. What each row says goes on changing in place.
function heldOrder(list, rows, key) {
  if (!list.matches(":hover, :focus-within")) return rows;
  list.onpointerleave = list.onfocusout = cockpitSoon;
  const places = new Map([...list.children].map((item, i) => [item.dataset.key, i]));
  const place = (row) => places.get(key(row)) ?? places.size;
  return rows.toSorted((a, b) => place(a) - place(b));
}

function instrumentOption(key, label, selected, run) {
  const button = element("button", "instrument-option numeric", label);
  button.type = "button";
  button.dataset.key = key;
  button.setAttribute("aria-pressed", String(selected));
  button.onclick = run;
  return button;
}

// failureOf returns the task and its reason, including recorded output for out-of-scope checks.
function failureOf({ kind, item, taskId }) {
  const task = currentSnapshot.tasks.find(({ id }) => id === taskId);
  let reason = (kind === "delivery" ? item.reason : task?.reason || item.reason) || "";
  if (reason.startsWith("check_failed_out_of_scope:")) {
    const failed = taskEvents.get(taskId)?.findLast(({ kind, data }) =>
      kind === "check_failed" && data?.log && reason.endsWith(`; see ${data.log}`));
    if (failed?.data.output) reason += `\n${failed.data.output}`;
  }
  return { task, reason };
}

// failureLine is the line of a failed check that says what is wrong, to show under failureWords, or null.
function failureLine(row) {
  const line = GoWorkerLogic.checkFailure(failureOf(row).reason)?.line;
  return line ? element("code", "failure-line", line) : null;
}

// failureWords is why something failed, in one plain sentence. The raw output stays in the task.
function failureWords(row, unknown = t(row.kind === "delivery" ? "cockpit.why.delivery" : "cockpit.why.other")) {
  const { kind, item } = row;
  if (kind === "delivery") {
    const files = item.conflicts ?? [];
    if (files.length) {
      const names = files.slice(0, 2).map((path) => path.split(/[\\/]/).at(-1));
      if (files.length > 2) names.push(tn("crew.more_files", { count: files.length - 2 }));
      return t("cockpit.why.conflict", { files: joinNames(names) });
    }
  }
  if (kind === "trigger") return triggerErrorWords(item.reason);
  const { task, reason } = failureOf(row);
  const code = GoWorkerLogic.failureReason(reason)?.code;
  const check = GoWorkerLogic.checkFailure(reason);
  if (check) return t(check.key, check.params && { tests: joinNames(check.params.tests) });
  if (code === "setup") return t("cockpit.why.setup");
  if (has(`task.reason_code.${reason}`) || code) return GoWorkerLogic.firstLine(reasonText(reason, task), 160);
  return unknown;
}
