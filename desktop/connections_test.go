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
config.profiles.implementer.tools = ["docs.read", "docs.write", "mail"];
config = logic.withTool(config, "docs", { ...server, expose: ["read"] });
assert.deepEqual(config.profiles.implementer.tools, ["docs.read", "mail"], "a tool that is gone cannot stay granted");
assert.deepEqual(logic.withTool(logic.withTool(config, "docs", null), "mail", null), start);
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
