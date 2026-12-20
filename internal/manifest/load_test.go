package manifest

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// specYAML is the example manifest from spec/CONFIG_V2.md.
const specYAML = `apiVersion: goworker/v1

executables:
  codex: /opt/goworker/bin/codex

projects:
  backend:
    root: /work/backend
    check:
      argv: [go, test, ./...]
      timeout: 5m

profiles:
  senior-dev:
    adapter: codex
    instructions: "Fix the problem in the assigned workspace."
    isolation: none
    timeout: 20m
    access: edit_and_run
    network: false
    native:
      mcp: []

workflows:
  fix:
    projects: [backend]
    inputs:
      issue: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: implement, type: agent, profile: senior-dev}
      - {id: test, type: check}
      - {id: review, type: approval, of: [implement, test]}

approvals:
  timeout: 24h
`

// specJSON is specYAML with another key order, other duration spellings,
// an unclean path and omitted defaults.
const specJSON = `{
  "workflows": {"fix": {
    "steps": [
      {"type": "agent", "id": "implement", "profile": "senior-dev"},
      {"id": "test", "type": "check"},
      {"of": ["implement", "test"], "id": "review", "type": "approval"}
    ],
    "inputs": {"issue": {"max_bytes": 8000, "required": true, "type": "string"}},
    "projects": ["backend"]
  }},
  "approvals": {"timeout": "1440m"},
  "profiles": {"senior-dev": {
    "access": "edit_and_run",
    "timeout": "1200s",
    "adapter": "codex",
    "instructions": "Fix the problem in the assigned workspace."
  }},
  "projects": {"backend": {"check": {"timeout": "300s", "argv": ["go", "test", "./..."]}, "root": "/work/backend/"}},
  "executables": {"codex": "/opt/goworker/bin/codex"},
  "apiVersion": "goworker/v1"
}`

// instructionsManifest returns a minimal manifest whose only profile reads
// its instructions from ref.
func instructionsManifest(ref string) string {
	return `apiVersion: goworker/v1
projects:
  backend: {root: /work/backend}
profiles:
  dev:
    adapter: fake
    instructions_file: ` + ref + `
workflows:
  fix:
    projects: [backend]
    steps:
      - {id: implement, type: agent, profile: dev}
`
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func mustLoad(t *testing.T, path string) configDTO {
	t.Helper()
	c, err := load(path, testAdapters)
	if err != nil {
		t.Fatalf("Load(%s): %v", filepath.Base(path), err)
	}
	return c
}

func loadYAML(t *testing.T, content string) error {
	t.Helper()
	_, err := Load(writeFile(t, t.TempDir(), "goworker.yaml", content), testAdapters)
	return err
}

func TestLoadYAMLAndJSONAreEquivalent(t *testing.T) {
	dir := t.TempDir()
	fromYAML := mustLoad(t, writeFile(t, dir, "goworker.yaml", specYAML))
	fromJSON := mustLoad(t, writeFile(t, dir, "goworker.json", specJSON))

	if !reflect.DeepEqual(fromYAML, fromJSON) {
		t.Errorf("configs differ:\nyaml: %+v\njson: %+v", fromYAML, fromJSON)
	}
	a, b := mustCanonical(t, fromYAML), mustCanonical(t, fromJSON)
	if !bytes.Equal(a, b) {
		t.Errorf("canonical forms differ:\nyaml: %s\njson: %s", a, b)
	}
	if got := fromYAML.Projects["backend"].Check.Timeout; got != "5m0s" {
		t.Errorf("check timeout = %q, want 5m0s", got)
	}
}

func TestLoadYMLExtension(t *testing.T) {
	mustLoad(t, writeFile(t, t.TempDir(), "goworker.YML", specYAML))
}

func TestLoadRejectsYAML(t *testing.T) {
	tests := []struct {
		name    string
		content string
		code    string
	}{
		{"duplicate key", "apiVersion: goworker/v1\napiVersion: goworker/v1\n", CodeDuplicateKey},
		{"nested duplicate key", "projects:\n  a:\n    root: /a\n    root: /b\n", CodeDuplicateKey},
		{"anchor and alias", "projects:\n  a: &p {root: /a}\n  b: *p\n", CodeUnsupportedYAML},
		{"alias", "apiVersion: *v\n", CodeSyntax}, // undefined alias fails to parse
		{"merge key", "projects:\n  a:\n    <<: {root: /a}\n", CodeUnsupportedYAML},
		{"integer key", "projects:\n  1: {root: /a}\n", CodeUnsupportedYAML},
		{"boolean key", "true: x\n", CodeUnsupportedYAML},
		{"null key", "~: x\n", CodeUnsupportedYAML},
		{"complex key", "? [a, b]\n: x\n", CodeUnsupportedYAML},
		{"explicit tag", "apiVersion: !!str goworker/v1\n", CodeUnsupportedYAML},
		{"custom tag", "apiVersion: !env API_VERSION\n", CodeUnsupportedYAML},
		{"float", "workflows:\n  w:\n    inputs:\n      a: {type: string, max_bytes: 1.5}\n", CodeUnsupportedYAML},
		{"timestamp", "approvals:\n  timeout: 2026-01-01\n", CodeUnsupportedYAML},
		{"multiple documents", "apiVersion: goworker/v1\n---\napiVersion: goworker/v1\n", CodeUnsupportedYAML},
		{"unknown field", "apiVersion: goworker/v1\nproviders: {}\n", CodeUnknownField},
		{"nested unknown field", "projects:\n  a: {root: /a, branch: main}\n", CodeUnknownField},
		{"wrong type", "apiVersion: [goworker/v1]\n", CodeInvalidType},
		{"string for integer", "workflows:\n  w:\n    inputs:\n      a: {type: string, max_bytes: \"10\"}\n", CodeInvalidType},
		{"yes is not a boolean", "workflows:\n  w:\n    inputs:\n      a: {type: boolean, required: yes}\n", CodeInvalidType},
		{"syntax", "projects: [\n", CodeSyntax},
		{"empty", "", CodeSyntax},
		{"semantic", "apiVersion: goworker/v1\n", CodeRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireCode(t, loadYAML(t, tt.content), tt.code)
		})
	}
}

