package main

import "testing"

func TestSkillFiles(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const file = (path, text) => ({ path, data: new TextEncoder().encode(text) });
const words = ({ files, ...skill }) => ({ ...skill, files: files.map(({ path }) => path) });

const folder = [
  file("pack/invoices/SKILL.md", "---\r\nname: review-invoices\r\ndescription: >\r\n  When there is\r\n  an invoice\r\nlicense: MIT\r\n---\r\n\r\n# Steps\r\n"), file("pack/invoices/ref/taxes.md", "x"),
  file("pack/Año nuevo.md", "\n# Plan the year\nText"), file("pack/logo.png", "x"),
];
assert.deepEqual(logic.skillsIn(folder).map(words), [
  { name: "review-invoices", description: "When there is an invoice", body: "# Steps\n", extra: "license: MIT\n", files: ["ref/taxes.md"] },
  { name: "ano-nuevo", description: "Plan the year", body: "\n# Plan the year\nText", extra: "", files: [] },
]);
for (const [text, want] of [['"It\'s \\"ok\\": yes"', 'It\'s "ok": yes'], ["'It''s'", "It's"], ["plain: text", "plain: text"]]) {
  assert.equal(logic.readSkill([file("SKILL.md", "---\nname: a\ndescription: " + text + "\n---\nx")], "").description, want);
}

// A skill comes back as it was kept, with its other files.
const [skill] = logic.skillsIn(folder);
const config = { skills: { old: { description: "x", files: [] } }, profiles: { a: { skills: ["old", "other"] }, b: { skills: ["old"] }, c: {} } };
const next = logic.withSkill(config, "old", { ...skill, description: 'Say "hi": now' });
assert.deepEqual(Object.keys(next.skills), ["review-invoices"]);
assert.deepEqual([next.profiles.a.skills, next.profiles.b.skills, next.profiles.c.skills], [["review-invoices", "other"], ["review-invoices"], undefined]);
const again = logic.readSkill(next.skills["review-invoices"].files.map(({ path, data }) => ({ path, data: logic.fromBase64(data) })), "");
assert.deepEqual(words(again), { ...words(skill), description: 'Say "hi": now' });
const gone = logic.withSkill(next, "review-invoices", null);
assert.deepEqual([gone.skills, gone.profiles.a.skills, gone.profiles.b.skills], [undefined, ["other"], undefined]);
`, "logic.js")
}
