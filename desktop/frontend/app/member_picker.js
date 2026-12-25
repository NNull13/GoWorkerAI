"use strict";

// The picker of who does a step: a list with a face, a name and what each one can do.
// The select behind it holds the value, so the rest of the editor reads it as any other field.

// memberChoices lists what a step can name, in groups: the roles of the team, then its members and
// the profiles that nobody uses. The value starts with its kind, because a role and a profile can share a name.
function memberChoices(config, step) {
  const people = teamRoleCounts(config);
  const roles = teamRoles(config, step.role).map((value) => ({
    value: `role:${value}`, face: "", name: t("picker.any", { role: roleLabel(value) }),
    detail: people.has(value) ? tn("picker.people", { count: people.get(value) }) : t("picker.nobody"),
  }));
  const display = profileDisplayMap(config);
  const members = profileOptionsList(config, step.profile).map(({ value }) => {
    const profile = config?.profiles?.[value];
    const name = display.get(value)?.shortLabel ?? value;
    return {
      value: `profile:${value}`, face: name.slice(0, 2).toUpperCase(), name,
      detail: profile ? [t(GoWorkerLogic.providerLabelKey(profile.adapter)), t(GoWorkerLogic.permissionLabelKey(profile.access, profile.network))].join(" · ") : t("picker.gone"),
    };
  });
  return [[t("picker.roles"), roles], [t("picker.members"), members]].filter(([, choices]) => choices.length > 0);
}

function memberFace(choice) {
  const face = element("span", "member-avatar picker-face", choice?.face ?? "");
  face.setAttribute("aria-hidden", "true");
  if (!choice?.face) face.append(icon("agent"));
  return face;
}

function memberWords(choice) {
  const words = element("span", "picker-words");
  words.append(element("span", "picker-name", choice?.name ?? t("workflows.step.member_choose")));
  if (choice) words.append(element("span", "picker-detail", choice.detail));
  return words;
}

// memberPicker draws the button and its list over a select. A choice sets the select and says so to its listeners.
function memberPicker(select, groups) {
  const choices = groups.flatMap(([, some]) => some);
  const picker = element("div", "picker");
  const button = element("button", "member-picker");
  button.type = "button";
  button.setAttribute("role", "combobox");
  button.setAttribute("aria-haspopup", "listbox");
  const list = element("div", "picker-list");
  list.id = `${select.id}-list`;
  list.setAttribute("role", "listbox");
  list.setAttribute("aria-label", t("workflows.step.member_label"));
  list.hidden = true;
  button.setAttribute("aria-controls", list.id);
  const rows = [];
  for (const [name, some] of groups) {
    const heading = element("div", "palette-group", name);
    heading.setAttribute("role", "presentation");
    list.append(heading);
    for (const choice of some) {
      const row = element("div", "picker-row");
      row.id = `${list.id}-${rows.length}`;
      row.setAttribute("role", "option");
      row.append(memberFace(choice), memberWords(choice));
      const index = rows.push(row) - 1;
      row.onclick = () => choose(index);
      row.onpointermove = () => mark(index);
      list.append(row);
    }
  }

  let marked = 0, typed = "", typedAt = 0;
  const chosen = () => choices.findIndex(({ value }) => value === select.value);
  const draw = () => {
    const choice = choices[chosen()];
    button.replaceChildren(memberFace(choice), memberWords(choice));
    button.setAttribute("aria-label", [t("workflows.step.member_label"), choice?.name ?? t("workflows.step.member_choose"), choice?.detail].filter(Boolean).join(", "));
    rows.forEach((row, index) => row.setAttribute("aria-selected", String(index === chosen())));
  };
  const mark = (index) => {
    rows[marked]?.classList.remove("is-marked");
    marked = index;
    rows[marked].classList.add("is-marked");
    button.setAttribute("aria-activedescendant", rows[marked].id);
  };
  const show = (open) => {
    list.hidden = !open;
    button.setAttribute("aria-expanded", String(open));
    if (!open) {
      button.removeAttribute("aria-activedescendant");
      return;
    }
    typed = "";
    mark(Math.max(0, chosen()));
    list.scrollIntoView({ block: "nearest" });
    rows[marked].scrollIntoView({ block: "nearest" });
  };
  const choose = (index) => {
    select.value = choices[index].value;
    draw();
    show(false);
    button.focus();
    select.dispatchEvent(new Event("change", { bubbles: true }));
  };
  const step = (delta) => {
    mark((marked + delta + rows.length) % rows.length);
    rows[marked].scrollIntoView({ block: "nearest" });
  };
  // Letters go to the next name that starts with them, as in any list of the system.
  const find = (letter, now) => {
    typed = now - typedAt > 700 ? letter : typed + letter;
    typedAt = now;
    const found = choices.findIndex(({ name, value }) => [name, value.replace(/^\w+:/, "")].some((text) => GoWorkerLogic.plainText(text).startsWith(typed)));
    if (found >= 0) step(found - marked);
  };
  const moves = { ArrowDown: () => step(1), ArrowUp: () => step(-1), Home: () => step(-marked), End: () => step(rows.length - 1 - marked) };

  button.onclick = () => show(list.hidden);
  button.onblur = () => show(false);
  // The pointer never takes the focus from the button, or the list would close before the click.
  list.onpointerdown = (event) => event.preventDefault();
  button.onkeydown = (event) => {
    const { key } = event;
    if (list.hidden) {
      if (key !== "ArrowDown" && key !== "ArrowUp") return;
      event.preventDefault();
      show(true);
      return;
    }
    if (key === "Tab") return;
    const letter = key.length === 1 && key !== " " && !event.metaKey && !event.ctrlKey && !event.altKey;
    if (!letter && !moves[key] && !["Enter", " ", "Escape"].includes(key)) return;
    event.preventDefault();
    if (key === "Escape") show(false);
    else if (moves[key]) moves[key]();
    else if (letter) find(GoWorkerLogic.plainText(key), event.timeStamp);
    else choose(marked);
  };
  draw();
  show(false);
  button.disabled = choices.length === 0;
  select.hidden = true;
  picker.append(button, list);
  return picker;
}
