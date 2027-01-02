"use strict";

const knownAdapters = ["codex", "claude", "antigravity", "fake"];

const drawerFieldMap = {
  name: { errorId: "error-member-name", controlId: "member-name", advanced: false },
  role: { errorId: "error-member-role", controlId: "member-role", advanced: false },
  description: { errorId: "error-member-description", controlId: "member-description", advanced: false },
  adapter: { errorId: "error-member-adapter", controlId: "member-provider-group", advanced: false },
  access: { errorId: "error-member-access", controlId: "member-access-group", advanced: false },
  network: { errorId: "error-member-network", controlId: "member-network", advanced: false },
  instructions: { errorId: "error-member-instructions", controlId: "member-instructions", advanced: false },
  model: { errorId: "error-member-model", controlId: "member-model", advanced: true },
  effort: { errorId: "error-member-effort", controlId: "member-effort", advanced: true },
  timeout: { errorId: "error-member-timeout", controlId: "member-timeout", advanced: true },
  isolation: { errorId: "error-member-isolation", controlId: "member-isolation", advanced: true },
  max_turns: { errorId: "error-member-max-turns", controlId: "member-max-turns", advanced: true },
  tools: { errorId: "error-member-tools", controlId: "member-tools", advanced: true },
  mcp: { errorId: "error-member-mcp", controlId: "member-mcp", advanced: true },
  skills: { errorId: "error-member-skills", controlId: "member-new-skill", advanced: false },
};

function setTeamFeedback(text, tone = "green") {
  const node = $("team-feedback");
  if (!text) {
    node.hidden = true;
    node.textContent = "";
    node.className = "action-feedback team-feedback";
    return;
  }
  node.hidden = false;
  node.textContent = text;
  node.className = `action-feedback team-feedback tone-${tone}`;
}

// memberProvidersText names what runs a member, and how several share the work.
function memberProvidersText(member) {
  const names = GoWorkerLogic.memberProviders(member).map(({ adapter }) => providerName(adapter));
  if (names.length === 1) return names[0];
  return member.adapter_strategy === "rotate" ? t("team.provider.in_turns", { names: joinNames(names) }) : names.join(" → ");
}

function providerName(adapter) {
  const key = GoWorkerLogic.providerLabelKey(adapter);
  return key === "team.provider.unknown" && adapter ? adapter : t(key);
}

function mergedTeamMembers() {
  const byName = new Map();
  for (const item of currentTeam?.members ?? []) {
    if (item?.name) byName.set(item.name, { ...item });
  }
  if (currentConfig?.team && typeof currentConfig.team === "object") {
    const profiles = currentConfig.profiles ?? {};
    for (const [name, entry] of Object.entries(currentConfig.team)) {
      const prev = byName.get(name) ?? { name };
      const prof = profiles[entry?.profile] ?? {};
      byName.set(name, {
        ...prev,
        name,
        role: entry?.role ?? prev.role ?? "",
        description: entry?.description ?? prev.description ?? "",
        profile: entry?.profile ?? prev.profile ?? name,
        adapter: prof.adapter ?? prev.adapter ?? "",
        model: prof.model ?? prev.model ?? "",
        alternates: prof.alternates ?? prev.alternates ?? [],
        adapter_strategy: prof.adapter_strategy ?? prev.adapter_strategy ?? "",
        access: prof.access || prev.access || "read_only",
        network: prof.network !== undefined ? Boolean(prof.network) : Boolean(prev.network),
      });
    }
    for (const existingName of Array.from(byName.keys())) {
      if (!Object.prototype.hasOwnProperty.call(currentConfig.team, existingName)) {
        byName.delete(existingName);
      }
    }
  }
  return Array.from(byName.values()).sort((a, b) => a.name.localeCompare(b.name));
}

const activityStyles = {
  working: { glyph: "start", tone: "blue", label: "outcome.working" },
  paused: { glyph: "pause", tone: "amber", label: "outcome.paused" },
  coordinating: { glyph: "parallel", tone: "blue", label: "crew.coordinates" },
  queued: { glyph: "schedule", tone: "neutral" },
  idle: { glyph: "done", tone: "neutral" },
};

function teamActivity() {
  return GoWorkerLogic.memberActivity({
    members: mergedTeamMembers(), tasks: currentSnapshot?.tasks ?? [], workflows: currentSnapshot?.workflows,
    eventsByTask: taskEvents, nowMs: Date.now(),
  });
}

function memberActivityText(activity) {
  const title = activity.title ?? "";
  let text;
  switch (activity.state) {
    case "working": {
      text = activity.stepTotal
        ? t("team.activity.working_step", { title, n: formatNumber(activity.stepNumber), total: formatNumber(activity.stepTotal) })
        : t("team.activity.working", { title });
      if (activity.elapsedMs !== null && activity.elapsedMs !== undefined) {
        text += ` · ${ageText(activity.elapsedMs)}`;
      }
      break;
    }
    case "paused":
      text = activity.resumeAt
        ? t("team.activity.paused_until", { title, time: dateFormatter({ hour: "2-digit", minute: "2-digit" }).format(new Date(activity.resumeAt)) })
        : t("team.activity.paused", { title });
      break;
    case "coordinating":
      text = t("team.activity.coordinating", { title });
      break;
    case "queued":
      return tn("team.activity.queued", { count: activity.queued });
    default:
      return t("team.activity.idle");
  }
  if (activity.others > 0) text += ` · ${tn("team.activity.more", { count: activity.others })}`;
  if (activity.queued > 0) text += ` · ${tn("team.activity.queued_after", { count: activity.queued })}`;
  return text;
}

