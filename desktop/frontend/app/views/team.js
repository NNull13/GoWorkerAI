"use strict";

function renderTeam(data) {
  const wrap = $("team-table-wrap");
  const body = $("team-body");
  const empty = $("team-empty");
  const count = $("team-count");
  const errNode = $("team-error");
  errNode.hidden = true;
  errNode.textContent = "";
  const members = data?.members ?? [];
  count.textContent = tn("team.count", { count: members.length });
  empty.hidden = members.length > 0;
  wrap.hidden = members.length === 0;
  body.replaceChildren();
  for (const m of members) {
    const row = element("tr");
    const nameCell = element("td", "mono");
    nameCell.textContent = m.name;
    if (m.description) nameCell.title = m.description;
    row.append(
      nameCell,
      element("td", "", m.role || "-"),
      element("td", "mono", m.adapter || "-"),
      element("td", "mono", m.model || "-"),
      element("td", "mono", m.access || "-"),
      element("td", "mono", m.tools?.length ? m.tools.join(", ") : "-"),
      element("td", "mono", m.mcp?.length ? m.mcp.join(", ") : "-"),
      element("td", "mono", m.skills?.length ? m.skills.join(", ") : "-"),
      element("td", "mono numeric", m.tokens_7d || "-"),
    );
    body.append(row);
  }
}
