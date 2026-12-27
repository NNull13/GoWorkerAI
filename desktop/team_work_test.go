package main

import "testing"

func TestMemberResultsRecoveryAndFocus(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $, focused } = makeWindow();
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), icon: name => name, window: { scrollTo() {} },
  mergedTeamMembers: () => [], renderTeam: () => context.renderTeamWork(),
});
load(context, ...process.argv.slice(2));
context.formatDecimal = String;
context.languages = { en: "en" };
context.language = "en";
vm.runInContext("teamWorkFailed = true", context);
const failed = context.memberPerformance("sam");
assert.equal(failed.disabled, true);
assert.equal(failed.children[0].textContent, "work.unknown");
vm.runInContext("teamWorkFailed = false; teamWork = []", context);
const results = context.memberPerformance("sam");
assert.equal(results.tag, "p");
assert.equal(results.textContent, "work.none");
assert.equal(results.onclick, undefined);
vm.runInContext('teamWork = [{ member: "sam", kind: "work", outcome: "accepted", rounds: 1, runs: [], sent_back: { review: 0, person: 0, rules: 0 }, duration_ms: 1000, cost_micro_usd: null }]', context);
const available = context.memberPerformance("sam");
assert.equal(available.tag, "button");
assert.match(available.children[0].children.map(n => n.textContent ?? n).join(""), /100%.*work.first/);
const page = $("team-work");
page.querySelector = () => page.children[0];
$("team-grid").querySelectorAll = () => [{ dataset: { member: "sam" }, querySelector: () => available }];
available.onclick();
assert.equal(focused.at(-1), page.children[0]);
page.children[0].onclick();
assert.equal(focused.at(-1), available);
assert.equal($("team-roster").hidden, false);
vm.runInContext('teamWork = [{ member: "sam", kind: "work", outcome: "not_accepted", rounds: 1, duration_ms: 1000, cost_micro_usd: null }]', context);
const [headline, bar, average] = context.memberPerformance("sam").children;
assert.equal(headline.className, "work-headline");
assert.equal(bar.attributes.role, "img");
assert.match(bar.attributes["aria-label"], /work.not: 1/);
assert.equal(bar.children[0].className, "work-not");
assert.match(average.textContent, /work.average/);
`, "logic.js", "app/ui.js", "app/views/team_work.js")
}

// The numbers of a member and the verdict of a comparison come from the rows of the daemon.
func TestTeamWorkNumbers(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const { wilson, workResult, memberWork, workGroups, compareWork } = require(process.argv[1]);
const row = (given = {}) => ({
  task_id: "t_1", member: "dev", role: "Implementer", workflow: "build", kind: "work", outcome: "accepted", rounds: 1,
  runs: [{ provider: "claude", model: "opus", n: 1 }], sent_back: { review: 0, person: 0, rules: 0 }, checked: true, check_failures: 0,
  reviews_sent_back: 0, person_decided: 0, person_disagreed: 0, duration_ms: 1000, cost_micro_usd: 10, ...given,
});
const again = { rounds: 2, sent_back: { review: 1, person: 0, rules: 0 } };
assert.deepEqual([row({ kind: "review" }), row({ kind: "review", reviews_sent_back: 1 })].map(workResult), ["passed", "sent_back"]);
const round = (range) => range.map((value) => Math.round(value * 100));
assert.deepEqual(round(wilson(40, 46)), [74, 94]);
assert.deepEqual(round(wilson(21, 40)), [37, 67]);
assert.deepEqual(wilson(0, 0), [0, 1]);
assert.deepEqual([row(), row(again), row({ outcome: "not_accepted" }), row({ ...again, outcome: "not_counted" })].map(workResult), ["first", "more", "not_accepted", "not_counted"]);

const review = { member: "rev", role: "Reviewer", kind: "review" };
const rows = [
  row(), row({ ...again, duration_ms: 3000, cost_micro_usd: null, check_failures: 2 }), row({ outcome: "not_accepted", duration_ms: 9000, cost_micro_usd: 30, checked: false }),
  row({ outcome: "not_counted", duration_ms: 5000 }), row({ ...review, rounds: 3, reviews_sent_back: 1, person_decided: 2, person_disagreed: 1 }), row({ ...review, member: "dev" }),
];
const dev = memberWork(rows, "dev");
assert.deepEqual([dev.kind, dev.tasks, dev.counted, dev.first, dev.more, dev.not, dev.durationMs, dev.cost, dev.costKnown, dev.checked, dev.checksFirst],
  ["work", 4, 3, 1, 1, 1, 4000, 10, 3, 3, 2]);
const rev = memberWork(rows, "rev");
assert.deepEqual([rev.kind, rev.reviews, rev.reviewsBack, rev.decided, rev.disagreed], ["review", 3, 1, 2, 1]);
const nobody = memberWork(rows, "new");
assert.deepEqual([nobody.tasks, nobody.durationMs, nobody.cost], [0, null, null]);
assert.deepEqual(workGroups(rows), [{ role: "Implementer", workflow: "build", count: 3 }]);

const side = (model, good, bad) => [...Array(good + bad)].map((_, i) => row({ runs: [{ provider: "claude", model, n: 1 }], member: model, ...(i < good ? {} : again) }));
const only = { by: "model", role: "Implementer", workflow: "build" };
const both = { runs: [{ provider: "claude", model: "a", n: 1 }, { provider: "codex", model: "", n: 1 }] };
for (const [name, given, verdict, first, mixed] of [
  ["a clear difference", [...side("sonnet", 21, 19), ...side("opus", 40, 6), row(both)], "clear", "opus", 1],
  ["too close", [...side("sonnet", 31, 11), ...side("opus", 19, 5)], "close", "opus", 0],
  ["few tasks, however good", [...side("sonnet", 31, 11), ...side("opus", 9, 0)], "few", "sonnet", 0],
  ["one side", side("opus", 40, 6), "alone", "opus", 0],
  ["nothing", [row({ workflow: "other" }), row({ outcome: "not_counted" }), row(review)], "alone", undefined, 0],
]) {
  const got = compareWork(given, only);
  assert.deepEqual([got.verdict, got.sides[0]?.model, got.mixed], [verdict, first, mixed], name);
}
const members = compareWork([...side("ana", 12, 0), ...side("bob", 1, 11)], { ...only, by: "member" });
assert.deepEqual([members.verdict, members.sides.map(({ member }) => member)], ["clear", ["ana", "bob"]]);
`, "logic.js")
}
