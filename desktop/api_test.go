package main

import (
	"testing"
)

// Pressing an action twice, with the mouse and the keyboard, sends it once: the second
// request would answer with a conflict that hides the success of the first.
func TestSameActionIsNotSentTwiceWhileItRuns(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const cases = [
  ["the same address twice", ["./tasks/t_1/cancel", "./tasks/t_1/cancel"], 1],
  ["two tasks", ["./tasks/t_1/cancel", "./tasks/t_2/cancel"], 2],
  ["a cancel and a resume", ["./tasks/t_1/cancel", "./resume"], 2],
];
(async () => {
  for (const [name, urls, want] of cases) {
    const { context, calls } = makeWindow();
    const feedback = [];
    context.setFeedback = (text, tone) => feedback.push([text, tone]);
    const waiting = [];
    // The daemon refuses a second cancel of a task that is already cancelling.
    context.fetch = (url) => new Promise((resolve) => {
      const first = !calls.includes(url);
      calls.push(url);
      waiting.push(() => resolve(first
        ? {ok: true, json: async () => ({accepted: true})}
        : {ok: false, status: 409, json: async () => ({code: "CONFLICT"})}));
    });
    load(context, process.argv[1]);
    const sent = urls.map((url) => vm.runInContext("sendAction", context)(url, undefined, "done"));
    for (const answer of waiting) answer();
    const results = await Promise.all(sent);
    assert.equal(calls.length, want, name + ": requests");
    assert.equal(results[0], true, name + ": the first one worked");
    assert.deepEqual(feedback.at(-1), ["done", "green"], name + ": the last word is the success");
  }
  // Once the answer is in, the same action can be sent again.
  const { context, calls } = makeWindow();
  context.fetch = (url) => { calls.push(url); return Promise.resolve({ok: true, json: async () => ({})}); };
  load(context, process.argv[1]);
  const send = vm.runInContext("sendAction", context);
  await send("./resume", undefined, "ok");
  await send("./resume", undefined, "ok");
  assert.equal(calls.length, 2, "after the answer");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/api.js")
}

// A window that opens on a long history asks for the state at the start and once more at the end,
// not after every page. Later news ask again.
func TestLongHistoryRefreshesTheWindowOnce(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
(async () => {
  const { context } = makeWindow();
  const calls = [];
  const kinds = ["queued", "member_assigned", "config_published", "trigger_error"];
  let answered;
  const idle = new Promise((resolve) => { answered = resolve; });
  // Five pages of history, one more event later, a lost connection, and then nothing.
  const page = (seq, more) => ({ events: kinds.map((kind, i) => ({ seq: seq * 10 + i, kind })), next: seq * 10 + 3, ...(more && { more }) });
  const pages = [page(1, true), page(2, true), page(3, true), page(4, true), page(5), "live", { events: [{ seq: 60, kind: "ready" }], next: 60 }, "live", "lost", { events: [], next: 60 }];
  const count = (name) => calls.filter((call) => call === name).length;
  const seen = [];
  context.request = async (url) => {
    if (!url.startsWith("./api/feed")) return {};
    let next = pages.shift();
    if (next === "live") {
      await new Promise((resolve) => setImmediate(resolve));
      seen.push(["snapshot", "inbox", "roster", "triggers", "config"].map(count));
      next = pages.shift();
    }
    if (next === "lost") throw new Error("connection refused");
    if (next) return next;
    seen.push(["snapshot", "inbox", "roster", "triggers", "config"].map(count));
    answered();
    return new Promise(() => {});
  };
  const does = (name) => () => { calls.push(name); };
  Object.assign(context, {
    setImmediate, setTimeout: (run) => setImmediate(run), activeTab: "workflows", shownTaskId: null, autonomyEvents: [], maxAutonomyEvents: 100, maxTaskEvents: 1500, transcriptKinds: new Set(),
    stateKinds: new Set(["queued", "ready"]), GoWorkerLogic: { isAutonomyEvent: () => false },
    connectionStatus() {}, renderSnapshot() {}, cockpitSoon() {}, refreshTeamActivity() {},
  });
  const request = context.request;
  load(context, process.argv[1]);
  Object.assign(context, { request, loadSnapshot: does("snapshot"), loadInbox: does("inbox"), loadRoster: does("roster"), loadTriggers: does("triggers"), checkHomeConfig: does("config"), loadWorkflows() {} });
  void vm.runInContext("watchFeed", context)();
  await idle;
  assert.deepEqual(seen, [[2, 2, 1, 1, 1], [3, 3, 1, 1, 1], [4, 4, 1, 1, 1]], "after the history, after one more event, and after the connection came back");
})().catch((error) => { console.error(error); process.exit(1); });
`, "app/api.js")
}
