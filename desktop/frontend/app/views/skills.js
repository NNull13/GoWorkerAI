"use strict";

// The skills: guides in Markdown that a member reads when they help with its work. They are part of
// the configuration, so a member gets one with a press, and the same one can serve several.

const skillLimits = { files: 64, bytes: 256 * 1024 };
let skillForm = null;

// renderMemberSkills offers the skills in the form of a member.
function renderMemberSkills() {
  const field = $("member-skills");
  const given = parseCommaList(field.value);
  const rows = Object.entries(currentConfig?.skills ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([name, skill]) => {
    const box = build("input", { type: "checkbox", id: `member-skill-${name}`, checked: given.includes(name), onchange: () => giveSkills([name], box.checked) });
    return build("li", { className: "skill-row", "data-key": name },
      build("label", { htmlFor: box.id }, box, build("span", { className: "connection-tool-words" }, element("span", "", name), element("small", "", skill.description ?? ""))),
      flowButton("text-button", t("skills.open"), (event) => openSkill(name, event?.currentTarget)));
  });
  $("member-skills-list").replaceChildren(...rows);
  const unread = chosenProviders().filter(({ adapter }) => adapter === "antigravity").length > 0;
  $("member-skills-note").textContent = unread && given.length ? t("skills.unread", { provider: providerName("antigravity") }) : "";
}

// giveSkills marks the skills of the member in the form. It has them once the member is saved.
function giveSkills(names, given) {
  const field = $("member-skills");
  const others = parseCommaList(field.value).filter((name) => !names.includes(name));
  field.value = (given ? [...others, ...names] : others).join(", ");
  renderMemberSkills();
}

function skillUsers(name) {
  return Object.entries(currentConfig?.team ?? {}).filter(([member, { profile }]) => currentConfig.profiles?.[profile || member]?.skills?.includes(name)).map(([member]) => member);
}

// openSkill opens a skill, or a new one without a name.
function openSkill(name, opener) {
  const files = (currentConfig?.skills?.[name]?.files ?? []).map(({ path, data }) => ({ path, data: GoWorkerLogic.fromBase64(data) }));
  skillForm = { name, files: [] };
  fillSkill(name ? GoWorkerLogic.readSkill(files, name) : { name: "", description: "", body: "", extra: "", files: [] });
  $("skill-title").textContent = name || t("skills.new");
  $("skill-remove").hidden = !name;
  $("skill-open").hidden = Boolean(name);
  const users = name ? skillUsers(name) : [];
  $("skill-users").textContent = users.length ? t("skills.users", { who: joinNames(users) }) : "";
  const dialog = $("skill-dialog");
  dialog.onclose = () => { (opener?.isConnected ? opener : $("member-new-skill")).focus(); };
  dialog.showModal();
}

function fillSkill(skill) {
  Object.assign(skillForm, { extra: skill.extra, files: skill.files });
  for (const name of ["name", "description", "body"]) $(`skill-${name}`).value = skill[name];
  $("skill-files").textContent = skill.files.length ? t("skills.files", { files: skill.files.map(({ path }) => path).join(", ") }) : "";
  $("skill-error").textContent = "";
}

// skillProblem says what a skill lacks, "" when it can be kept.
function skillProblem(skill, previous = "") {
  if (!GoWorkerLogic.skillName(skill.name)) return t("skills.error.name");
  if (skill.name !== previous && currentConfig?.skills?.[skill.name]) return t("skills.error.taken", { name: skill.name });
  if (!skill.description.trim()) return t("skills.error.description", { name: skill.name });
  if ([...skill.description.trim()].length > 1024) return t("skills.error.long");
  if (!skill.body.trim()) return t("skills.error.body", { name: skill.name });
  const files = GoWorkerLogic.skillFiles(skill);
  if (files.length > skillLimits.files || files.reduce((sum, { data }) => sum + data.length, 0) > skillLimits.bytes) return t("skills.error.size", { name: skill.name });
  return "";
}

