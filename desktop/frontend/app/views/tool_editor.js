"use strict";

// The editor of a tool made of code: the code on one side, and on the other what it is for, its examples
// and its keys. A change is kept as a draft by itself. The team gets it when the person turns it on.

// The open tool: what the person writes, what the daemon read in its code, and how each example went.
let toolEditor = null;
let toolCode = null;

const languageNames = { go: "Go", python: "Python" };
const numberTypes = ["integer", "decimal"];

function toolDraft() {
  const { description, language, source, outside, examples, unread } = toolEditor.draft;
  return { description, language, source, outside, examples, unread };
}

function openTool(name, { fresh = false } = {}) {
  const fn = toolbox.functions.find((one) => one.name === name);
  if (!fn) return;
  toolEditor = {
    fn, draft: structuredClone({ ...fn, unread: Boolean(fn.unread) }), results: [], open: 0, note: "", busy: "", giving: "", view: "code", checked: "", tone: "red", renaming: null,
    // A new tool that nobody touched leaves nothing behind.
    fresh, timer: 0, saving: null, dirty: false, tried: null,
  };
  toolCode = codeEditor({
    label: t("tools.code.label", { name }), helpId: "tool-code-help", onRun: () => void runTool(),
    onLine: (line) => { $("tool-line").textContent = t("tools.code.line", { line }); },
    onInput: (source) => {
      toolEditor.draft.source = source;
      toolChanged();
    },
  });
  takeFiles(toolCode.node, replaceToolCode);
  $("tool-code").replaceChildren(toolCode.node);
  toolCode.set(fn.source, fn.language);
  renderToolEditor();
  if (!$("tool-dialog").open) $("tool-dialog").showModal();
  toolCode.goTo(1);
}

// toolChanged keeps the draft a moment after the last change. What the examples gave is no longer true.
function toolChanged() {
  const editor = toolEditor;
  Object.assign(editor, { fresh: false, dirty: true, note: "", tone: "red", results: [] });
  for (const node of $("tool-panel").querySelectorAll(".example-result")) node.remove();
  for (const node of $("tool-panel").querySelectorAll(".example")) node.classList.remove("is-ok", "is-wrong");
  renderToolHead();
  clearTimeout(editor.timer);
  editor.timer = setTimeout(() => void saveTool(), 600);
}

// editorNamed waits for a new name, and answers whether the tool has the one on the screen.
async function editorNamed(editor) {
  return await editor.renaming !== false;
}

// saveTool keeps the draft now. It answers whether the daemon has what is on the screen.
async function saveTool({ renaming = false } = {}) {
  const editor = toolEditor;
  clearTimeout(editor.timer);
  if (!renaming) await editor.renaming;
  await editor.saving;
  if (!editor.dirty) return true;
  editor.dirty = false;
  editor.saving = request(`./functions/${editor.fn.name}`, post(JSON.stringify(toolDraft())));
  let changed = false;
  try {
    changed = adoptTool(editor, await editor.saving);
  } catch (error) {
    editor.dirty = true;
    if (editor === toolEditor) {
      editor.note = toolErrorText(error);
      renderToolHead();
    }
    return false;
  } finally {
    editor.saving = null;
  }
  return changed ? saveTool({ renaming }) : true;
}

// toolShape is what the code asks the panel to show.
function toolShape({ inputs, outputs, keys, network, rehearsable }) {
  return JSON.stringify([inputs, outputs, keys, network, rehearsable]);
}

// adoptTool takes what the daemon read in the code. The fields stay as they are while it says the same.
// It answers whether the draft changed to follow the code.
function adoptTool(editor, fn) {
  const prior = editor.fn;
  const shape = toolShape(prior);
  // Code that cannot be read says nothing of its fields, so the panel stays as it was.
  if (fn.problems.length && !fn.inputs.length && !fn.outputs.length) {
    const { inputs, outputs, keys, network, rehearsable } = prior;
    Object.assign(fn, { inputs, outputs, keys, network, rehearsable });
  }
  editor.fn = fn;
  const at = toolbox.functions.findIndex((one) => one.name === fn.name);
  if (at < 0) toolbox.functions.push(fn);
  else toolbox.functions[at] = fn;
  renderTools();
  if (editor !== toolEditor) return false;
  let changed = false;
  // The code that starts to reach outside acts outside, until the person says that it only reads.
  if (fn.network && !JSON.parse(shape)[3] && !editor.draft.outside) {
    editor.draft.outside = true;
    changed = true;
  }
  if (!fn.problems.length && toolShape(fn) !== shape && fitExamples(editor.draft.examples, prior, fn)) changed = true;
  editor.dirty ||= changed;
  toolCode.mark(fn.problems.map(({ line }) => line));
  renderToolHead();
  if (toolShape(fn) !== shape) renderToolPanel();
  return changed;
}