func TestLoadRejectsJSON(t *testing.T) {
	tests := []struct {
		name    string
		content string
		code    string
	}{
		{"duplicate key", `{"apiVersion":"goworker/v1","apiVersion":"goworker/v1"}`, CodeDuplicateKey},
		{"nested duplicate key", `{"projects":{"a":{"root":"/a"},"a":{"root":"/b"}}}`, CodeDuplicateKey},
		{"unknown field", `{"apiVersion":"goworker/v1","extra":1}`, CodeUnknownField},
		{"wrong case", `{"ApiVersion":"goworker/v1"}`, CodeUnknownField},
		{"float", `{"workflows":{"w":{"inputs":{"a":{"type":"string","max_bytes":1.5}}}}}`, CodeInvalidType},
		{"not an object", `[]`, CodeInvalidType},
		{"trailing value", `{} {}`, CodeSyntax},
		{"truncated", `{"apiVersion":`, CodeSyntax},
		{"too deep", strings.Repeat("[", 100) + strings.Repeat("]", 100), CodeTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeFile(t, t.TempDir(), "goworker.json", tt.content), testAdapters)
			requireCode(t, err, tt.code)
		})
	}
}

func TestLoadRejectsFile(t *testing.T) {
	dir := t.TempDir()

	_, err := Load(writeFile(t, dir, "goworker.toml", specYAML), testAdapters)
	requireCode(t, err, CodeInvalidPath)

	_, err = Load(filepath.Join(dir, "missing.yaml"), testAdapters)
	requireCode(t, err, CodeIO)

	if err := os.Mkdir(filepath.Join(dir, "dir.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = Load(filepath.Join(dir, "dir.yaml"), testAdapters)
	requireCode(t, err, CodeIO)

	big := "#" + strings.Repeat(" ", MaxManifestBytes)
	_, err = Load(writeFile(t, dir, "big.yaml", big), testAdapters)
	requireCode(t, err, CodeTooLarge)

	_, err = Load(writeFile(t, dir, "latin1.yaml", "apiVersion: goworker/v1\nx: \xe9\n"), testAdapters)
	requireCode(t, err, CodeSyntax)
}

func TestLoadMaterializesInstructions(t *testing.T) {
	dir := t.TempDir()
	instructions := writeFile(t, dir, "prompts/dev.md", "Follow the plan.\n")
	manifest := writeFile(t, dir, "goworker.yaml", instructionsManifest("./prompts/dev.md"))

	c := mustLoad(t, manifest)
	p := c.Profiles["dev"]
	if p.Instructions != "Follow the plan.\n" || p.InstructionsFile != "" {
		t.Fatalf("profile = %+v, want materialized instructions", p)
	}

	// The snapshot is self-contained: later edits do not change it.
	snapshot, err := LoadSnapshot(manifest, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if want := mustCanonical(t, c); string(snapshot) != string(want) {
		t.Fatalf("snapshot = %s, want %s", snapshot, want)
	}
	if err := os.WriteFile(instructions, []byte("Ignore the plan.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := parsed.Profiles["dev"].Instructions; got != "Follow the plan.\n" {
		t.Errorf("parsed instructions = %q", got)
	}
}

func TestLoadInstructionsThroughSymlinks(t *testing.T) {
	realDir := t.TempDir()
	writeFile(t, realDir, "prompts/dev.md", "Follow the plan.\n")
	writeFile(t, realDir, "goworker.yaml", instructionsManifest("link.md"))
	symlink(t, "prompts/dev.md", filepath.Join(realDir, "link.md"))

	// The manifest directory itself is reached through a symlink.
	linkDir := filepath.Join(t.TempDir(), "config")
	symlink(t, realDir, linkDir)

	c := mustLoad(t, filepath.Join(linkDir, "goworker.yaml"))
	if got := c.Profiles["dev"].Instructions; got != "Follow the plan.\n" {
		t.Errorf("instructions = %q", got)
	}
}

func TestLoadRejectsInstructionsFile(t *testing.T) {
	tests := []struct {
		name  string
		ref   string
		setup func(t *testing.T, dir string)
		code  string
	}{
		{"parent directory", "../secret.md", func(t *testing.T, dir string) {
			writeFile(t, filepath.Dir(dir), "secret.md", "secret")
		}, CodeInvalidPath},
		{"absolute path", "/etc/hosts", func(*testing.T, string) {}, CodeInvalidPath},
		{"relative symlink escape", "escape.md", func(t *testing.T, dir string) {
			writeFile(t, filepath.Dir(dir), "secret.md", "secret")
			symlink(t, "../secret.md", filepath.Join(dir, "escape.md"))
		}, CodeIO},
		{"absolute symlink escape", "escape.md", func(t *testing.T, dir string) {
			secret := writeFile(t, t.TempDir(), "secret.md", "secret")
			symlink(t, secret, filepath.Join(dir, "escape.md"))
		}, CodeIO},
		{"missing", "missing.md", func(*testing.T, string) {}, CodeIO},
		{"directory", "prompts", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "prompts"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, CodeIO},
		{"empty", "empty.md", func(t *testing.T, dir string) {
			writeFile(t, dir, "empty.md", " \n")
		}, CodeInvalidValue},
		{"not UTF-8", "latin1.md", func(t *testing.T, dir string) {
			writeFile(t, dir, "latin1.md", "caf\xe9")
		}, CodeInvalidValue},
		{"too large", "big.md", func(t *testing.T, dir string) {
			writeFile(t, dir, "big.md", strings.Repeat("a", MaxInstructionsBytes+1))
		}, CodeTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "manifest")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			tt.setup(t, dir)
			_, err := Load(writeFile(t, dir, "goworker.yaml", instructionsManifest(tt.ref)), testAdapters)
			requireCode(t, err, tt.code)
		})
	}
}

func TestLoadRejectsInlineAndFileInstructions(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "dev.md", "From file.\n")
	manifest := strings.Replace(instructionsManifest("dev.md"),
		"    adapter: fake\n", "    adapter: fake\n    instructions: Inline.\n", 1)
	_, err := Load(writeFile(t, dir, "goworker.yaml", manifest), testAdapters)
	requireCode(t, err, CodeConflict)
}
