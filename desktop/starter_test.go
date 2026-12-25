package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The first-run configuration is built in the webview, so this test validates
// what it publishes with the daemon's own manifest validation.
func TestStarterManifestPassesValidation(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic, err := filepath.Abs("frontend/logic.js")
	if err != nil {
		t.Fatal(err)
	}
	binary := buildGoworker(t)

	const script = `
const logic = require(process.argv[1]);
const [root, check, ...members] = process.argv.slice(2);
process.stdout.write(JSON.stringify(logic.starterManifest({
  projects: [{ root, name: "app", check: logic.checkArgv(check, null) }],
  members: members.map((member) => { const [role, providers, share] = member.split("="); const [provider, ...partners] = providers.split("+"); return { role, provider, partners, share }; }),
})));`
	tests := []struct {
		name, check string
		members     []string
	}{
		{"recommended team", "go test ./...", []string{"coordinator=claude", "implementer=codex", "designer=codex", "reviewer=claude"}},
		{"without a check", "", []string{"coordinator=claude", "implementer=claude", "designer=claude", "reviewer=claude"}},
		{"several of a role", "npm test", []string{"coordinator=codex", "implementer=codex", "implementer=claude", "implementer=antigravity", "reviewer=codex", "reviewer=claude"}},
		{"sharing by turns", "go test ./...", []string{"coordinator=codex+claude=rotate", "implementer=codex+claude+antigravity=rotate", "reviewer=claude"}},
		{"sharing by priority", "go test ./...", []string{"coordinator=claude", "implementer=codex+claude=fallback", "reviewer=claude+codex=fallback"}},
		{"antigravity with a simulated coordinator", "make test && make lint", []string{"coordinator=fake", "implementer=antigravity", "reviewer=antigravity"}},
		{"without a reviewer", "go test ./...", []string{"coordinator=claude", "implementer=claude"}},
		{"simulated with a check", "go test ./...", []string{"coordinator=fake", "implementer=fake", "designer=fake", "reviewer=fake"}},
		{"simulated without a check", "", []string{"coordinator=fake", "implementer=fake", "reviewer=fake"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			data, err := exec.CommandContext(t.Context(), node, append([]string{"-e", script, logic, dir, tt.check}, tt.members...)...).Output()
			if err != nil {
				t.Fatalf("node: %v", err)
			}
			manifestPath := filepath.Join(dir, "goworker.yaml")
			if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", manifestPath).CombinedOutput(); err != nil || strings.Contains(string(out), "warning") {
				t.Fatalf("config validate: %v: %s\n%s", err, out, data)
			}
		})
	}
}

// A role that joins the team later brings the workflow that gives it work.
func TestRoleWorkflowsPassValidation(t *testing.T) {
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
const members = ["coordinator", "implementer"].map((role) => ({ role, provider: "claude" }));
let config = logic.starterManifest({ projects: [{ root: process.argv[2], name: "app", check: ["go", "test", "./..."] }], members });
assert.equal(logic.roleWorkflow(config, "implementer"), null, "the team has one");
for (const role of ["designer", "reviewer"]) {
  config = logic.applyMemberEdit(config, { isNew: true, name: role, role: logic.roleName(role), adapter: "claude", access: role === "designer" ? "edit_and_run" : "read_only" });
  config = logic.addRoleWorkflow(config, role);
}
assert.deepEqual(Object.keys(config.workflows), ["implement", "big-goal", "design", "review-pr"]);
assert.deepEqual(config.tools[0].workflows, ["implement", "design"], "the coordinator can launch it");
assert.match(config.workflows["big-goal"].steps[0].prompt, /design for a change/);
// A team without a coordinator gets the tool too.
let bare = logic.starterManifest({ projects: [{ root: process.argv[2], name: "app", check: null }], members });
delete bare.team.coordinator; delete bare.profiles.coordinator; delete bare.workflows["big-goal"]; delete bare.tools;
bare = logic.applyMemberEdit(bare, { isNew: true, name: "boss", role: "Coordinator", adapter: "claude", access: "read_only", tools: ["task.submit"] });
bare = logic.addRoleWorkflow(bare, "coordinator");
assert.equal(logic.standardRole(" reviewer "), "reviewer");
assert.equal(logic.standardRole("Tester"), "");
process.stdout.write(JSON.stringify([config, bare]));`
	data, err := exec.CommandContext(t.Context(), node, "-e", script, logic, dir).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var configs []json.RawMessage
	if err := json.Unmarshal(data, &configs); err != nil {
		t.Fatal(err)
	}
	binary := buildGoworker(t)
	for i, config := range configs {
		path := filepath.Join(dir, fmt.Sprintf("team%d.yaml", i))
		if err := os.WriteFile(path, config, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), binary, "config", "validate", path).CombinedOutput(); err != nil {
			t.Errorf("config validate: %v: %s\n%s", err, out, config)
		}
	}
}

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

// buildGoworker builds the daemon binary so a test can run its manifest validation.
func buildGoworker(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "goworker")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./cmd/goworker")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	return binary
}