// memberActivityNode keeps the short state as the button name and the task as its description.
function memberActivityNode(activity) {
  const state = activity?.state ?? "idle";
  const style = activityStyles[state];
  const node = element(activity?.taskId ? "button" : "p", `member-activity outcome tone-${style.tone}`);
  node.dataset.state = state;
  const glyph = element("span", "member-activity-glyph");
  glyph.setAttribute("aria-hidden", "true");
  glyph.append(icon(style.glyph));
  const detail = memberActivityText(activity ?? { state });
  node.append(glyph, element("span", "member-activity-text", style.label ? t(style.label) : detail));
  const since = state === "working" && Number.isFinite(activity.elapsedMs) ? ageText(activity.elapsedMs)
    : state === "paused" && activity.resumeAt ? t("crew.resume_at", { time: dateFormatter({ hour: "2-digit", minute: "2-digit" }).format(new Date(activity.resumeAt)) }) : "";
  if (since) node.append(element("small", "numeric", since));
  if (activity?.taskId) {
    node.type = "button";
    node.title = `${detail} · ${t("team.activity.open", { id: activity.taskId })}`;
    node.onclick = () => openTask(activity.taskId);
  }
  return node;
}

// memberWaits is the button of a member whose work waits for the person. One task opens; several lead to the board.
function memberWaits(waiting = []) {
  const button = element("button", "member-waits");
  button.type = "button";
  button.hidden = waiting.length === 0;
  button.append(icon("approval"), element("span", "", waiting.length ? tn("needs.member", { count: waiting.length }) : ""), icon("chevron"));
  button.onclick = () => waiting.length === 1 ? openTask(waiting[0].id) : setTab("work");
  return button;
}

// refreshTeamActivity updates the status without rebuilding the roster.
function refreshTeamActivity() {
  if (activeTab !== "team" || !teamConfigLoaded) return;
  const activity = teamActivity();
  const waiting = waitingMembers();
  for (const card of $("team-grid").querySelectorAll(".member-card-item")) {
    const name = card.dataset.member;
    const current = card.querySelector(".member-activity");
    const focused = current && current === document.activeElement;
    const next = memberActivityNode(activity.get(name));
    current?.replaceWith(next);
    card.querySelector(".member-waits")?.replaceWith(memberWaits(waiting.get(name)));
    if (focused && next.tagName === "BUTTON") next.focus({ preventScroll: true });
  }
}

function renderTeam() {
  renderTeamWork();
  const grid = $("team-grid");
  const empty = $("team-empty");
  const noConfig = $("team-no-config");
  const count = $("team-count");

  for (const card of grid.querySelectorAll(".member-card-item")) {
    card.remove();
  }

  $("team-loading").hidden = teamConfigLoaded || !$("team-error").hidden;
  if (!teamConfigLoaded) return;

  if (currentConfig === null) {
    count.textContent = tn("team.count", { count: 0 });
    noConfig.hidden = false;
    empty.hidden = true;
    grid.hidden = true;
    return;
  }

  noConfig.hidden = true;
  const members = mergedTeamMembers();
  count.textContent = tn("team.count", { count: members.length });
  empty.hidden = members.length > 0;
  grid.hidden = false;

  const activity = teamActivity();
  const waiting = waitingMembers();
  // Who waits for the person comes first, then who works, then who is paused.
  const place = ({ name }) => waiting.get(name)?.length ? 0 : { working: 1, coordinating: 1, paused: 2 }[activity.get(name)?.state] ?? 3;
  for (const member of [...members].sort((a, b) => place(a) - place(b))) {
    const card = element("article", "member-card member-card-item");
    card.dataset.member = member.name;
    card.dataset.role = GoWorkerLogic.standardRole(member.role ?? "");

    const identity = element("div", "member-identity");
    const avatar = element("span", "member-avatar", (member.name[0] || "?").toUpperCase());
    avatar.setAttribute("aria-hidden", "true");
    const titles = element("div", "member-titles");
    const name = element("h3", "member-name", member.name);
    name.title = member.name;
    titles.append(name);
    // A member called like its role says it once.
    const role = member.role ? roleLabel(member.role) : "—";
    if (role.toLowerCase() !== member.name.toLowerCase()) titles.append(element("p", "member-role", role));
    identity.append(avatar, titles);

    const status = element("div", "member-status");
    const live = memberActivityNode(activity.get(member.name));
    status.append(live, memberWaits(waiting.get(member.name)));

    const foot = element("div", "member-foot");
    const facts = element("p", "member-facts");
    const permission = element("span", "member-permission", t(GoWorkerLogic.permissionLabelKey(member.access, member.network)));
    facts.append(element("span", "", memberProvidersText(member)), permission);
    for (const fact of facts.children) fact.title = fact.textContent;
    const editBtn = element("button", "text-button member-edit-button", t("team.card.edit"));
    editBtn.type = "button";
    editBtn.dataset.editMember = member.name;
    editBtn.setAttribute("aria-label", t("team.card.edit_member", { name: member.name }));
    editBtn.addEventListener("click", () => openTeamDrawer(member.name, editBtn));
    foot.append(facts, editBtn);
    card.append(identity, status, memberPerformance(member.name, member.description), foot);

    grid.append(card);
  }
}

