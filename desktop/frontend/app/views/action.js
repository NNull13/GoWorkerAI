"use strict";

// What an approval carries out: the action, the data that goes out, what it changes, and the actions
// before and after it. A person corrects the data here, leaves the action out, or says that it did happen.

// actionVerb is the button that carries out the action.
function actionVerb({ name, kind, why }) {
  if (["failed", "uncertain"].includes(why)) return t("action.again");
  if (Object.hasOwn(builtinActions, name)) return t(`action.do.${name}`);
  return t(["mail", "webhook"].includes(kind) ? "action.send" : "action.do", { name });
}

// actionFields are the values of the action with what it needs and does not have yet.
function actionFields({ name, data, required = [] }) {
  const inputs = builtinActions[name]?.inputs ?? stepTools().find((tool) => tool.name === name)?.inputs ?? [];
  const names = [...new Set([...inputs.map((input) => input.name), ...Object.keys(data ?? {}), ...required])];
  return names.map((field) => {
    const value = data?.[field];
    const input = inputs.find((one) => one.name === field);
    const type = Array.isArray(value) ? "list" : input?.type ?? { number: "decimal", boolean: "boolean" }[typeof value] ?? "string";
    return { ...input, name: field, type, value, needed: required.includes(field) };
  }).filter(({ value, needed, name: field }) => value !== undefined || needed || inputs.some((input) => input.name === field));
}

function isMissing(value) {
  return value === undefined || value === null || value === "" || (Array.isArray(value) && !value.length);
}

// actionData is the data to send: nothing when the person corrected nothing.
function actionData(action) {
  if (action.fixed || !Object.keys(actionEdits).length) return undefined;
  const data = { ...action.data, ...actionEdits };
  for (const [name, value] of Object.entries(data)) if (isMissing(value) && !Object.hasOwn(action.data ?? {}, name)) delete data[name];
  return JSON.stringify(data) === JSON.stringify(action.data) ? undefined : data;
}

// missingData names the first value that the action still needs.
function missingData(action) {
  return actionFields(action).find(({ name, value, needed }) => needed && isMissing(Object.hasOwn(actionEdits, name) ? actionEdits[name] : value))?.name ?? "";
}

// actionValue shows a value that nobody can change here.
function actionValue(value) {
  if (typeof value === "string") return value;
  if (Array.isArray(value) && value.every((item) => typeof item === "string")) return value.join(", ");
  return typeof value === "boolean" ? t(`paths.${value}`) : JSON.stringify(value);
}

function actionWhy({ why, detail }) {
  const text = t(`action.why.${why}`);
  return detail ? `${text} ${detail}` : text;
}

// actionList says which actions come before or after this one, in a line for each.
function actionList(label, rows) {
  return rows.length && build("div", { className: "action-chain" }, element("small", "", label), build("ol", {}, rows.map((row) => build("li", {}, row))));
}

// actionPanel is what a person reads and corrects before they decide. changed runs after each correction.
function actionPanel(action, changed) {
  const { target, done = [], next = [] } = action;
  const box = build("div", { className: "action-panel" });
  box.append(build("p", { className: `action-why${["failed", "uncertain", "changed"].includes(action.why) ? " is-problem" : ""}` }, actionWhy(action)));
  const before = actionList(t("action.done"), done.map(({ name, result }) => [icon("done"), " ", actionName(name), ...(result?.url ? [" · ", build("code", {}, result.url)] : [])]));
  if (before) box.append(before);
  if (action.about) box.append(element("p", "tool-hint", action.about));
  const place = target && build("div", {}, targetNode(shownTarget(action)));
  const fields = actionFields(action);
  if (fields.length) {
    box.append(build("div", { className: "action-data" }, fields.map((field) => {
      const id = `action-${field.name}`;
      const label = t(`action.field.${field.name}`) === `action.field.${field.name}` ? field.name : t(`action.field.${field.name}`);
      if (action.fixed) return field.value === undefined || field.value === "" ? null : build("div", { className: "example-field" }, element("label", "", label), build("span", {}, actionValue(field.value)));
      const value = Object.hasOwn(actionEdits, field.name) ? actionEdits[field.name] : field.value;
      const textBox = build("div", { className: "action-text" });
      const control = exampleValue(id, field, value, (edited) => {
        actionEdits[field.name] = edited;
        textBox.dataset.text = control.value;
        if (field.name === "branch") place?.replaceChildren(targetNode(shownTarget(action)));
        changed();
      });
      const isText = control.tagName === "TEXTAREA";
      if (isText) {
        control.rows = Math.min(12, Math.max(1, String(control.value ?? "").split("\n").length + Math.floor(String(control.value ?? "").length / 90)));
        // On a phone the style sheet lays out this copy of the text to give the field its height.
        textBox.dataset.text = control.value;
        textBox.append(control);
      }
      return build("div", { className: "example-field" }, build("label", { htmlFor: id }, label, field.needed && " *"), isText ? textBox : control);
    })));
  }
  if (place) box.append(place);
  const after = actionList(t("action.next"), next.map(({ name, asks }) => [actionName(name), " · ", t(`action.asks.${asks}`)]));
  if (after) box.append(after);
  return box;
}

// shownTarget is what the action changes, with the branch that a person wrote in its data. Without a
// name there, it is the one that the daemon uses.
function shownTarget({ target, data }) {
  if (!target.default_branch) return target;
  const { branch } = { ...data, ...actionEdits };
  return { ...target, branch: branch || target.default_branch };
}

// targetNode says what is there now and what the action leaves.
function targetNode({ url, title, branch, commit, before, after, checks, untested }) {
  const facts = [
    branch && build("code", {}, branch),
    before && after && t("action.becomes", { before: t(`action.state.${before}`), after: t(`action.state.${after}`) }),
    checks && t(`action.checks.${checks}`),
    commit && build("code", {}, commit.slice(0, 7)),
    untested && t("action.untested"),
  ].filter(Boolean);
  return build("div", { className: "action-target" }, title && element("strong", "", title), url && build("code", {}, url),
    facts.length > 0 && build("p", {}, facts.flatMap((fact, index) => (index ? [" · ", fact] : [fact]))));
}

// protectedField asks for the name of a protected branch, which is what lets the action change it.
function protectedField(branch) {
  return build("div", { className: "action-protected" }, build("label", { htmlFor: "action-protected" }, t("action.protected", { branch })),
    build("input", { id: "action-protected", type: "text", autocomplete: "off", spellcheck: "false", className: "reason-input" }));
}
