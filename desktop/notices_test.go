package main

import "testing"

func TestDeliveryGroupMenuKeepsItsNoticeActions(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const {context, calls} = makeWindow();
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]), currentSnapshot: {tasks: []},
  element: (tag, className, textContent) => Object.assign(new context.FakeNode(tag), {className, textContent}),
  menuKeys: () => {}, daemonLive: () => true,
});
load(context, process.argv[2]);
context.editNotices = (_, rows, action, hours) => calls.push([rows.map(({taskId}) => taskId).join(","), action, hours]);
const group = ["a", "b"].map(taskId => ({kind: "ready", taskId, print: taskId, item: {}}));
const buttons = context.matterMenu(group[0], group).children[1].children;
const click = (key) => {
  const button = buttons.find(({textContent}) => textContent === key);
  button.onclick({currentTarget: button});
};
click("notices.later.1h");
click("notices.action.dismiss");
assert.deepEqual(calls, [["a,b", "later", 1], ["a,b", "dismiss", undefined]]);
assert(!buttons.some(({textContent}) => textContent === "task.handle"));
assert(context.matterMenu(group[0]).children[1].children.some(({textContent}) => textContent === "task.handle"));
`, "logic.js", "app/views/notices.js")
}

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
  menu.onkeydown({key,target,currentTarget:menu,preventDefault(){prevented=true;},stopPropagation(){}});
  assert.ok(prevented);
}
press("ArrowDown",menu.firstChild);
assert.equal(focused.at(-1),options[0]);
press("ArrowUp",options[0]);
assert.equal(focused.at(-1),options.at(-1));
press("Escape",options.at(-1));
assert.equal(menu.open,false);
assert.equal(focused.at(-1),menu.firstChild);
const opener = $("attention-all");
context.document.activeElement = opener;
$("notices").showModal = () => { context.document.activeElement = $("notices-close"); };
$("notices").querySelectorAll = () => [];
$("notices").close = () => { context.document.activeElement = opener; };
context.renderCockpit = () => {};
context.openNotices();
$("notices").oncancel({preventDefault(){}});
assert.equal(context.document.activeElement, opener, "closing returns to the control that opened the dialog");
`, "logic.js", "app/ui.js", "app/views/notices.js")
}