async function saveSkill(event) {
  event.preventDefault();
  const value = (name) => $(`skill-${name}`).value;
  const typed = value("name").trim();
  const skill = { name: GoWorkerLogic.skillName(typed) ? typed : GoWorkerLogic.slugOf(typed), description: value("description").trim(), body: value("body"), extra: skillForm.extra, files: skillForm.files };
  const problem = skillProblem(skill, skillForm.name);
  if (problem) {
    $("skill-error").textContent = problem;
    return;
  }
  const { name: previous } = skillForm;
  await publishSkills(GoWorkerLogic.withSkill(currentConfig, previous, skill), t("skills.saved", { name: skill.name }), () => {
    const had = parseCommaList($("member-skills").value).includes(previous);
    if (previous) giveSkills([previous], false);
    giveSkills([skill.name], !previous || had);
  });
}

async function publishSkills(config, message, after) {
  $("skill-save").disabled = true;
  await publishConfig(config, {
    opener: $("skill-save"),
    onPublished: async (response) => {
      await adoptConfig(response, config);
      if ($("skill-dialog").open) $("skill-dialog").close();
      after();
      setFeedback(message, "green");
    },
    onError: (error) => { $("skill-error").textContent = error?.payload?.message || errorText(error); },
  });
  $("skill-save").disabled = false;
}

// openSkillFiles reads what the person chose or dropped. One skill fills the form, to look at it
// before it is kept; several are kept at once.
async function openSkillFiles(chosen) {
  const files = await Promise.all(chosen.filter(({ path }) => !path.split("/").some((part) => part.startsWith("."))).map(async ({ path, file }) => ({ path, data: new Uint8Array(await file.arrayBuffer()) })));
  const found = GoWorkerLogic.skillsIn(files);
  const problem = !found.length ? t("skills.error.none") : found.length > 1 && found.map((skill) => skillProblem(skill)).find(Boolean);
  if (problem) {
    $("skill-error").textContent = problem;
    return;
  }
  if (found.length === 1) {
    fillSkill(found[0]);
    $("skill-name").focus();
    return;
  }
  const names = found.map(({ name }) => name);
  if (new Set(names).size < names.length) {
    $("skill-error").textContent = t("skills.error.twice");
    return;
  }
  await publishSkills(found.reduce((config, skill) => GoWorkerLogic.withSkill(config, "", skill), currentConfig), t("skills.saved_all", { names: joinNames(names) }), () => giveSkills(names, true));
}

const chosenFiles = (list) => [...list].map((file) => ({ path: file.webkitRelativePath || file.name, file }));

// droppedFiles walks the folders of a drop.
async function droppedFiles(transfer) {
  const walk = async (entry, at) => {
    const path = at + entry.name;
    if (entry.isFile) return [{ path, file: await new Promise((done, failed) => { entry.file(done, failed); }) }];
    const reader = entry.createReader(), inside = [];
    // A folder gives its entries in parts, until an empty one.
    for (let part = [""]; part.length;) inside.push(...part = await new Promise((done, failed) => { reader.readEntries(done, failed); }));
    return (await Promise.all(inside.map((one) => walk(one, `${path}/`)))).flat();
  };
  const entries = [...transfer.items].map((item) => item.webkitGetAsEntry?.()).filter(Boolean);
  return entries.length ? (await Promise.all(entries.map((entry) => walk(entry, "")))).flat() : chosenFiles(transfer.files);
}

function askRemoveSkill() {
  const { name } = skillForm;
  const users = skillUsers(name);
  openFlowDialog({
    title: t("skills.remove_title", { name }), text: users.length ? t("skills.remove_used", { who: joinNames(users) }) : t("skills.remove_text"),
    actions: [["action-danger", t("connections.remove"), () => publishSkills(GoWorkerLogic.withSkill(currentConfig, name, null), t("skills.removed", { name }), () => giveSkills([name], false))]],
    stay: t("leave.stay"), opener: $("skill-remove"),
  });
}

function initSkills() {
  $("member-new-skill").addEventListener("click", () => openSkill("", $("member-new-skill")));
  $("skill-form").addEventListener("submit", saveSkill);
  $("skill-remove").addEventListener("click", askRemoveSkill);
  for (const name of ["close", "cancel"]) $(`skill-${name}`).addEventListener("click", () => $("skill-dialog").close());
  for (const id of ["skill-file", "skill-folder"]) $(id).addEventListener("change", ({ target }) => {
    void openSkillFiles(chosenFiles(target.files));
    target.value = "";
  });
  takeFiles($("skill-open"), async (_, transfer) => openSkillFiles(await droppedFiles(transfer)));
}
