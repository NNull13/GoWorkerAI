package main

import "testing"

func TestQuotaLevels(t *testing.T) {
	t.Parallel()
	runNode(t, `
const assert = require("node:assert/strict");
const {providerGauges} = require(process.argv[1]);
const now = Date.parse("2026-12-26T15:00:00Z");
const at = (minutes) => new Date(now + minutes * 60000).toISOString();
const members = [{name: "ada", adapter: "codex", model: "big", alternates: [{adapter: "claude"}]}, {name: "rex", adapter: "codex"}];
const provider = (id, quota = {state: "unknown"}, extra = {}) => ({id, installed: true, auth: "signed_in", quota, ...extra});
const reading = (id, used_percent, extra = {}) => ({id, state: "ok", read_at: at(-1), windows: [{group: "", minutes: 300, used_percent, resets_at: at(150)}], ...extra});
const gauges = (codex, claude = reading("claude", 10), quota) =>
  providerGauges({report: {providers: [provider("codex", quota), provider("claude")]}, limits: {providers: [codex, claude]}, members, nowMs: now});
const window = (extra) => ({windows: [{group: "", minutes: 300, used_percent: 95, resets_at: at(150), ...extra}]});
for (const [name, reads, quota, level, percent, old] of [
  ["74%", reading("codex", 74), undefined, 0, 74, false],
  ["75% is low", reading("codex", 75), undefined, 1, 75, false],
  ["89%", reading("codex", 89), undefined, 1, 89, false],
  ["90% is nearly out", reading("codex", 90), undefined, 2, 90, false],
  ["100% is out", reading("codex", 100), undefined, 3, 100, false],
  ["a refusal outranks 40%", reading("codex", 40), {state: "exhausted", exhausted_at: at(-5), renews_at: at(60)}, 3, 40, false],
  ["an old reading warns of nothing", reading("codex", 95, {read_at: at(-16)}), undefined, 0, 95, true],
  ["15 minutes are not old", reading("codex", 95, {read_at: at(-15)}), undefined, 2, 95, false],
  ["after the reset there is no percentage", reading("codex", 0, window({resets_at: at(-1)})), undefined, 0, null, false],
  ["no reset time", reading("codex", 0, window({resets_at: undefined})), undefined, 2, 95, false],
]) {
  const [claude, codex] = gauges(reads, undefined, quota);
  assert.deepEqual([codex.id, codex.level, codex.windows[0].percent, codex.old, codex.exhausted], ["codex", level, percent, old, level === 3], name);
  assert.deepEqual([claude.level, claude.old, claude.windows[0].percent], [0, false, 10], name + ": the other provider is as it was");
}
assert.equal(gauges(reading("codex", 0, window({resets_at: undefined})))[1].windows[0].tick, null);
assert.equal(gauges(reading("codex", 40))[1].windows[0].tick, 50, "half of the five hours went by");

// One that cannot be read keeps its last percentage as old, and says nothing of the others.
const [fresh, failed] = gauges(reading("codex", 60, {state: "unreadable"}));
assert.deepEqual([failed.state, failed.old, failed.windows[0].percent, failed.level], ["unreadable", true, 60, 0]);
assert.deepEqual([fresh.state, fresh.old], ["ok", false]);
assert.deepEqual(gauges({id: "codex", state: "signed_out", windows: [{minutes: 300, used_percent: 100}]})[1].windows, []);

// Without quota, who has another provider that can work goes on, and the rest stop.
const [, out] = gauges(reading("codex", 100));
assert.deepEqual([out.continues, out.stops], [[{name: "ada", adapter: "claude"}], ["rex"]]);
const [, both] = gauges(reading("codex", 100), reading("claude", 100));
assert.deepEqual([both.continues, both.stops], [[], ["ada", "rex"]]);
const [, unsure] = gauges(reading("codex", 100), reading("claude", 10, {read_at: at(-60)}));
assert.deepEqual([unsure.continues, unsure.stops], [[], ["rex"]], "an old reading promises nothing");

// Before the first answer nothing is known, and a provider that is not here is left out.
const waiting = providerGauges({report: {providers: [provider("codex"), provider("claude", {}, {installed: false})]}, members: [members[1]], nowMs: now});
assert.deepEqual(waiting.map(({id, state, level}) => [id, state, level]), [["codex", "pending", 0]]);
`, "logic.js")
}