// fitExamples follows the fields of the code: one with a new name keeps its value, and one that is
// gone takes it away. It answers whether an example changed.
function fitExamples(examples, prior, fn) {
  const before = JSON.stringify(examples);
  const fit = (values, old, fields) => {
    if (!values) return;
    const has = (list, name) => list.some((field) => field.name === name);
    for (const [index, field] of old.entries()) {
      const now = fields[index];
      if (has(fields, field.name) || values[field.name] === undefined) continue;
      if (old.length === fields.length && now.type === field.type && !has(old, now.name)) values[now.name] = values[field.name];
    }
    for (const name of Object.keys(values)) if (!has(fields, name)) delete values[name];
  };
  for (const example of examples) {
    fit(example.input, prior.inputs, fn.inputs);
    fit(example.output, prior.outputs, fn.outputs);
    startSwitches(example, fn.inputs);
  }
  return JSON.stringify(examples) !== before;
}

// startSwitches gives "no" to the yes or no fields that go in, which is what the screen shows.
function startSwitches(example, inputs) {
  for (const { name, type, optional } of inputs) if (type === "boolean" && !optional) example.input[name] ??= false;
}

function toolLanguage() {
  return toolbox.languages.find(({ name }) => name === toolEditor.draft.language);
}

function toolProblemText({ code, message }) {
  return has(`tools.problem.${code}`) ? t(`tools.problem.${code}`) : message;
}

// ---- The top: its name, what is missing, and turning it on ----

// toolCompiled says whether this very code compiled. What is on always did.
function toolCompiled() {
  const { fn, draft, dirty, checked } = toolEditor;
  return checked === draft.source || (fn.published && !fn.draft && !dirty);
}

function toolSteps() {
  const { fn, draft, results } = toolEditor;
  const given = fn.keys.filter((key) => key.set).length;
  const passed = draft.examples.filter((example, index) => exampleState(example, results[index]) === "ok").length;
  const wrong = draft.examples.some((example, index) => exampleState(example, results[index]) === "wrong");
  const all = draft.examples.length;
  // What is on has passed its examples.
  const known = fn.published && !fn.draft && !toolEditor.dirty;
  return [
    ["code", fn.problems.length ? "wrong" : toolCompiled() ? "ok" : "todo", t("tools.step.code"), () => (fn.problems.length ? toolCode.goTo(fn.problems[0].line || 1) : toolCode.focus())],
    ["examples", known || all && passed === all ? "ok" : wrong ? "wrong" : "todo", all && !known ? t("tools.step.examples_of", { done: passed, all }) : t("tools.step.examples"), () => $("tool-examples").scrollIntoView({ block: "start" })],
    fn.keys.length > 0 && ["keys", given === fn.keys.length ? "ok" : "todo", t("tools.step.keys_of", { done: given, all: fn.keys.length }), () => $("tool-keys").scrollIntoView({ block: "start" })],
  ].filter(Boolean);
}

function showToolView(view) {
  toolEditor.view = view;
  $("tool-body").dataset.view = view;
  for (const button of $("tool-views").children) button.setAttribute("aria-pressed", String(button.dataset.view === view));
}

function renderToolHead() {
  const { fn, busy, dirty, draft, note } = toolEditor;
  const changed = fn.published && (fn.draft || dirty);
  const name = $("tool-name");
  if (document.activeElement !== name) name.value = fn.name;
  name.size = Math.max(6, name.value.length);
  // The members and the workflows know it by this name.
  name.readOnly = fn.published;
  $("tool-states").replaceChildren(...toolStates({ on: fn.published, changed }));
  $("tool-draft-note").hidden = fn.published;
  $("tool-steps").replaceChildren(...toolSteps().map(([id, state, text, go]) => buildButton(`tool-step is-${busy ? "busy" : state}`, [
    element("i", "", busy ? "" : { ok: "✓", wrong: "!" }[state] ?? ""), text, element("span", "sr-only", t(`tools.step.${state}`)),
  ], () => {
    showToolView(id === "code" ? "code" : "panel");
    go();
  })));
  const on = $("tool-on");
  on.hidden = fn.published && !changed;
  on.textContent = t(busy ? "tools.checking" : changed ? "tools.turn_on_changes" : "tools.turn_on");
  on.setAttribute("aria-busy", String(Boolean(busy)));
  $("tool-turn-off").hidden = !fn.published;
  $("tool-discard").hidden = !changed;
  $("tool-file-name").textContent = `${fn.name}.${draft.language === "go" ? "go" : "py"}`;
  const untouched = [toolSources.blankGo, toolSources.blankPython].includes(draft.source) && !fn.published;
  $("tool-language").hidden = !untouched;
  for (const button of $("tool-language").children) button.setAttribute("aria-pressed", String(button.dataset.language === draft.language));
  $("tool-replace").hidden = untouched;
  $("tool-problems").hidden = !fn.problems.length;
  $("tool-problems").replaceChildren(...fn.problems.map((problem) => buildButton("", [problem.line > 0 && element("b", "", t("tools.code.line", { line: problem.line })), element("span", "", toolProblemText(problem))], () => toolCode.goTo(problem.line || 1))));
  $("tool-saved").textContent = [languageNames[draft.language], fn.problems.length ? tn("tools.to_correct", { count: fn.problems.length }) : t(toolCompiled() ? "tools.no_errors" : "tools.not_compiled"), t(dirty ? "tools.saving" : "tools.saved")].join(" · ");
  renderToolNotes(note, changed);
}

