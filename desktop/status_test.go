package main

import "testing"

func TestCabinStatus(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context,$} = makeWindow();
const now = Date.parse("2026-12-26T15:00Z");
const tasks = [{id:"a",status:"awaiting_approval",step:0}];
Object.assign(context, {
  GoWorkerLogic:require(process.argv[1]), currentSnapshot:{hub:{},tasks},currentInbox:{items:[]},
  currentUsage:null,currentMembers:[{name:"reviewer",profile:"dev"}],activeTab:"cockpit",
  openUsageDialog(){}, providerName:String, clockTime:String, spanText:String
});
load(context,...process.argv.slice(2));
context.patchChildren=(node,rows)=>node.replaceChildren(...rows);
const out = {id:"codex",members:["reviewer"],exhausted:true,renewsAt:new Date(now+3600000).toISOString()};
for (const [gauges,quota,next] of [
  [[], "cabin.quota.unknown", "cabin.next.none"],
  [[{id:"codex",members:["reviewer"],level:0,state:"unreadable",old:true}], "cabin.quota.unread", "cabin.next.none"],
  [[{id:"codex",members:["reviewer"],level:0,state:"ok",old:true,windows:[{}]}], "cabin.quota.stale", "cabin.next.none"],
  [[out], "cabin.quota.none", "cabin.next.renews"],
  [[{...out,members:[]}], "cabin.quota.unknown", "cabin.next.none"],
]) {
  context.renderStatus({decisions:[]},gauges,now);
  const cells = $("cabin-cells").children;
  assert.equal(cells.length,4);
  assert.equal(cells[2].children[1].textContent,quota);
  assert.ok(cells[3].children[1].textContent.startsWith(next));
  assert.ok(!cells[1].className.includes("tone-blue"));
}
// A task that runs before anyone has it counts as work too.
context.currentSnapshot.tasks = [{id:"b",status:"running",step:0}];
context.renderStatus({decisions:[]},[],now);
assert.ok($("cabin-cells").children[1].className.includes("tone-blue"));
`, "logic.js", "app/ui.js", "app/views/status.js")
}
