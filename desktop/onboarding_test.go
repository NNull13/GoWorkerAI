package main

import (
	"testing"
)

// The first screen shows the way of a change, and who does each step once the person chose.
func TestOnboardingMap(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
let drawn = [];
Object.assign(context, {
  GoWorkerLogic: require(process.argv[1]),
  pathName: () => "",
  has: () => true,
  flowMap: (steps, { name }) => { drawn = steps.map((step) => name(step).filter(Boolean).join("=")); return new context.FakeNode("div"); },
});
load(context, ...process.argv.slice(2));
const draw = (given) => {
  Object.assign(context, { given });
  vm.runInContext("onboardingStep = given.step; onboardingPicker = { projects: () => given.projects ?? [] }; onboardingMembers = given.members ?? null; renderOnboardingMap();", context);
  return drawn.map((text) => text.replace(/onboarding\.(role|map)\./g, "")).join(" ");
};
const shop = { root: "/work/shop", name: "shop", check: null };
const tested = (check) => ({ ...shop, check });
assert.equal(draw({ step: 1 }), "implementer tests reviewer you=decide", "the promise, before any choice");
assert.equal(draw({ step: 1, projects: [tested(["go", "test", "./..."])] }), "implementer tests=go test ./... reviewer you=decide");
assert.equal(draw({ step: 1, projects: [tested(["go", "test"]), shop] }), "implementer tests=go test reviewer you=decide", "one of two has tests");
assert.equal(draw({ step: 1, projects: [tested(["go", "test"]), tested(["npm", "test"])] }), "implementer tests reviewer you=decide", "each project has its own");
assert.equal(draw({ step: 1, projects: [shop] }), "implementer reviewer you=decide", "a project without tests runs none");
assert.match(draw({ step: 2, projects: [shop] }), /reviewer=onboarding.simulated/);
assert.equal(draw({ step: 2, projects: [shop], members: [{ role: "implementer" }] }), "implementer=onboarding.simulated you=decide", "a team without a reviewer");
`, "logic.js", "app/views/onboarding.js")
}