function renderToolNotes(note, changed) {
  const { fn, draft } = toolEditor;
  const notes = [];
  const say = (tone, text, ...actions) => notes.push(build("div", { className: `tool-note tone-${tone}`, role: tone === "red" ? "alert" : "status" }, element("span", "", text), actions));
  const language = toolLanguage();
  if (language?.installed === false) {
    if (language.installing) say("blue", t("tools.go.getting"));
    else if (language.download) say("blue", t("tools.go.missing"), buildButton("action-button", t("tools.go.get", { size: formatNumber(Math.round(language.download / 1e6)) }), () => void installGo()));
    else say("blue", t(draft.language === "go" ? "tools.go.by_hand" : "tools.python.missing"));
  }
  if (draft.unread) {
    const hosts = [...new Set([...draft.source.matchAll(/https?:\/\/([\w.-]+)/g)].map((found) => found[1]))];
    const uses = [fn.network && t("tools.reads.net", { hosts: hosts.join(", ") || t("tools.reads.hidden") }), ...fn.keys.map(({ name }) => t("tools.reads.key", { key: name }))].filter(Boolean);
    say("amber", t("tools.reads.text", { uses: uses.join(", ") || t("tools.reads.nothing") }), buildButton("action-button", t("tools.reads.done"), () => {
      toolEditor.draft.unread = false;
      toolChanged();
      $("tool-on").focus();
    }));
  }
  if (note) say(toolEditor.tone, note);
  else if (changed) say("amber", t("tools.changed_note"));
  $("tool-notes").replaceChildren(...notes);
}

async function installGo() {
  const language = toolLanguage();
  language.installing = true;
  renderToolHead();
  try {
    await request("./languages/go/install", post("{}"));
    toolbox.languages = (await request("./functions")).languages;
    setFeedback(t("tools.go.done"), "green");
  } catch (error) {
    language.installing = false;
    if (toolEditor) toolEditor.note = toolErrorText(error);
  }
  if (toolEditor) renderToolHead();
}

// ---- The side: what it is for, the examples, the keys, and what it does outside ----

function renderToolEditor() {
  showToolView(toolEditor.view);
  renderToolHead();
  renderToolPanel();
}

function toolPart(id, title, action, ...content) {
  return build("section", { id: `tool-${id}` }, build("div", { className: "tool-part-head" }, element("h3", "", title), action), content);
}

function renderToolPanel() {
  const { fn, draft } = toolEditor;
  const held = $("tool-panel").contains(document.activeElement) ? document.activeElement.id : "";
  const purpose = build("textarea", { id: "tool-purpose", rows: 2, maxlength: 500, value: draft.description, placeholder: t("tools.for.example"), oninput: () => {
    draft.description = purpose.value;
    toolChanged();
  } });
  const run = buildButton("action-button", [t("tools.run"), element("kbd", "", "⌘↵")], () => void runTool(), { id: "tool-run" });
  const uses = toolUses(fn.name);
  $("tool-panel").replaceChildren(...[
    build("section", {}, build("label", { className: "form-field" }, element("span", "", t("tools.for.title")), purpose, element("small", "tool-hint", t("tools.for.hint")))),
    toolPart("examples", t("tools.examples.title"), run,
      !draft.examples.length && element("p", "tool-hint", t("tools.examples.none")), draft.examples.map(exampleCard),
      buildButton("text-button", t("tools.examples.add"), () => {
        toolEditor.open = draft.examples.push(newExample()) - 1;
        toolChanged();
        renderToolPanel();
        $("tool-panel").querySelector(".example.is-open .example-body :is(input, textarea, select)")?.focus();
      })),
    fn.keys.length > 0 && toolPart("keys", t("tools.keys.title"), null, fn.keys.map(toolKeyRow), element("p", "tool-hint", t("tools.keys.hint"))),
    fn.network && toolPart("reach", t("tools.reach.title"), null, outsideSwitch(), draft.outside && realTry()),
    toolPart("uses", t("tools.uses.title"), null, uses.length ? uses.map(([kind, who]) => element("p", "tool-use", `${who} · ${t(`tools.uses.${kind}`)}`)) : element("p", "tool-hint", t("tools.uses.none"))),
  ].filter(Boolean));
  // The keyboard stays where it was.
  if (held) $(held)?.focus();
}

