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
const [root, check, implementer, reviewer, coordinator] = process.argv.slice(2);
process.stdout.write(JSON.stringify(logic.starterManifest({
  root, name: "app", check: logic.checkArgv(check, null), implementer, reviewer, coordinator,
})));`
	tests := []struct {
		name, check, implementer, reviewer, coordinator string
	}{
		{"two providers with a check", "go test ./...", "codex", "claude", "claude"},
		{"one provider without a check", "", "claude", "claude", "claude"},
		{"antigravity with a simulated coordinator", "make test && make lint", "antigravity", "antigravity", "fake"},
		{"codex coordinates", "npm test", "antigravity", "codex", "codex"},
		{"simulated with a check", "go test ./...", "fake", "fake", "fake"},
		{"simulated without a check", "", "fake", "fake", "fake"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			data, err := exec.CommandContext(t.Context(), node, "-e", script, logic, dir, tt.check, tt.implementer, tt.reviewer, tt.coordinator).Output()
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
