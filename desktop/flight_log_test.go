package main

import "testing"

func TestFlightLogRendersAndKeepsGroupsOpen(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, $, focused} = makeWindow();
const logic = require(process.argv[1]);
const nowMs = new Date(2026, 11, 26, 16).getTime();
const opened = [];
Object.assign(context, {
  GoWorkerLogic: logic, currentInbox: null, openTask: id => opened.push(id),
  storedChoice: () => "", storeChoice: () => {}, clockTime: value => String(new Date(value).getHours()),
  crewAge: ms => String(ms), icon: tag => new context.FakeNode(tag), reasonText: reason => reason,
  failureWords: ({item}) => item.reason || "Failure",
});
context.document.addEventListener = () => {};
load(context, ...process.argv.slice(2));
context.patchChildren = (node, next) => node.replaceChildren(...next);
context.renderCockpit = () => context.renderFlightLog(input);
const tasks = Array.from({length: 9}, (_, i) => ({id: "t" + i, status: i === 0 ? "failed" : "succeeded", inputs: {summary: "Task " + i}}));
const eventsByTask = new Map(tasks.map(({id, status}, i) =>
  [id, [{seq: i, kind: status, at: new Date(nowMs - (i + 1) * 3600000).toISOString()}]]));
const input = {tasks, eventsByTask, nowMs};
vm.runInContext('language = "es"', context);
context.renderCockpit();
assert.equal($("log-toggle").attributes["aria-expanded"], "true");
assert.equal($("log-summary").textContent, "5 terminadas · 1 falló");
assert.equal($("cockpit-window").children[1].attributes["aria-pressed"], "true");
assert.equal($("log-list").children.length, 6);
$("cockpit-window").children[2].onclick();
assert.equal($("log-summary").textContent, "8 terminadas · 1 falló");
const group = () => $("log-list").children[6];
assert.equal(group().children[0].attributes["aria-expanded"], "false");
group().children[0].onclick();
context.renderCockpit();
assert.equal(group().children[0].attributes["aria-expanded"], "true");
assert.equal(group().children[1].tag, "ol");
const first = group().children[1].children[0].children[0];
assert.equal(first.dataset.focus, "log-task/t6");
first.onclick();
assert.deepEqual(opened, ["t6"]);
const toggle = group().children[0];
toggle.nextElementSibling = group().children[1];
toggle.focus = () => {
  focused.push(toggle);
  context.document.activeElement = toggle;
};
context.document.activeElement = first;
toggle.onclick({currentTarget: toggle});
assert.equal(focused.at(-1), toggle, "closing moves focus out of the hidden rows");
assert.equal(group().children[0].attributes["aria-expanded"], "false");

$("log-toggle").onclick();
assert.equal($("log-content").hidden, true);
assert.equal($("cockpit-window").hidden, true);
assert.equal($("log-summary").textContent, "8 terminadas · 1 falló");
$("log-toggle").onclick();
context.renderFlightLog({...input, nowMs: nowMs + 2 * 86400000});
assert.equal($("log-empty").textContent, "Sin actividad en las últimas 24 horas.");
assert.equal($("log-last").hidden, false);
assert.equal($("log-last-list").children[0].children[0].dataset.focus, "log-task/t0");
assert.equal(context.flightLogSummary({done: 1}), "1 terminada");
assert.equal(context.flightWords({outcome: "done", approved: true, failedBefore: true}), "Aprobada sin ti · Falló antes");
context.failureWords = ({kind, item}) => kind + ":" + (item.reason || item.conflicts.join(","));
assert.equal(context.flightWords({outcome: "failed", task: {id: "f"}, reason: "checks failed"}), "failed:checks failed");
assert.equal(context.flightWords({outcome: "delivery_failed", task: {id: "d"}, conflicts: ["a.go"]}), "delivery:a.go");
vm.runInContext('language = "en"', context);
assert.equal(context.flightLogSummary({done: 2, failed: 0, needs_you: 1}), "2 finished · 1 needs you");
assert.equal(context.flightLogSummary({done: 0}), "No activity");
`, "logic.js", "i18n.js", "app/ui.js", "app/views/cockpit.js", "app/views/flight_log.js")
}