function outsideSwitch() {
  const { draft } = toolEditor;
  return build("label", { className: "toggle-row" },
    build("span", { className: "toggle-copy" }, element("span", "toggle-title", t("tools.reach.outside")), element("small", draft.outside ? "toggle-desc" : "toggle-desc tool-outside", t(draft.outside ? "tools.reach.hint" : "tools.reach.off"))),
    build("input", { type: "checkbox", className: "toggle-input", checked: draft.outside, onchange: (event) => {
      draft.outside = event.target.checked;
      toolChanged();
      renderToolPanel();
      $("tool-reach").querySelector("input").focus();
    } }));
}

function newExample() {
  const example = { input: {} };
  startSwitches(example, toolEditor.fn.inputs);
  if (toolEditor.draft.outside) example.answer = { status: 200, body: "{}" };
  return example;
}

// textOf and valueOf turn a value into what the person writes, and back. An empty optional field has no value.
function textOf(value) {
  return value === undefined || value === null ? "" : String(value);
}

function valueOf(type, text) {
  if (type === "boolean") return text === "true";
  if (!numberTypes.includes(type)) return text;
  if (!text.trim()) return undefined;
  const number = Number(text.replace(",", "."));
  return Number.isFinite(number) ? number : text;
}

function exampleValue(id, field, value, change) {
  if (field.type === "boolean") {
    const select = build("select", { id, onchange: () => change(select.value === "true") }, value === undefined && option("", "—"), option("true", t("paths.true")), option("false", t("paths.false")));
    select.value = textOf(value);
    return select;
  }
  if (field.choices) {
    const select = build("select", { id, onchange: () => change(valueOf(field.type, select.value)) }, option("", t("flow.rule.choose")), field.choices.map((choice) => option(choice, choice)));
    select.value = textOf(value);
    return select;
  }
  const number = numberTypes.includes(field.type);
  const input = build(number ? "input" : "textarea", { id, rows: number ? undefined : 1, inputmode: number ? "decimal" : undefined, autocomplete: "off", spellcheck: "false", value: textOf(value), oninput: () => change(valueOf(field.type, input.value)) });
  return input;
}

// exampleState says how an example went. One that ran but says nothing of what must come out waits for the person.
function exampleState(example, result) {
  if (!result) return "";
  if (result.skipped) return "ok";
  if (!result.passed) return "wrong";
  return !example.fails && toolEditor.fn.outputs.some(({ name }) => !example.output?.[name]) ? "ask" : "ok";
}

function exampleLine(example) {
  const { inputs, outputs } = toolEditor.fn;
  const goes = inputs.map(({ name }) => textOf(example.input[name])).filter(Boolean).join(", ") || "…";
  const comes = example.fails ? `✕ ${example.error ?? ""}` : outputs.map(({ name }) => (example.output?.[name]?.is === "any" ? "✱" : textOf(example.output?.[name]?.value))).filter(Boolean).join(", ") || "…";
  return `${goes} → ${comes}`;
}

function exampleCard(example, index) {
  const { fn, draft, results, open } = toolEditor;
  const result = results[index];
  const state = exampleState(example, result);
  const id = (part) => `example-${index}-${part}`;
  const line = element("span", "", exampleLine(example));
  const edited = () => {
    toolChanged();
    line.textContent = exampleLine(example);
  };
  const redraw = () => {
    edited();
    renderToolPanel();
  };
  const top = build("button", { type: "button", className: "example-top", "aria-expanded": String(open === index), onclick: () => {
    toolEditor.open = open === index ? -1 : index;
    renderToolPanel();
    $("tool-panel").querySelectorAll(".example-top")[index].focus();
  } }, element("i", "example-mark", { ok: "✓", wrong: "✕", ask: "?" }[state] ?? String(index + 1)), line, icon("chevron"));
  const card = build("div", { className: `example${state ? ` is-${state}` : ""}${open === index ? " is-open" : ""}` }, top);
  if (open !== index) return card;

  const body = [element("h4", "", t("tools.examples.in"))];
  for (const field of fn.inputs) {
    body.push(build("div", { className: "example-field" }, build("label", { htmlFor: id(`in-${field.name}`) }, field.name),
      exampleValue(id(`in-${field.name}`), field, example.input[field.name], (value) => {
        if (value === undefined) delete example.input[field.name];
        else example.input[field.name] = value;
        edited();
      }), field.description && element("small", "", field.description)));
  }
  if (draft.outside && fn.network) {
    example.answer ??= { status: 200, body: "{}" };
    const status = build("input", { value: String(example.answer.status), inputmode: "numeric", className: "example-status", "aria-label": t("tools.examples.status"), oninput: () => {
      example.answer.status = Number(status.value) || 0;
      edited();
    } });
    const text = build("textarea", { id: id("answer"), rows: 2, spellcheck: "false", value: example.answer.body, oninput: () => {
      example.answer.body = text.value;
      edited();
    } });
    body.push(build("h4", {}, build("label", { htmlFor: id("answer") }, t("tools.examples.answer"))), build("div", { className: "example-answer" }, status, text), element("p", "tool-hint", t("tools.examples.answer_hint")));
  }
  body.push(build("div", { className: "segmented", role: "group", "aria-label": t("tools.examples.end") }, [[false, "tools.examples.out"], [true, "tools.examples.fails"]].map(([fails, key]) => buildButton("", t(key), () => {
    if (fails) example.fails = true;
    else delete example.fails;
    delete example.error;
    delete example.output;
    redraw();
  }, { id: id(fails ? "fails" : "gives"), "aria-pressed": String(Boolean(example.fails) === fails) }))));
  if (example.fails) {
    const error = build("input", { value: example.error ?? "", autocomplete: "off", oninput: () => {
      example.error = error.value;
      edited();
    } });
    body.push(build("label", { className: "form-field" }, element("span", "", t("tools.examples.error")), error));
  } else body.push(...fn.outputs.map((field) => expectRow(example, field, id(`out-${field.name}`), edited, redraw)));
  if (result) body.push(...exampleResult(example, result, index));
  body.push(buildButton("text-button example-remove", t("tools.examples.remove"), () => {
    draft.examples.splice(index, 1);
    toolEditor.open = Math.min(index, draft.examples.length - 1);
    redraw();
  }));
  card.append(build("div", { className: "example-body" }, body));
  return card;
}

