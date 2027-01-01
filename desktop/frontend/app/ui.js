"use strict";

function element(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = content;
  return node;
}

// patchChildren shows the nodes of next inside node and keeps the elements that are already there.
// Replacing them would lose the keyboard focus and a click pressed before the redraw and released
// after it. Rows of a list that changes carry data-key, so one row never turns into another.
// Handlers must be on* properties, and what they act on must show in the element, as text or as an
// attribute: an element that looks the same keeps the handlers it has.
function patchChildren(node, next) {
  const keys = new Set(next.map((fresh) => fresh.dataset?.key).filter(Boolean));
  next.forEach((fresh, index) => {
    let old = node.childNodes[index];
    while (old?.dataset?.key && !keys.has(old.dataset.key)) {
      old.remove();
      old = node.childNodes[index];
    }
    if (!old || old.dataset?.key !== fresh.dataset?.key) node.insertBefore(fresh, old ?? null);
    else if (old.nodeName !== fresh.nodeName) old.replaceWith(fresh);
    else if (!old.isEqualNode(fresh)) patchNode(old, fresh);
  });
  while (node.childNodes.length > next.length) node.lastChild.remove();
}

function patchNode(old, fresh) {
  if (fresh.nodeType === Node.TEXT_NODE) {
    old.data = fresh.data;
    return;
  }
  for (const { name } of [...old.attributes]) {
    if (!fresh.hasAttribute(name)) old.removeAttribute(name);
  }
  for (const { name, value } of fresh.attributes) {
    if (old.getAttribute(name) === value) continue;
    // The content security policy blocks a style attribute, but not its properties.
    if (name === "style") old.style.cssText = value;
    else old.setAttribute(name, value);
  }
  old.onclick = fresh.onclick;
  old.onkeydown = fresh.onkeydown;
  old.ontoggle = fresh.ontoggle;
  patchChildren(old, [...fresh.childNodes]);
}

function option(value, name = value) {
  const node = element("option", "", name);
  node.value = value;
  return node;
}

let hintCount = 0;

// addHint puts a small "i" next to the name of a field. It shows and hides the help, which a
// screen reader reads with the field either way.
function addHint(field, hint) {
  const title = field.querySelector("label, span");
  const control = field.querySelector("input:not([type=checkbox]), select, textarea");
  hint.id ||= `field-hint-${++hintCount}`;
  hint.classList.add("field-hint");
  hint.hidden = true;
  const button = element("button", "hint-button", "i");
  button.type = "button";
  // The names point at the title, so they follow it when its words change.
  title.id ||= `${hint.id}-title`;
  button.id = `${hint.id}-button`;
  button.setAttribute("aria-label", t("field.help"));
  button.setAttribute("aria-labelledby", `${button.id} ${title.id}`);
  button.setAttribute("aria-expanded", "false");
  button.setAttribute("aria-controls", hint.id);
  button.onclick = (event) => {
    // Inside a label the click would also reach its field.
    event.preventDefault();
    hint.hidden = !hint.hidden;
    button.setAttribute("aria-expanded", String(!hint.hidden));
  };
  const head = element("span", "field-head");
  title.replaceWith(head);
  head.append(title, button);
  if (control) {
    control.setAttribute("aria-describedby", hint.id);
    if (field.tagName === "LABEL") {
      // The label would name and press its first control, which is now the "i".
      control.id ||= `${hint.id}-control`;
      field.htmlFor = control.id;
      control.setAttribute("aria-labelledby", title.id);
    }
  }
  return button;
}

// initFieldHints gives the "i" to the fields written in the page.
function initFieldHints() {
  const buttons = [...document.querySelectorAll(".form-field > small.field-hint")].map((hint) => addHint(hint.parentElement, hint));
  onLanguageChange(() => {
    for (const button of buttons) button.setAttribute("aria-label", t("field.help"));
  });
}

function label(status) {
  if (has(`status.${status}`)) return t(`status.${status}`);
  if (has(`events.${status}`)) return t(`events.${status}`);
  return status.replaceAll("_", " ");
}

function taskStateWords(presentation, member) {
  if (member && presentation.icon === "start") return t("needs.works", { member });
  return presentation.textKey ? t(presentation.textKey) : label(presentation.statusKey);
}

function badge(status, handled = false, text = label(status)) {
  // A handled failure is closed: it keeps its status label but not the failure tone.
  const node = element("span", `badge tone-${handled ? "neutral" : statusTones[status] ?? "neutral"}`);
  const dot = element("span", "dot");
  dot.setAttribute("aria-hidden", "true");
  node.append(dot, text);
  return node;
}

function timestamp(value, format = formatDate) {
  const node = element("time", "numeric", format(value));
  node.dateTime = value;
  node.title = formatUTC(value);
  return node;
}

