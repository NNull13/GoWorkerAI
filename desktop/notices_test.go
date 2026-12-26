package main

import "testing"

func TestNoticeMenus(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context} = makeWindow();
Object.assign(context, {GoWorkerLogic:require(process.argv[1]), currentSnapshot:{tasks:[]}, daemonLive:()=>false});
load(context, ...process.argv.slice(2));
for (const [kind, decision, handle, dismiss] of [
  ["ready",false,true,true], ["failed",false,true,true], ["approval",true,false,false],
  ["interrupted",true,true,false], ["delivery",false,false,true],
]) {
  context.row = {kind, decision, print:"p", title:"work", taskId:"t", item:{status:kind}};
  const buttons = vm.runInContext("matterMenu(row)",context).children[1].children;
  assert.equal(buttons.some(b=>b.textContent==="notices.action.dismiss"),dismiss,kind);
  assert.equal(buttons.some(b=>b.textContent==="task.handle" && b.disabled),handle,kind);
  assert.equal(buttons.some(b=>b.textContent==="notices.later.1h"),true,kind);
}
`, "logic.js", "app/ui.js", "app/views/notices.js")
}

func TestNoticeKeyboard(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context,$,focused} = makeWindow();
Object.assign(context, {GoWorkerLogic:require(process.argv[1]), currentSnapshot:{tasks:[]}, daemonLive:()=>true, cockpitSoon(){}});
load(context,...process.argv.slice(2));
context.initNotices();
const menu = context.matterMenu({decision:true, print:"p", kind:"approval", item:{}, title:"work"});
menu.firstChild=menu.children[0];
const options=menu.children[1].children.slice(1);
menu.querySelectorAll=()=>options;
function press(key,target) {
  let prevented=false;
  menu.onkeydown({key,target,currentTarget:menu,preventDefault(){prevented=true;}});
  assert.ok(prevented);
}
press("ArrowDown",menu.firstChild);
assert.equal(focused.at(-1),options[0]);
press("ArrowUp",options[0]);
assert.equal(focused.at(-1),options.at(-1));
press("Escape",options.at(-1));
assert.equal(menu.open,false);
assert.equal(focused.at(-1),menu.firstChild);
$("notices").oncancel({preventDefault(){}});
assert.equal(focused.at(-1),$("bell"));
`, "logic.js", "app/ui.js", "app/views/notices.js")
}