// expectRow is one field that comes out, with how to compare it.
function expectRow(example, field, id, edited, redraw) {
  const expect = example.output?.[field.name];
  const is = expect?.is ?? "exactly";
  const set = (next) => {
    example.output = { ...example.output, [field.name]: next };
  };
  const how = build("select", { "aria-label": t("tools.compare.label", { name: field.name }), onchange: () => {
    set(how.value === "any" ? { is: "any" } : { is: how.value, value: expect?.value ?? (field.type === "string" ? "" : undefined) });
    redraw();
  } }, ["exactly", ...(field.type === "string" ? ["contains"] : []), "any"].map((one) => option(one, t(`tools.compare.${one}`))));
  how.value = is;
  const value = is !== "any" && exampleValue(id, field, expect?.value, (next) => {
    if (next === undefined) delete example.output?.[field.name];
    else set({ is, value: next });
    edited();
  });
  return build("div", { className: "example-field" }, build("label", { htmlFor: is === "any" ? undefined : id }, field.name), build("div", { className: "example-expect" }, how, value));
}

function outcomeText(output) {
  return toolEditor.fn.outputs.map(({ name }) => `${name} ${JSON.stringify(output?.[name])}`).join(", ");
}

function failureText({ error, late }) {
  return late ? t("tools.result.late") : t("tools.result.failed", { error });
}

// invalidText says why an example cannot run.
function invalidText(message, reason, name) {
  const type = [...toolEditor.fn.inputs, ...toolEditor.fn.outputs].find((field) => field.name === name)?.type;
  if (reason === "type" && numberTypes.includes(type)) return t(type === "integer" ? "tools.invalid.integer" : "tools.invalid.number", { name });
  return { no_value: t("tools.invalid.no_value", { name }), no_key: t("tools.invalid.no_value", { name }), unknown: t("tools.invalid.unknown", { name }) }[reason] ?? message;
}

// exampleResult says how an example went, and offers to accept what came out.
function exampleResult(example, { passed, skipped, invalid, reason, field, wrong = [], outcome }, index) {
  const say = (tone, text, accept) => build("div", { className: `example-result tone-${tone}`, role: "status" }, element("span", "", text), accept && buildButton("text-button", accept, () => {
    example.output = Object.fromEntries(toolEditor.fn.outputs.map(({ name }) => [name, example.output?.[name]?.is === "any" ? { is: "any" } : { is: "exactly", value: outcome.output[name] }]));
    toolChanged();
    renderToolPanel();
    $("tool-run").focus();
    void runTool();
  }));
  const nodes = [];
  if (skipped) nodes.push(say("blue", t("tools.result.skipped")));
  else if (invalid) nodes.push(say("red", invalidText(invalid, reason, field)));
  else if (exampleState(example, toolEditor.results[index]) === "ask") nodes.push(say("blue", t("tools.result.ask", { got: outcomeText(outcome.output) }), t("tools.result.accept")));
  else if (passed) nodes.push(say("green", t("tools.result.passed")));
  else if (outcome.error) nodes.push(say("red", failureText(outcome)));
  else if (example.fails) nodes.push(say("red", t("tools.result.not_failed", { got: outcomeText(outcome.output) })));
  else nodes.push(say("red", t("tools.result.differs", { got: wrong.map(({ field, got }) => `${field} ${got}`).join(", ") }), t("tools.result.correct")));
  if (outcome?.sent) nodes.push(build("details", { className: "example-result example-more" }, element("summary", "", t("tools.result.sent")), element("pre", "", outcome.sent.map(({ method, url, body }) => `${method} ${url}\n${body ?? ""}`).join("\n\n"))));
  if (outcome?.log) nodes.push(build("details", { className: "example-result example-more" }, element("summary", "", t("tools.result.log")), element("pre", "", outcome.log)));
  return nodes;
}

