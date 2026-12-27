package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A connection is given to a member, changes without losing it, and leaves nothing behind.
func TestConnectionsPassValidation(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const script = `
const assert = require("node:assert/strict");
const logic = require(process.argv[1]);
const start = logic.starterManifest({ projects: [{ root: process.argv[2], name: "app", check: null }], members: ["coordinator", "implementer"].map((role) => ({ role, provider: "claude" })) });
const server = { name: "docs", kind: "mcp", url: "https://mcp.example.com/mcp", credential: "secret:docs", mode: "brokered", protocol_version: "2025-06-18", effect: false, expose: ["read", "write"] };
let config = logic.withTool(start, "docs", server);
config = logic.withTool(config, "mail", { name: "mail", kind: "mail", address: "team@example.com", server: "smtp.example.com:465", recipients: ["@example.com"], credential: "secret:mail", effect: false });
config = logic.withTool(config, "chat", { name: "chat", kind: "webhook", description: "Tells the team", credential: "secret:chat", effect: false });
config.profiles.implementer.tools = ["docs.read", "docs.write", "mail", "chat"];
config = logic.withTool(config, "docs", { ...server, expose: ["read"] });
assert.deepEqual(config.profiles.implementer.tools, ["docs.read", "mail", "chat"], "a tool that is gone cannot stay granted");
assert.deepEqual(["docs", "mail", "chat"].reduce((rest, name) => logic.withTool(rest, name, null), config), start);
process.stdout.write(JSON.stringify(config));`
	config, err := exec.CommandContext(t.Context(), node, "-e", script, logic, dir).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	path := filepath.Join(dir, "goworker.yaml")
	if err := os.WriteFile(path, config, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), buildGoworker(t), "config", "validate", path).CombinedOutput(); err != nil {
		t.Errorf("config validate: %v: %s", err, out)
	}
}

// The form of a webhook keeps its address as a secret, and changes without asking for it again.
func TestWebhookForm(t *testing.T) {
	t.Parallel()
	runNode(t, fakeWindow+`
const { context, $ } = makeWindow();
context.currentConfig = { tools: [] };
context.GoWorkerLogic = require(process.argv[1]);
load(context, ...process.argv.slice(2));
for (const name of ["name", "key", "description"]) $("connection-" + name).value = "";
const read = (tool) => {
  context.tool = tool;
  return vm.runInContext('connectionForm = { tool, kind: "webhook", command: "", found: null }; JSON.stringify(readConnection())', context);
};
const fill = (values) => { for (const [name, value] of Object.entries(values)) $("connection-" + name).value = value; };
const says = (key) => assert.equal($("connection-error").textContent, key);
fill({ name: "chat" });
assert.equal(read(null), "null");
says("connections.error.url");
fill({ key: "hooks.example.com/x" });
assert.equal(read(null), "null");
says("connections.error.url");
fill({ key: "https://hooks.example.com/x" });
assert.equal(read(null), "null");
says("connections.error.description");
fill({ description: "Tells the team" });
const made = { name: "chat", kind: "webhook", description: "Tells the team", credential: "secret:chat", effect: false };
assert.deepEqual(JSON.parse(read(null)), made);
fill({ key: "", description: "Tells everyone" });
assert.deepEqual(JSON.parse(read(made)), { ...made, description: "Tells everyone" });
`, "logic.js", "app/ui.js", "app/views/connections.js")
}
