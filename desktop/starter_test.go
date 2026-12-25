package main

import (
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
  root, name: "app", check: logic.checkArgv(check, null),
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