function toolKeyRow({ name, secret, set }) {
  const also = toolbox.functions.filter((fn) => fn.name !== toolEditor.fn.name && fn.keys.some((key) => key.secret === secret)).map((fn) => fn.name);
  const words = build("span", {}, element("code", "", name), element("small", set ? "" : "tool-outside", [t(set ? "tools.keys.kept" : "tools.keys.missing"), also.length && t("tools.keys.also", { tools: also.join(", ") })].filter(Boolean).join(" · ")));
  if (toolEditor.giving !== name) {
    return build("div", { className: set ? "tool-key" : "tool-key is-missing" }, words, buildButton("action-button", t(set ? "tools.keys.change" : "tools.keys.give"), () => {
      toolEditor.giving = name;
      renderToolPanel();
      $("tool-keys").querySelector("input").focus();
    }));
  }
  const value = build("input", { type: "password", autocomplete: "off", "aria-label": t("tools.keys.value", { key: name }), onkeydown: (event) => {
    if (event.key === "Enter") void keep();
  } });
  const keep = async () => {
    if (!value.value.trim()) return;
    try {
      await request(`./secrets/${encodeURIComponent(secret)}`, post(JSON.stringify({ value: value.value })));
      for (const fn of [...toolbox.functions, toolEditor.fn]) for (const key of fn.keys) if (key.secret === secret) key.set = true;
      toolEditor.giving = "";
      toolEditor.note = "";
    } catch (error) {
      toolEditor.note = toolErrorText(error);
    }
    renderToolHead();
    renderToolPanel();
    if (!toolEditor.note) ($("tool-keys").querySelector(".is-missing button") ?? $("tool-on")).focus();
  };
  return build("div", { className: "tool-key" }, words, build("div", { className: "tool-key-value" }, value, buildButton("action-button", t("tools.keys.keep"), () => void keep())));
}

// realTry offers one real use. The rehearsal proves the code; only this proves the key and the account.
function realTry() {
  const { tried } = toolEditor;
  return build("div", { className: "tool-real" },
    build("div", { className: "tool-key" }, element("small", "tool-hint", t("tools.real.note")), buildButton("action-button", t("tools.real.button"), () => void askRealTry())),
    tried && build("div", { className: `example-result tone-${tried.error ? "red" : "green"}`, role: "status" }, element("span", "", tried.error ? failureText(tried) : t("tools.real.worked", { got: outcomeText(tried.output) }))));
}

async function askRealTry() {
  const example = toolEditor.draft.examples.find((one) => !one.fails);
  if (!example) {
    toolEditor.note = t("tools.why.no_example");
    renderToolHead();
    return;
  }
  if (!await saveTool() || !readyToRun()) return;
  openFlowDialog({
    title: t("tools.real.title"),
    text: t("tools.real.text", { values: Object.entries(example.input).map(([name, value]) => `${name}: ${value}`).join(" · ") }),
    actions: [["action-primary", t("tools.real.do"), () => void tryForReal(example)]],
    opener: $("tool-reach").querySelector("button"),
  });
}

async function tryForReal(example) {
  const editor = toolEditor;
  editor.busy = "try";
  renderToolHead();
  try {
    editor.tried = await request(`./functions/${editor.fn.name}/try`, post(JSON.stringify({ input: example.input })));
  } catch (error) {
    editor.tried = { error: toolErrorText(error) };
  }
  editor.busy = "";
  if (editor !== toolEditor) return;
  renderToolHead();
  renderToolPanel();
}

// ---- Running, turning on and off ----

// readyToRun says whether the code can run at all, and shows what is in the way.
function readyToRun() {
  const { fn, draft } = toolEditor;
  if (fn.problems.length) {
    showToolView("code");
    toolCode.goTo(fn.problems[0].line || 1);
    return false;
  }
  if (draft.unread || toolLanguage()?.installed === false) {
    $("tool-notes").querySelector("button")?.focus();
    return false;
  }
  return true;
}

// runTool compiles the code and runs the examples. It answers whether they all passed.
async function runTool() {
  const editor = toolEditor;
  if (editor.busy || !await saveTool() || editor !== toolEditor || !readyToRun()) return false;
  editor.busy = "check";
  renderToolHead();
  let check = null;
  try {
    check = await request(`./functions/${editor.fn.name}/check`, post("{}"));
  } catch (error) {
    editor.note = toolErrorText(error);
  }
  editor.busy = "";
  if (editor !== toolEditor) return false;
  // The person can go on writing meanwhile, and then this is about another code.
  if (!check || editor.dirty) {
    renderToolHead();
    return false;
  }
  editor.draft.source = check.function.source;
  adoptTool(editor, { ...check.function, problems: check.problems });
  toolCode.set(check.function.source, check.function.language);
  toolCode.mark(check.problems.map(({ line }) => line));
  editor.checked = check.problems.length ? "" : check.function.source;
  editor.results = check.examples;
  const wrong = editor.draft.examples.findIndex((example, index) => exampleState(example, check.examples[index]) !== "ok");
  if (wrong >= 0) editor.open = wrong;
  renderToolHead();
  renderToolPanel();
  if (check.problems.length) {
    showToolView("code");
    toolCode.goTo(check.problems[0].line || 1);
    return false;
  }
  showToolView("panel");
  return check.passed && wrong < 0;
}

