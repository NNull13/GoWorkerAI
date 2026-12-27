"use strict";

// The code editor: a text area over the same lines in colour, so that writing, undoing and choosing are
// the ones of the browser. It checks nothing by itself: who uses it says which lines are wrong.

const codeWords = {
  go: /(\/\/.*$)|("(?:\\.|[^"\\])*"|`[^`]*`|'(?:\\.|[^'\\])+')|\b(package|import|type|struct|func|return|if|else|for|range|var|const|defer|switch|case|default|break|continue|map|go|nil|true|false)\b|\b(string|int|int64|float64|bool|error|any|byte)\b|\b(\d+(?:\.\d+)?)\b|\b([A-Za-z_]\w*)(?=\()/g,
  python: /(#.*$)|("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|\b(from|import|class|def|return|if|else|elif|for|while|in|is|with|as|raise|None|True|False|not|and|or|try|except|finally|pass|lambda)\b|\b(str|int|float|bool)\b|\b(\d+(?:\.\d+)?)\b|(@?\b[A-Za-z_]\w*)(?=\()/g,
};
const codeColours = ["comment", "text", "word", "type", "number", "call"];

// colourLine splits a line in pieces: its text, and the colour that it has, if any.
function colourLine(line, language) {
  const pieces = [];
  let at = 0;
  for (const found of line.matchAll(codeWords[language])) {
    if (found.index > at) pieces.push([line.slice(at, found.index), ""]);
    pieces.push([found[0], codeColours[found.slice(1).findIndex(Boolean)]]);
    at = found.index + found[0].length;
  }
  if (at < line.length) pieces.push([line.slice(at), ""]);
  return pieces;
}

// codeEditor returns the editor and what moves it. onInput gets each change, and onRun the keys that run.
function codeEditor({ label, helpId, onInput, onRun, onLine }) {
  let language = "go";
  let wrong = new Set();
  // Tab indents. After Escape it leaves the editor, as in the rest of the window.
  let leaving = false;
  // What the page writes is not a change of the person.
  let quiet = false;
  const area = build("textarea", { spellcheck: "false", autocomplete: "off", autocapitalize: "off", wrap: "soft", "aria-label": label, "aria-describedby": helpId });
  const lines = build("div", { "aria-hidden": "true" });
  const node = build("div", { className: "code" }, build("div", { className: "code-page" }, lines, area));

  function paint() {
    lines.replaceChildren(...area.value.split("\n").map((line, index) => {
      const row = build("div", { className: `code-line${wrong.has(index + 1) ? " is-wrong" : ""}`, "data-line": index + 1 });
      for (const [text, colour] of colourLine(line, language)) row.append(colour ? element("span", `code-${colour}`, text) : text);
      // An empty line keeps its height.
      if (!line) row.append("\u200b");
      return row;
    }));
    paintLine();
  }
  function paintLine() {
    const line = area.value.slice(0, area.selectionStart).split("\n").length;
    lines.querySelector(".is-here")?.classList.remove("is-here");
    lines.children[line - 1]?.classList.add("is-here");
    onLine?.(line);
  }
  // type keeps the undo of the browser, which a new value would lose.
  const type = (text) => document.execCommand?.("insertText", false, text);

  function indent(event, unit) {
    const { selectionStart: from, selectionEnd: to, value } = area;
    if (from === to && !event.shiftKey) {
      type(unit);
      return;
    }
    const start = value.lastIndexOf("\n", from - 1) + 1;
    const next = value.indexOf("\n", to);
    const end = next < 0 ? value.length : next;
    const moved = value.slice(start, end).split("\n").map((line) => (event.shiftKey ? line.replace(/^(\t| {1,4})/, "") : line && unit + line)).join("\n");
    area.setSelectionRange(start, end);
    type(moved);
    area.setSelectionRange(start, start + moved.length);
  }

  // replace changes the whole text, and undo still brings back what was there.
  function replace(source) {
    const at = Math.min(area.selectionStart, source.length);
    const before = document.activeElement;
    if (area.value) {
      quiet = true;
      area.focus({ preventScroll: true });
      area.select();
      type(source);
      quiet = false;
      if (before !== area) before?.focus?.({ preventScroll: true });
    }
    // An area that is not on the screen takes no typing.
    if (area.value !== source) area.value = source;
    area.setSelectionRange(at, at);
  }

  area.oninput = () => {
    paint();
    if (!quiet) onInput(area.value);
  };
  area.onkeyup = area.onclick = paintLine;
  area.onkeydown = (event) => {
    const unit = language === "go" ? "\t" : "    ";
    if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
      event.preventDefault();
      onRun();
    } else if (event.key === "Escape" && !leaving) {
      event.preventDefault();
      event.stopPropagation();
      leaving = true;
    } else if (event.key === "Tab" && !leaving) {
      event.preventDefault();
      indent(event, unit);
    } else if (event.key === "Enter" && !event.isComposing) {
      event.preventDefault();
      const { selectionStart: from, value } = area;
      const line = value.slice(value.lastIndexOf("\n", from - 1) + 1, from);
      type(`\n${line.match(/^\s*/)[0]}${/[{(:[]\s*$/.test(line) ? unit : ""}`);
      leaving = false;
    } else if (event.key !== "Tab" && event.key !== "Shift") {
      leaving = false;
    }
  };
  area.onblur = () => { leaving = false; };

  return {
    node,
    focus: () => area.focus(),
    set(source, nextLanguage) {
      language = nextLanguage;
      if (area.value !== source) replace(source);
      paint();
    },
    mark(numbers) {
      wrong = new Set(numbers);
      paint();
    },
    goTo(line) {
      const at = area.value.split("\n").slice(0, line - 1).reduce((sum, text) => sum + text.length + 1, 0);
      area.focus({ preventScroll: true });
      area.setSelectionRange(at, at);
      paintLine();
      lines.children[line - 1]?.scrollIntoView({ block: "center" });
    },
  };
}