function formatDecimal(value, digits) {
  return new Intl.NumberFormat(languages[language], {
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(value);
}

function showUsage(value) {
  if (!value || value.known === false) return t("usage.unavailable");
  return [
    ["usage.input", value.tokens_in], ["usage.output", value.tokens_out],
    ["usage.cached", value.tokens_cached], ["usage.reasoning", value.tokens_reasoning],
  ].filter(([, count]) => count !== undefined && count !== null)
    .map(([name, count]) => `${t(name)} ${formatNumber(count)}`).join(" · ") || t("usage.unavailable");
}

function appendField(list, key, value, className) {
  const row = element("div");
  const detail = element("dd", className);
  detail.append(value ?? "—");
  row.append(element("dt", "", key), detail);
  list.append(row);
}

// inlineNodes gives `code` and **strong** their look. Strong words can hold code.
function inlineNodes(text) {
  return text.split(/(`[^`\n]+`|\*\*(?=\S)(?:`[^`\n]+`|[^*`\n])+(?<=\S)\*\*)/).filter(Boolean).map((piece) => {
    if (/^`.+`$/.test(piece)) return element("code", "", piece.slice(1, -1));
    if (!/^\*\*.+\*\*$/.test(piece)) return piece;
    const strong = element("strong");
    strong.append(...inlineNodes(piece.slice(2, -2)));
    return strong;
  });
}

// proseNode shows the words of an agent as text to read: headings, lists and code get their look, and
// a block of code keeps its lines.
function proseNode(text) {
  const node = element("div", "prose");
  text.split(/^```[^\n]*\n([\s\S]*?)^```[ \t]*$/m).forEach((part, index) => {
    if (index % 2) node.append(element("pre", "review-output", part));
    else if (part.trim()) {
      const words = element("p", "");
      words.append(...inlineNodes(part.trim().replace(/^#{1,6} +([^*\n]+)$/gm, "**$1**").replace(/^( *)[-*] +/gm, "$1• ")));
      node.append(words);
    }
  });
  return node;
}

// answerNodes shows what an agent said: its words, and the values that it handed over as a list.
function answerNodes(summary) {
  const { text, values } = GoWorkerLogic.splitAnswer(summary);
  const nodes = text ? [proseNode(text)] : [];
  if (values.length) {
    const list = element("dl", "answer-values");
    for (const [name, value] of values) {
      appendField(list, inputLabelText(name), Array.isArray(value) ? itemsNode(value) : valueText(value));
    }
    nodes.push(list);
  }
  return nodes;
}

function valueText(value) {
  return typeof value === "boolean" ? t(`paths.${value}`) : typeof value === "object" ? JSON.stringify(value) : String(value);
}

// itemsNode shows a list of things: what each one has, the first part as its name.
function itemsNode(items) {
  const list = element("ol", "answer-items");
  for (const item of items) {
    const parts = Object.values(typeof item === "object" ? item ?? {} : { item }).filter((value) => value !== null && value !== "").map(valueText);
    const row = element("li");
    row.append(element("strong", "", parts[0] ?? "—"), ...parts.slice(1).map((text) => proseNode(text)));
    list.append(row);
  }
  return list;
}

// menuKeys gives a details menu arrow navigation while keeping its native Tab order.
function menuKeys(menu) {
  menu.onkeydown = (event) => {
    const node = menu;
    if (event.key === "Escape" && node.open) {
      event.preventDefault();
      event.stopPropagation();
      node.open = false;
      node.firstChild.focus();
    }
    if (!["ArrowDown", "ArrowUp"].includes(event.key)) return;
    event.preventDefault();
    node.open = true;
    const buttons = [...node.querySelectorAll("button:enabled:not([hidden])")];
    const index = buttons.indexOf(event.target);
    const next = event.key === "ArrowDown" ? index + 1 : Math.max(index, 0) - 1;
    if (buttons.length) buttons[(next + buttons.length) % buttons.length].focus();
  };
}

// storedChoice and storeChoice keep a choice of the person in this window.
function storedChoice(key) {
  try {
    return localStorage.getItem(key) ?? "";
  } catch {
    return "";
  }
}

function storeChoice(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch {
    // Without storage the choice lasts until the window closes.
  }
}

// storedDrafts and storeDrafts keep what a person began and did not send: it outlives a reload of
// this window, and goes when the window closes.
function storedDrafts(key) {
  try {
    return JSON.parse(sessionStorage.getItem(key)) ?? {};
  } catch {
    return {};
  }
}

function storeDrafts(key, drafts) {
  try {
    if (Object.values(drafts).some((draft) => draft !== undefined)) sessionStorage.setItem(key, JSON.stringify(drafts));
    else sessionStorage.removeItem(key);
  } catch {
    // Without storage the drafts last until the window reloads.
  }
}

// askToDiscard asks before the changes of a form are lost. The button to keep them has the focus.
function askToDiscard(discard) {
  openFlowDialog({
    title: t("leave.title"),
    text: t("leave.text"),
    actions: [["action-danger", t("leave.discard"), discard]],
    stay: t("leave.stay"),
    opener: document.activeElement,
  });
  $("flow-dialog-actions").lastChild.focus();
}

// guardDrawer closes a drawer with its buttons and with Escape, and asks first when there is work to lose.
// Escape is taken at the key: a browser may let a page refuse the closing only once.
function guardDrawer(drawer, changed, closers) {
  const leave = (event) => {
    event.preventDefault();
    if (!changed()) {
      drawer.close();
      return;
    }
    askToDiscard(() => drawer.close());
  };
  for (const closer of closers) closer.addEventListener("click", leave);
  drawer.addEventListener("cancel", leave);
  drawer.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && !event.defaultPrevented && !event.isComposing) leave(event);
  });
}

// calmMotion says that the person asked their computer for less movement.
function calmMotion() {
  return matchMedia("(prefers-reduced-motion: reduce)").matches;
}

function taskTitle(task) {
  return GoWorkerLogic.taskTitle(task);
}

function retryButton(retry) {
  const button = element("button", "action-button", t("action.retry"));
  button.type = "button";
  button.onclick = retry;
  return button;
}

// For these codes the daemon's message says why (which rail, what it conflicts with), so it follows the text.
const DETAIL_CODES = new Set(["RAIL_BLOCKED", "CONFLICT"]);

// The daemon's message is a technical detail in English; known codes are shown in the selected language.
function formatAPIError(payload, status) {
  if (payload?.code?.startsWith("DAEMON_") && has(`errors.${payload.code}`)) {
    return [t(`errors.${payload.code}`), payload.log && t("errors.daemon_log", { log: payload.log })].filter(Boolean).join(" ");
  }
  if (payload?.code && has(`errors.${payload.code}`)) {
    const detail = DETAIL_CODES.has(payload.code) && payload.message ? ` ${payload.message}` : "";
    return `${t(`errors.${payload.code}`)}${detail} (${payload.code})`;
  }
  if (payload?.message) return payload.message;
  return t("errors.action_failed", { status });
}

// errorText formats at display time so a language switch applies to errors already stored.
function errorText(error, fallbackKey = "errors.backend_unreachable") {
  return error instanceof RequestError ? formatAPIError(error.payload, error.status) : t(fallbackKey);
}

let feedbackTimer = null;

// setFeedback says what just happened, over the page. An error stays until the next action.
function setFeedback(text, tone = "info") {
  const node = $("action-feedback");
  clearTimeout(feedbackTimer);
  if (text && tone !== "red") feedbackTimer = setTimeout(() => setFeedback(""), 6000);
  if (!text) {
    node.hidden = true;
    node.textContent = "";
    node.className = "action-feedback";
    node.hidePopover?.();
    return;
  }
  node.hidden = false;
  node.textContent = text;
  node.className = `action-feedback tone-${tone}`;
  // Shown again, it goes above the dialog that is open.
  node.hidePopover?.();
  node.showPopover?.();
}

// renderAuthorityChanges fills a <ul> with plain-language authority changes
// and the tasks the change would pause (textContent only).
function renderAuthorityChanges(list, changes, stops, stopped = "authority.stops") {
  list.replaceChildren();
  const items = GoWorkerLogic.authorityChangeItems(changes);
  if (items.length === 0) list.append(element("li", "", t("authority.change.generic")));
  for (const item of items) list.append(element("li", "", t(item.key, item.params)));
  if (Array.isArray(stops) && stops.length > 0) {
    list.append(element("li", "", t(stopped, { tasks: stops.join(", ") })));
  }
}

// acceptanceList shows the acceptance criteria of a task, one per line.
function acceptanceList(text) {
  const list = element("ul", "acceptance-list");
  list.append(...text.split("\n").map((line) => line.replace(/^\s*[-*•]\s*/, "").trim()).filter(Boolean).map((line) => element("li", "", line)));
  return list;
}

// build makes an element with its attributes, handlers and children. It leaves out what is empty or false.
function build(tag, attributes = {}, ...children) {
  const node = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) {
    if (value === undefined || value === false) continue;
    if (name.startsWith("on") || ["value", "checked", "open", "hidden", "className", "htmlFor"].includes(name)) node[name] = value;
    else node.setAttribute(name, value === true ? "" : value);
  }
  node.append(...children.flat(Infinity).filter((child) => child !== undefined && child !== null && child !== false));
  return node;
}

// actionName is how a person reads an action: the ones that GoWorkerAI brings have a name, and a tool its own.
function actionName(name) {
  return has(`action.name.${name}`) ? t(`action.name.${name}`) : name;
}

function buildButton(className, text, onclick, attributes = {}) {
  return build("button", { type: "button", className, onclick, ...attributes }, text);
}