// whyNotOn says the one thing to do before the tool can be on, or "".
function whyNotOn() {
  const { fn, draft, results } = toolEditor;
  if (fn.problems.length) return t("tools.why.code");
  if (!draft.examples.length) return t("tools.why.no_example");
  const states = draft.examples.map((example, index) => exampleState(example, results[index]));
  const wrong = states.findIndex((state) => state !== "ok");
  if (wrong >= 0 && states[wrong] === "ask") toolEditor.tone = "blue";
  if (wrong >= 0) return t(states[wrong] === "ask" ? "tools.why.ask" : "tools.why.example", { number: wrong + 1 });
  const key = fn.keys.find(({ set }) => !set);
  if (key) {
    toolEditor.giving = key.name;
    return t("tools.why.key", { key: key.name });
  }
  return draft.description.trim() ? "" : t("tools.why.description");
}

async function turnToolOn() {
  const editor = toolEditor;
  if (editor.busy || !await editorNamed(editor)) return;
  Object.assign(editor, { note: "", tone: "red" });
  await runTool();
  if (editor !== toolEditor || editor.note || editor.draft.unread || toolLanguage()?.installed === false) return;
  const why = whyNotOn();
  if (why) {
    editor.note = t(editor.fn.published ? "tools.not_on_changes" : "tools.not_on", { why });
    renderToolHead();
    renderToolPanel();
    if (editor.giving) $("tool-keys").querySelector("input")?.focus();
    else if (!editor.draft.description.trim() && why === t("tools.why.description")) $("tool-purpose").focus();
    return;
  }
  await publishTool(false);
}

async function publishTool(confirm) {
  const editor = toolEditor;
  editor.busy = "on";
  renderToolHead();
  try {
    await request(`./functions/${editor.fn.name}/publish`, post(JSON.stringify({ confirm })));
  } catch (error) {
    editor.busy = "";
    if (error?.payload?.code === "AUTHORITY_CONFIRMATION" && !confirm) {
      openWorkflowAuthorityModal({ changes: error.payload.changes, stops: error.payload.stops, run: () => publishTool(true) });
    } else {
      editor.note = toolErrorText(error);
    }
    renderToolHead();
    return;
  }
  editor.busy = "";
  await loadTools();
  const name = editor.fn.name;
  const given = giveTool({ name, kind: "code" });
  setFeedback(t(given ? "tools.on_and_given" : "tools.is_on", { name }), "green");
  if (given) {
    $("tool-dialog").close();
    return;
  }
  const { results, checked } = editor;
  openTool(name);
  Object.assign(toolEditor, { results, checked });
  showToolView(editor.view);
  renderToolHead();
  renderToolPanel();
}

// takeToolOut takes the tool out of the configuration. The code stays as a draft, unless it is deleted.
async function takeToolOut(keep) {
  const editor = toolEditor;
  await editor.renaming;
  const { name, published } = editor.fn;
  const draft = toolDraft();
  clearTimeout(editor.timer);
  editor.dirty = false;
  const finish = async () => {
    try {
      if (keep) await request(`./functions/${name}`, post(JSON.stringify(draft)));
      else await request(`./functions/${name}/discard`, post("{}"));
    } catch (error) {
      editor.note = toolErrorText(error);
      renderToolHead();
      return;
    }
    editor.fresh = false;
    if (!keep) $("tool-dialog").close();
    await loadTools();
    if (keep) openTool(name);
    setFeedback(t(keep ? "tools.is_off" : "tools.deleted", { name }), "green");
  };
  if (!published) {
    await finish();
    return;
  }
  const config = GoWorkerLogic.withTool(currentConfig, name, null);
  await publishConfig(config, {
    opener: $("tool-menu").querySelector("summary"),
    onPublished: async (response) => {
      await adoptConfig(response, config);
      await finish();
    },
    onError: (error) => {
      editor.note = toolErrorText(error);
      renderToolHead();
    },
  });
}

// refuseInUse says where a tool is in use, because taking it out would stop work halfway.
function refuseInUse() {
  const uses = toolUses(toolEditor.fn.name);
  if (!uses.length) return false;
  openFlowDialog({
    title: t("tools.in_use.title", { name: toolEditor.fn.name }),
    text: t("tools.in_use.text", { places: uses.map(([kind, who]) => `${who} (${t(`tools.uses.${kind}`)})`).join(", ") }),
    actions: [], stay: t("tools.in_use.close"), opener: $("tool-menu").querySelector("summary"),
  });
  return true;
}