function parseCommaList(raw) {
  const out = [];
  const seen = new Set();
  for (const part of String(raw ?? "").split(",")) {
    const trimmed = part.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

function syncRadioCardClasses() {
  const form = $("team-drawer-form");
  for (const card of form.querySelectorAll(".provider-card, .permission-card")) {
    const input = card.querySelector("input");
    card.classList.toggle("is-selected", Boolean(input?.checked));
  }
  syncUsefulFields();
}

// A field that can change nothing for this member stays out, unless it already has a value.
function syncUsefulFields() {
  const { tools, mcp } = availableConfigItems();
  for (const [id, useful] of [
    ["member-effort", chosenProviders().some(({ adapter }) => adapter !== "fake")],
    ["member-tools", tools.length > 0], ["member-mcp", mcp.length > 0],
    ["member-max-turns", chosenProviders().every(({ adapter }) => adapter === "claude")], ["member-isolation", $("member-isolation").value !== "none"],
  ]) {
    const control = $(id);
    control.closest(".form-field").hidden = !useful && (id === "member-isolation" || !control.value.trim());
  }
}

function setRadioValue(groupName, value, fallback) {
  const form = $("team-drawer-form");
  const radios = Array.from(form.querySelectorAll(`input[name="${groupName}"]`));
  let matched = radios.find((radio) => radio.value === value);
  if (!matched && fallback) {
    matched = radios.find((radio) => radio.value === fallback);
  }
  for (const radio of radios) {
    radio.checked = radio === matched;
  }
  syncRadioCardClasses();
}

function selectedRadioValue(groupName) {
  const checked = $("team-drawer-form").querySelector(`input[name="${groupName}"]:checked`);
  return checked ? checked.value : "";
}

// chosenProviders lists what can run the member that the form edits, in order.
function chosenProviders() {
  return teamDrawerState?.providers ?? [];
}

// toggleProvider adds a provider at the end of the order, or takes it out. The
// simulated agent does no work, so it shares it with nobody. One always stays.
function toggleProvider(adapter, chosen) {
  const before = chosenProviders();
  const others = before.filter((provider) => provider.adapter !== adapter);
  if (!chosen) teamDrawerState.providers = others.length ? others : before;
  else {
    const partners = others.filter((provider) => adapter !== "fake" && provider.adapter !== "fake");
    teamDrawerState.providers = [...partners, { adapter, model: "" }];
  }
  renderProviders();
}

// renderProviders draws the choice of providers: the cards, and with several how
// they share the work, their order and the model of each one.
function renderProviders() {
  const providers = chosenProviders();
  const several = providers.length > 1;
  for (const box of $("member-provider-group").querySelectorAll('input[name="adapter"]')) {
    box.checked = providers.some(({ adapter }) => adapter === box.value);
  }
  $("member-strategy-group").hidden = !several;
  const model = $("member-model");
  model.closest(".form-field").hidden = several;
  model.replaceChildren(...(!several && providers.length ? [memberModelFields(providers[0], true)] : []));
  $("member-provider-order").replaceChildren(...(several ? providers.map(providerOrderRow) : []));
  renderEfforts();
  syncRadioCardClasses();
}

function providerOrderRow(provider, index) {
  const name = providerName(provider.adapter);
  const row = element("li", "provider-order-row");
  const position = element("span", "provider-order-number", String(index + 1));
  const model = memberModelFields(provider, false);
  const up = element("button", "icon-button", "↑");
  up.type = "button";
  up.disabled = index === 0;
  up.title = t("team.strategy.up", { name });
  up.setAttribute("aria-label", up.title);
  up.onclick = () => {
    const providers = chosenProviders();
    [providers[index - 1], providers[index]] = [providers[index], providers[index - 1]];
    renderProviders();
    $("member-provider-order").children[index - 1].querySelector(".model-choice :not([hidden]):is(input, select)").focus();
  };
  row.append(position, element("strong", "", name), model, up);
  return row;
}

const modelCatalogStates = new Set([
  "loading", "not_installed", "signed_out", "timed_out", "too_large", "empty", "invalid_output", "unavailable", "unsupported",
]);

// modelCatalogs keeps the last list of models that each provider gave.
const modelCatalogs = new Map();

// latestModelReads keeps the last read of each provider. A picker that is gone can still get its
// answer, which must not replace the list of the picker that took its place.
const latestModelReads = new Map();

// renderEfforts offers the efforts that the chosen models accept. A saved one that they do not
// accept stays chosen, but its option says so and cannot be chosen again.
function renderEfforts() {
  const { effort } = teamDrawerState;
  const { offered, byDefault } = GoWorkerLogic.memberEfforts(chosenProviders(), modelCatalogs);
  const named = (value) => t(`team.effort.${value}`);
  const options = [modelOption("", byDefault ? t("team.effort.default_named", { effort: named(byDefault) }) : t("team.effort.default")),
    ...offered.map((value) => modelOption(value, named(value)))];
  if (effort && !offered.includes(effort)) {
    const missing = modelOption(effort, t("team.effort.missing", { effort: named(effort) }));
    missing.disabled = true;
    options.push(missing);
  }
  const select = $("member-effort");
  select.replaceChildren(...options);
  select.value = effort;
  select.onchange = () => {
    teamDrawerState.effort = select.value;
  };
}

function modelOption(value, label) {
  const option = element("option", "", label);
  option.value = value;
  return option;
}

// modelChoice keeps the typed ID while the catalog is read or refreshed.
function modelChoice(label, value, onChange, remove) {
  const row = element("div", "model-choice");
  const select = element("select");
  const input = element("input");
  input.type = "text";
  input.autocomplete = "off";
  input.spellcheck = false;
  input.placeholder = t(remove ? "team.models.id" : "team.field.model_placeholder");
  input.value = value;
  for (const control of [select, input]) {
    control.dataset.modelChoice = "true";
    control.setAttribute("aria-label", label);
    control.setAttribute("aria-describedby", "error-member-model");
  }
  select.onchange = () => {
    value = input.value = select.value;
    onChange(value);
  };
  input.oninput = () => {
    value = input.value.trim();
    onChange(value);
  };
  row.append(select, input);
  if (remove) row.append(buildButton("text-button", t("team.models.remove"), remove, {
    "aria-label": t("team.models.remove_named", { name: label }),
  }));
  function update(models) {
    const typing = document.activeElement === input;
    if (models.length && typing) {
      input.onblur = () => update(models);
      return;
    }
    input.onblur = null;
    const selecting = document.activeElement === select;
    select.hidden = !models.length;
    input.hidden = !select.hidden;
    if (select.hidden) {
      if (selecting) input.focus();
      return;
    }
    const options = [];
    if (!remove) {
      options.push(modelOption("", t("team.field.model_default")));
    } else if (!value) {
      const placeholder = modelOption("", t("team.models.choose"));
      placeholder.disabled = true;
      options.push(placeholder);
    }
    for (const { id, name } of models) options.push(modelOption(id, name === id ? id : name + " (" + id + ")"));
    if (value && !models.some(({ id }) => id === value)) {
      options.push(modelOption(value, t("team.models.missing", { id: value })));
    }
    select.replaceChildren(...options);
    select.value = value;
  }
  return { row, update, focus: () => (select.hidden ? input : select).focus() };
}

function memberModelFields(provider, allowMultiple) {
  const name = providerName(provider.adapter);
  const box = element("div", "provider-order-model form-field");
  const choices = element("div", "model-choices");
  const controls = element("div", "model-controls");
  const status = element("small", "field-hint");
  status.setAttribute("role", "status");
  const canRead = knownAdapters.includes(provider.adapter) && provider.adapter !== "fake";
  let state = canRead ? "loading" : "unsupported";
  let models = [];
  let pickers = [];
  const refresh = buildButton("text-button", t("team.models.refresh"), () => void read(true), {
    "aria-label": t("team.models.refresh_named", { name }),
  });
  const add = buildButton("text-button", t("team.models.add"), () => {
    provider.models ??= [provider.model];
    provider.models.push("");
    drawChoices();
    pickers.at(-1).focus();
  });
  controls.append(refresh, add);
  box.append(choices, status, controls);

  function updateAdd() {
    add.hidden = !allowMultiple || !provider.model || (provider.models?.length ?? 1) >= 4;
  }

  function drawChoices() {
    const list = allowMultiple ? provider.models : null;
    pickers = (list?.length ? list : [provider.model]).map((value, index) => modelChoice(
      list?.length > 1 ? t("team.models.position", { name, number: index + 1 }) : t("team.field.model_of", { name }),
      value,
      (id) => {
        if (provider.models?.length) provider.models[index] = id;
        if (!index) provider.model = id;
        updateAdd();
        renderEfforts();
      },
      list?.length > 1 ? () => {
        list.splice(index, 1);
        provider.model = list[0];
        drawChoices();
        renderEfforts();
        pickers[Math.min(index, pickers.length - 1)].focus();
      } : null,
    ));
    choices.replaceChildren(...pickers.map(({ row }) => row));
    for (const picker of pickers) picker.update(models);
    updateAdd();
  }

  function showState() {
    status.textContent = state === "ok" ? "" : t(`team.models.${state}`);
    refresh.hidden = !canRead;
    refresh.setAttribute("aria-disabled", String(state === "loading"));
  }

  async function read(force) {
    if (force && state === "loading") return;
    state = "loading";
    showState();
    const thisRead = Symbol(provider.adapter);
    latestModelReads.set(provider.adapter, thisRead);
    try {
      const report = await request("./models/" + encodeURIComponent(provider.adapter) + (force ? "?refresh=1" : ""));
      const catalog = report.providers?.find(({ id }) => id === provider.adapter);
      models = catalog?.state === "ok" ? catalog.models ?? [] : [];
      state = models.length ? "ok" : modelCatalogStates.has(catalog?.state) ? catalog.state : "unavailable";
    } catch {
      models = [];
      state = "unavailable";
    }
    showState();
    for (const picker of pickers) picker.update(models);
    if (latestModelReads.get(provider.adapter) !== thisRead) return;
    modelCatalogs.set(provider.adapter, models);
    // The form can be closed by the time the list arrives.
    if (teamDrawerState) renderEfforts();
  }

  drawChoices();
  showState();
  if (canRead) void read(false);
  return box;
}

function ensureAdapterOption(adapter) {
  const grid = $("member-provider-group").querySelector(".provider-grid");
  for (const extra of grid.querySelectorAll(".provider-card-custom")) {
    extra.remove();
  }
  if (adapter && !knownAdapters.includes(adapter)) {
    const card = element("label", "provider-card provider-card-custom");
    const box = element("input");
    box.type = "checkbox";
    box.name = "adapter";
    box.value = adapter;
    box.addEventListener("change", () => toggleProvider(adapter, box.checked));
    card.append(
      box,
      element("span", "provider-card-title mono", adapter),
      element("small", "provider-card-desc", t("team.provider.unknown")),
    );
    grid.append(card);
  }
}

function populateIsolationOptions(selectedValue) {
  const select = $("member-isolation");
  const current = selectedValue || "none";
  select.replaceChildren();
  const noneOpt = option("none", t("team.isolation.none"));
  noneOpt.dataset.i18n = "team.isolation.none";
  select.append(noneOpt);
  if (current !== "none") {
    select.append(option(current, current));
  }
  select.value = current;
}

function availableConfigItems() {
  const tools = [];
  const mcp = [];
  for (const item of currentConfig?.tools ?? []) {
    if (!item?.name) continue;
    if (item.kind === "mcp") mcp.push(item.name);
    else tools.push(item.name);
  }
  tools.sort((a, b) => a.localeCompare(b));
  mcp.sort((a, b) => a.localeCompare(b));
  return { tools, mcp };
}

function isChipSelected(item, currentList, isMcp) {
  if (!isMcp) return currentList.includes(item);
  return currentList.some((grant) => grant === item || grant === `${item}.*` || grant.startsWith(`${item}.`));
}

function syncChipStates(container, inputEl, isMcp) {
  const list = parseCommaList(inputEl.value);
  for (const btn of container.querySelectorAll("button[data-chip]")) {
    const active = isChipSelected(btn.dataset.chip, list, isMcp);
    btn.setAttribute("aria-pressed", String(active));
    btn.classList.toggle("is-active", active);
  }
}

function renderChipBar(containerId, inputId, items, isMcp) {
  const container = $(containerId);
  const inputEl = $(inputId);
  container.replaceChildren();
  if (!items.length) {
    container.append(element("small", "chip-empty", t("team.chips.none")));
    return;
  }
  for (const name of items) {
    const btn = element("button", "chip-toggle mono", name);
    btn.type = "button";
    btn.dataset.chip = name;
    btn.addEventListener("click", () => {
      const current = parseCommaList(inputEl.value);
      const active = isChipSelected(name, current, isMcp);
      const next = active
        ? current.filter((grant) => (isMcp ? !(grant === name || grant === `${name}.*` || grant.startsWith(`${name}.`)) : grant !== name))
        : [...current, name];
      inputEl.value = next.join(", ");
      syncChipStates(container, inputEl, isMcp);
    });
    container.append(btn);
  }
  syncChipStates(container, inputEl, isMcp);
}

function refreshDrawerChips() {
  const available = availableConfigItems();
  renderMemberTools();
  renderChipBar("member-tools-chips", "member-tools", available.tools, false);
  renderChipBar("member-mcp-chips", "member-mcp", available.mcp, true);
  renderMemberSkills();
  syncUsefulFields();
}

function clearDrawerErrors() {
  $("team-drawer-conflict").hidden = true;
  const topErr = $("team-drawer-error");
  topErr.hidden = true;
  topErr.textContent = "";
  for (const info of Object.values(drawerFieldMap)) {
    const errEl = $(info.errorId);
    errEl.hidden = true;
    errEl.textContent = "";
    const ctrl = $(info.controlId);
    ctrl?.removeAttribute("aria-invalid");
  }
}

function showDrawerFieldError(fieldKey, message) {
  const info = drawerFieldMap[fieldKey];
  if (!info || (fieldKey === "name" && $("member-name-wrap").hidden)) {
    const topErr = $("team-drawer-error");
    topErr.hidden = false;
    topErr.textContent = message;
    return;
  }
  if (info.advanced) {
    $("member-advanced").open = true;
  }
  const errEl = $(info.errorId);
  errEl.hidden = false;
  errEl.textContent = message;
  const ctrl = $(info.controlId);
  if (ctrl) {
    ctrl.setAttribute("aria-invalid", "true");
    const focusTarget = fieldKey === "model" ? ctrl.querySelector("input:not([hidden]), select:not([hidden])")
      : ctrl.tagName === "FIELDSET" ? ctrl.querySelector("input") : ctrl;
    focusTarget?.focus();
  }
}

// titleTeamDrawer says what the form does: add a member, copy one or edit one.
function titleTeamDrawer() {
  const { isNew, memberName, source } = teamDrawerState;
  $("team-drawer-title").textContent = source
    ? t("team.drawer.duplicate_title", { name: source.name })
    : isNew ? t("team.drawer.add_title") : t("team.drawer.edit_title", { name: memberName });
  const kicker = $("team-drawer-kicker");
  kicker.hidden = isNew;
  kicker.textContent = isNew ? "" : t("team.drawer.profile_note", { profile: currentConfig?.team?.[memberName]?.profile || memberName });
}

// memberSource reads what a copy of the member starts from.
function memberSource(name) {
  const member = currentConfig.team?.[name] ?? {};
  return structuredClone({ name, member, profile: currentConfig.profiles?.[member.profile || name] ?? {} });
}

// populateDrawerFromConfig fills the form with a member, with what a copy takes from its source, or empty.
function populateDrawerFromConfig() {
  const { isNew, memberName, source } = teamDrawerState;
  const from = source ?? (isNew ? null : memberSource(memberName));
  const memberCfg = from?.member;
  const profileCfg = from?.profile ?? {};

  titleTeamDrawer();
  $("team-drawer-duplicate").hidden = isNew;
  $("member-name-wrap").hidden = !isNew;
  $("member-name").disabled = !isNew;
  $("member-name").value = source ? GoWorkerLogic.copyName(currentConfig, source.name) : memberName;
  $("member-description").value = memberCfg?.description ?? "";

  teamDrawerState.providers = GoWorkerLogic.memberProviders(!profileCfg.adapter ? { ...profileCfg, adapter: "codex" } : profileCfg);
  if (Array.isArray(profileCfg.models)) chosenProviders()[0].models = [...profileCfg.models];
  teamDrawerState.effort = profileCfg.effort ?? "";
  // A copy has nothing saved yet.
  const savedModels = teamDrawerState.isNew ? [] : GoWorkerLogic.memberModels(chosenProviders());
  teamDrawerState.savedEffort = { effort: teamDrawerState.effort, models: savedModels };
  ensureAdapterOption(profileCfg.adapter);
  setRadioValue("adapter-strategy", profileCfg.adapter_strategy, "fallback");

  setRadioValue("access", profileCfg.access || "read_only", "read_only");
  $("member-network").checked = Boolean(profileCfg.network);
  $("member-instructions").value = profileCfg.instructions ?? "";

  $("member-advanced").open = false;
  renderProviders();
  // The daemon writes an hour as 1h0m0s.
  $("member-timeout").value = (profileCfg.timeout ?? "").replace(/m0s$/, "m").replace(/h0m$/, "h");
  populateIsolationOptions(profileCfg.isolation || "none");
  $("member-max-turns").value = profileCfg.max_turns !== undefined && profileCfg.max_turns !== null
    ? String(profileCfg.max_turns)
    : "";

  const split = GoWorkerLogic.splitProfileGrants(currentConfig, profileCfg.tools);
  $("member-tools").value = split.tools.join(", ");
  $("member-mcp").value = split.mcp.join(", ");
  $("member-skills").value = (profileCfg.skills ?? []).join(", ");
  refreshDrawerChips();
  $("member-workflow").checked = true;
  showMemberRole(isNew, memberCfg?.role ?? "");
  teamDrawerState.saved = memberDraft();
}

// memberDraft is what the form says. When it differs from the first one, there is work to lose.
function memberDraft() {
  return JSON.stringify([chosenProviders(), ...[...$("team-drawer-form").querySelectorAll("input, select, textarea")]
    .filter((field) => !field.dataset.modelChoice)
    .map((field) => (["checkbox", "radio"].includes(field.type) ? field.checked : field.value))]);
}

function isMemberChanged() {
  return Boolean(teamDrawerState) && memberDraft() !== teamDrawerState.saved;
}

async function openTeamMember(name) {
  const loading = setTab("team");
  const tab = $("tab-team");
  tab.focus();
  await loading;
  if (activeTab !== "team" || document.activeElement !== tab) return;
  openTeamView(name ? "member" : "members", name);
}

function openTeamDrawer(memberName, triggerEl) {
  if (!currentConfig) return;
  setTeamFeedback("");
  clearDrawerErrors();
  pendingAuthorityPublish = null;
  teamDrawerState = {
    isNew: !memberName,
    memberName: memberName || "",
    savedMemberName: "",
    triggerEl: triggerEl || null,
    source: null,
  };
  populateDrawerFromConfig();
  const drawer = $("team-drawer");
  if (!drawer.open) drawer.showModal();
  focusMemberRole();
}

// duplicateMember turns the form of a saved member into that of a new one, with all of it but the name.
// The original stays as it is, and nothing is saved until the person saves the copy.
function duplicateMember() {
  setTeamFeedback("");
  clearDrawerErrors();
  const { memberName, triggerEl } = teamDrawerState;
  teamDrawerState = { isNew: true, memberName: "", savedMemberName: "", triggerEl, source: memberSource(memberName) };
  populateDrawerFromConfig();
  // From the top, the name shows with the role and who shares it.
  $("team-drawer-body").scrollTop = 0;
  $("member-name").focus();
  $("member-name").select();
}

function focusMemberRole() {
  $("member-roles").querySelector('[aria-pressed="true"]')?.focus();
}

function handleDrawerSaveError(error, memberName, profileId, regularToolsCount) {
  const code = error instanceof RequestError ? error.payload?.code : "";
  if (code === "REVISION_CONFLICT") {
    $("team-drawer-conflict").hidden = false;
    $("team-drawer-reload").focus();
    return;
  }
  if (code === "CONFIG_INVALID") {
    const path = error.payload?.path ?? "";
    const field = GoWorkerLogic.memberFieldForPath(path, memberName, profileId, regularToolsCount);
    const detail = GoWorkerLogic.configReason(error.payload) || t("errors.CONFIG_INVALID");
    if (field) {
      showDrawerFieldError(field, detail);
    } else {
      const topErr = $("team-drawer-error");
      topErr.hidden = false;
      topErr.textContent = path ? `${t("submit.at", { path })}: ${detail}` : detail;
    }
    return;
  }
  const topErr = $("team-drawer-error");
  topErr.hidden = false;
  topErr.textContent = errorText(error);
}

async function finishTeamSave(response, fallbackConfig, memberName, isNew) {
  currentConfigRevision = response?.revision ?? currentConfigRevision;
  currentConfig = response?.config !== undefined ? response.config : fallbackConfig;
  if (teamDrawerState) {
    teamDrawerState.savedMemberName = memberName;
  }
  await loadTeam();
  $("team-drawer").close();
  setTeamFeedback(
    isNew ? t("team.saved_add", { name: memberName }) : t("team.saved_edit", { name: memberName }),
    "green",
  );
}

async function submitTeamDrawer(event) {
  event.preventDefault();
  if (!currentConfig || !teamDrawerState) return;
  clearDrawerErrors();
  pendingAuthorityPublish = null;

  const isNew = teamDrawerState.isNew;
  const memberName = isNew ? $("member-name").value.trim() : teamDrawerState.memberName;
  if (isNew && !memberName) {
    showDrawerFieldError("name", t("team.field.name_required"));
    return;
  }
  if (isNew && !$("member-role").value.trim()) {
    showDrawerFieldError("role", t("team.field.role_required"));
    return;
  }

  if (isNew && Object.hasOwn(currentConfig.team ?? {}, memberName)) {
    showDrawerFieldError("name", t("team.field.name_taken", { name: memberName }));
    return;
  }
  // The note under the role already says what to change.
  if (copyRoleShare()?.problem) {
    syncSharedRole();
    focusMemberRole();
    return;
  }
  const { effort, savedEffort } = teamDrawerState;
  if (GoWorkerLogic.addsEffortConflict(chosenProviders(), effort, savedEffort, modelCatalogs)) {
    showDrawerFieldError("effort", t("team.effort.unsupported"));
    return;
  }

  const toolsList = parseCommaList($("member-tools").value);
  const mcpList = parseCommaList($("member-mcp").value);
  const skillsList = parseCommaList($("member-skills").value);

  const [first, ...alternates] = chosenProviders();
  let nextConfig;
  try {
    nextConfig = GoWorkerLogic.applyMemberEdit(currentConfig, {
      isNew,
      source: teamDrawerState.source,
      originalName: isNew ? undefined : teamDrawerState.memberName,
      name: memberName,
      role: $("member-role").value.trim(),
      description: $("member-description").value.trim(),
      adapter: first.adapter,
      alternates,
      adapter_strategy: selectedRadioValue("adapter-strategy"),
      access: selectedRadioValue("access") || "read_only",
      network: $("member-network").checked,
      instructions: $("member-instructions").value,
      model: first.model,
      models: GoWorkerLogic.memberModelList(chosenProviders()),
      effort,
      timeout: $("member-timeout").value.trim(),
      isolation: $("member-isolation").value,
      max_turns: $("member-max-turns").value.trim(),
      tools: toolsList,
      mcp: mcpList,
      skills: skillsList,
    });
    if (isNew) nextConfig = withMemberWorkflow(nextConfig, memberName);
  } catch (err) {
    showDrawerFieldError("name", err.message);
    return;
  }

  const profileId = nextConfig.team?.[memberName]?.profile || memberName;
  const expected = currentConfigRevision || "none";
  const saveBtn = $("team-drawer-save");
  saveBtn.disabled = true;
  saveBtn.textContent = t("team.drawer.saving");
  try {
    const response = await request("./config", post(JSON.stringify({
      expected,
      config: nextConfig,
      confirm: false,
    })));
    await finishTeamSave(response, nextConfig, memberName, isNew);
  } catch (error) {
    if (error instanceof RequestError && error.payload?.code === "AUTHORITY_CONFIRMATION") {
      pendingAuthorityPublish = {
        expected,
        config: nextConfig,
        memberName,
        profileId,
        isNew,
        regularToolsCount: toolsList.length,
      };
      renderAuthorityChanges($("team-authority-changes"), error.payload?.changes, error.payload?.stops);
      $("team-authority-dialog").showModal();
      $("team-authority-confirm").focus();
    } else {
      handleDrawerSaveError(error, memberName, profileId, toolsList.length);
    }
  } finally {
    saveBtn.disabled = false;
    saveBtn.textContent = t("team.drawer.save");
  }
}

async function confirmAuthorityPublish() {
  const pending = pendingAuthorityPublish;
  if (!pending) {
    $("team-authority-dialog").close();
    return;
  }
  const confirmBtn = $("team-authority-confirm");
  const cancelBtn = $("team-authority-cancel");
  confirmBtn.disabled = true;
  cancelBtn.disabled = true;
  try {
    const response = await request("./config", post(JSON.stringify({
      expected: pending.expected,
      config: pending.config,
      confirm: true,
    })));
    $("team-authority-dialog").close();
    await finishTeamSave(response, pending.config, pending.memberName, pending.isNew);
  } catch (error) {
    $("team-authority-dialog").close();
    handleDrawerSaveError(error, pending.memberName, pending.profileId, pending.regularToolsCount);
  } finally {
    confirmBtn.disabled = false;
    cancelBtn.disabled = false;
  }
}

async function reloadConflictedConfig() {
  const reloadBtn = $("team-drawer-reload");
  reloadBtn.disabled = true;
  try {
    await loadTeam();
    clearDrawerErrors();
    if (!teamDrawerState) return;
    if (!currentConfig) {
      $("team-drawer").close();
      return;
    }
    if (!teamDrawerState.isNew) {
      if (Object.prototype.hasOwnProperty.call(currentConfig.team ?? {}, teamDrawerState.memberName)) {
        populateDrawerFromConfig();
        focusMemberRole();
      } else {
        $("team-drawer").close();
        setTeamFeedback(t("team.reloaded"), "green");
      }
    } else {
      refreshDrawerChips();
      syncMemberRole();
      $("team-drawer-save").focus();
    }
  } finally {
    reloadBtn.disabled = false;
  }
}

function refreshTeamLanguage() {
  setTeamFeedback("");
  if (teamConfigLoaded) renderTeam();
  if ($("team-drawer").open && teamDrawerState) {
    titleTeamDrawer();
    renderProviders();
    $("team-drawer-save").textContent = $("team-drawer-save").disabled
      ? t("team.drawer.saving")
      : t("team.drawer.save");
    populateIsolationOptions($("member-isolation").value);
    refreshDrawerChips();
    syncMemberRole();
  }
}

function initTeamView() {
  $("team-add-card").addEventListener("click", () => openTeamDrawer(null, $("team-add-card")));
  initMemberRole();
  initConnections();
  guardDrawer($("team-drawer"), isMemberChanged, [$("team-drawer-close"), $("team-drawer-cancel")]);
  $("team-drawer-form").addEventListener("submit", submitTeamDrawer);
  $("team-drawer-duplicate").addEventListener("click", () => {
    if (isMemberChanged()) askToDiscard(duplicateMember);
    else duplicateMember();
  });
  // The role, the permissions, the providers and the tools all decide whether a copy can share its role.
  for (const type of ["input", "change", "click"]) $("team-drawer-form").addEventListener(type, syncSharedRole);
  $("team-drawer-reload").addEventListener("click", reloadConflictedConfig);
  $("team-authority-cancel").addEventListener("click", () => $("team-authority-dialog").close());
  $("team-authority-confirm").addEventListener("click", confirmAuthorityPublish);

  for (const radio of $("team-drawer-form").querySelectorAll('input[type="radio"]')) {
    radio.addEventListener("change", syncRadioCardClasses);
  }
  for (const box of $("member-provider-group").querySelectorAll('input[name="adapter"]')) {
    box.addEventListener("change", () => toggleProvider(box.value, box.checked));
  }
  $("member-tools").addEventListener("input", () => syncChipStates($("member-tools-chips"), $("member-tools"), false));
  $("member-mcp").addEventListener("input", () => syncChipStates($("member-mcp-chips"), $("member-mcp"), true));
  initSkills();

  $("team-authority-dialog").addEventListener("close", () => {
    pendingAuthorityPublish = null;
    if ($("team-drawer").open) {
      $("team-drawer-save").focus();
    }
  });

  $("team-drawer").addEventListener("close", () => {
    if ($("team-authority-dialog").open) {
      $("team-authority-dialog").close();
    }
    const state = teamDrawerState;
    teamDrawerState = null;
    const targetMember = state?.savedMemberName || state?.memberName || "";
    let focusTarget = null;
    if ($("panel-team").hidden) {
      // A task opened the editor: go back to its button, or to the one that took its place.
      focusTarget = state?.triggerEl?.isConnected ? state.triggerEl : $("task-stop-banner").querySelector("button");
    } else if (targetMember) {
      for (const btn of $("team-grid").querySelectorAll(".member-edit-button")) {
        if (btn.dataset.editMember === targetMember) {
          focusTarget = btn;
          break;
        }
      }
    }
    if (!focusTarget && state?.triggerEl?.isConnected) {
      focusTarget = state.triggerEl;
    }
    if (!focusTarget && !$("panel-team").hidden && !$("team-grid").hidden) {
      focusTarget = $("team-add-card");
    }
    focusTarget?.focus();
  });
}
