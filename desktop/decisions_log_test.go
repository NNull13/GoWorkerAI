package main

import "testing"

func TestGroupDecisions(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
let seq = 0;
const event = (kind, task_id, data = {}) => ({seq: ++seq, at: new Date(Date.UTC(2026, 11, 25, 1, seq)).toISOString(), kind, task_id, data});
const secrets = {outcome: "request_changes", facts: ["block secrets: AWS key in a.js", "block secrets: AWS key in b.js"]};
const events = [
  event("review_revise", "t_1"), event("approval_auto", "t_1", secrets),
  event("approval_auto", "t_2", {outcome: "approve", judge: {verdict: "approve"}}),
  event("review_revise", "t_1"), event("approval_auto", "t_1", {outcome: "approve"}), event("review_revise", "t_1"),
  event("trigger_skipped", null, {trigger_id: "nightly", title: "Fix it", reason: "max_open"}),
  event("coordinator_woken", "t_1"), event("approval_forced", "t_1", {actor: {kind: "operator"}}),
  event("autonomy_paused", null, {by: "operator"}), event("autonomy_resumed", null),
];
const groups = logic.groupDecisions(events, [{id: "t_1", inputs: {summary: "One"}}, {id: "t_2", inputs: {summary: "Two"}}]);
assert.deepEqual(groups.map((g) => [g.type, g.title, g.entries.length]), [
  ["not_started", "Fix it", 1], ["back", "One", 1], ["approved", "One", 1], ["back", "One", 3], ["approved", "Two", 1],
], "a decision about another task does not end a row, and what you did is not listed");
assert.deepEqual(groups[3].why.map((why) => why.params?.rule.key ?? why.key), ["decisions.why.reviewer", "autonomy.rule.secrets"], "each reason once");
assert.deepEqual(groups.slice(2).map((g) => g.why[0].key), ["decisions.why.low_risk", "decisions.why.reviewer", "decisions.why.reviewer_approved"]);
assert.deepEqual([groups[0].taskId, groups[1].taskId], [null, "t_1"]);
assert.equal(groups[3].key, "1", "a row keeps its key while it grows");
assert.equal(groups[3].entries[0].seq, 4, "newest first");
assert.deepEqual(logic.groupDecisions(undefined, undefined), []);
`, "logic.js")
}