function askDeleteTool() {
  if (refuseInUse()) return;
  openFlowDialog({
    title: t("tools.delete.title", { name: toolEditor.fn.name }), text: t("tools.delete.text"),
    actions: [["action-danger", t("tools.delete.do"), () => void takeToolOut(false)]], opener: $("tool-menu").querySelector("summary"),
  });
}

async function discardToolChanges() {
  const editor = toolEditor;
  clearTimeout(editor.timer);
  await editor.saving;
  editor.dirty = false;
  try {
    await request(`./functions/${editor.fn.name}/discard`, post("{}"));
    await loadTools();
    openTool(editor.fn.name);
  } catch (error) {
    editor.note = toolErrorText(error);
    renderToolHead();
  }
}

// renameTool gives another name to a tool that was never on. It answers whether it has it.
async function renameTool() {
  const editor = toolEditor;
  const name = $("tool-name").value.trim();
  const old = editor.fn.name;
  if (name === old) {
    editor.note = "";
    renderToolHead();
    return true;
  }
  if (refuseInUse()) {
    $("tool-name").value = old;
    return false;
  }
  if (!/^[a-z][a-z0-9_]{0,47}$/.test(name) || freeToolName(name) !== name) {
    editor.note = t(/^[a-z][a-z0-9_]{0,47}$/.test(name) ? "connections.error.taken" : "tools.error.name");
    renderToolHead();
    return false;
  }
  if (!await saveTool({ renaming: true })) return false;
  try {
    const fn = await request(`./functions/${name}`, post(JSON.stringify(toolDraft())));
    await request(`./functions/${old}/discard`, post("{}"));
    toolbox.functions = toolbox.functions.filter((one) => one.name !== old);
    editor.note = "";
    editor.fresh = false;
    adoptTool(editor, fn);
    return true;
  } catch (error) {
    editor.note = toolErrorText(error);
    renderToolHead();
    return false;
  }
}

async function replaceToolCode(file) {
  const read = readToolFile(file.name, await file.text());
  if (!read) {
    toolEditor.note = t("tools.error.file");
    renderToolHead();
    return;
  }
  const { draft } = toolEditor;
  Object.assign(draft, { language: read.draft.language, source: read.draft.source, unread: true });
  if (read.draft.description) draft.description = read.draft.description;
  if (read.draft.examples.length) draft.examples = read.draft.examples;
  if (read.draft.outside !== null) draft.outside = read.draft.outside;
  toolCode.set(draft.source, draft.language);
  toolChanged();
  renderToolPanel();
}

function chooseToolLanguage(language) {
  const { draft } = toolEditor;
  draft.language = language;
  draft.source = toolSources[language === "go" ? "blankGo" : "blankPython"];
  toolCode.set(draft.source, language);
  toolChanged();
}

// closeTool keeps what is written, and forgets a new tool that nobody touched.
async function closeTool() {
  const editor = toolEditor;
  await editor.renaming;
  toolWanted = null;
  if (editor.fresh) {
    toolbox.functions = toolbox.functions.filter((fn) => fn.name !== editor.fn.name);
    await request(`./functions/${editor.fn.name}/discard`, post("{}")).catch(() => {});
  } else if (editor.dirty) await saveTool();
  toolEditor = null;
  toolCode = null;
  renderTools();
  refreshToolSteps();
}

function refreshToolsLanguage() {
  if (!toolsLoaded) return;
  renderTools();
  if (toolEditor) renderToolEditor();
}

function initToolEditor() {
  const menu = $("tool-menu");
  menuKeys(menu);
  $("tool-close").addEventListener("click", () => $("tool-dialog").close());
  $("tool-dialog").addEventListener("close", () => void closeTool());
  $("tool-on").addEventListener("click", () => void turnToolOn());
  $("tool-name").addEventListener("change", () => { toolEditor.renaming = renameTool(); });
  $("tool-discard").addEventListener("click", () => void discardToolChanges());
  $("tool-turn-off").addEventListener("click", () => { if (!refuseInUse()) void takeToolOut(true); });
  $("tool-delete").addEventListener("click", askDeleteTool);
  $("tool-export").addEventListener("click", () => void saveFile($("tool-file-name").textContent, toolFile(toolEditor.draft)));
  $("tool-language").replaceChildren(...Object.entries(languageNames).map(([language, name]) => buildButton("", name, () => chooseToolLanguage(language), { "data-language": language })));
  for (const button of $("tool-views").children) button.addEventListener("click", () => showToolView(button.dataset.view));
  $("tool-replace-file").addEventListener("change", (event) => {
    if (event.target.files[0]) void replaceToolCode(event.target.files[0]);
    event.target.value = "";
  });
}
