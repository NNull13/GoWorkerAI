package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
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

func TestMaxFixAttempts(t *testing.T) {
	for _, tt := range []struct {
		name, field, insertAfter, path, code, message string
	}{
		{"zero", "0", `"id": "implement"`, "steps[0]", CodeInvalidValue, "from 1 to 5"},
		{"negative", "-1", `"id": "implement"`, "steps[0]", CodeInvalidValue, "from 1 to 5"},
		{"too many", "6", `"id": "implement"`, "steps[0]", CodeInvalidValue, "from 1 to 5"},
		{"fraction", "1.5", `"id": "implement"`, "steps[0]", CodeInvalidType, "integer"},
		{"check step", "1", `"id": "test"`, "steps[1]", CodeInvalidValue, "agent step immediately followed by a check step"},
		{"approval step", "1", `"id": "review"`, "steps[2]", CodeInvalidValue, "agent step immediately followed by a check step"},
		{"valid", "5", `"id": "implement"`, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(specJSON, tt.insertAfter, tt.insertAfter+`, "max_fix_attempts": `+tt.field, 1)
			cat, _, err := ParseSnapshot([]byte(data), testAdapters)
			if tt.code == "" {
				if err != nil || cat.Workflows["fix"].Steps[0].MaxFixAttempts != 5 {
					t.Fatalf("catalog = %+v, %v", cat, err)
				}
				return
			}
			requireFixAttemptsError(t, err, tt.path, tt.code, tt.message)
		})
	}
}

func TestMaxFixAttemptsYAMLPlacement(t *testing.T) {
	dir := t.TempDir()
	manifestYAML := strings.Replace(specYAML, "profile: senior-dev}", "profile: senior-dev, max_fix_attempts: 2}", 1)
	path := writeFile(t, dir, "valid.yaml", manifestYAML)
	snapshot, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := Parse(snapshot, testAdapters)
	if err != nil || cat.Workflows["fix"].Steps[0].MaxFixAttempts != 2 {
		t.Fatalf("snapshot catalog = %+v, %v", cat, err)
	}
	path = writeFile(t, dir, "invalid.yaml", strings.Replace(manifestYAML, "      - {id: test, type: check}\n", "", 1))
	_, err = Load(path, testAdapters)
	requireFixAttemptsError(t, err, "steps[0]", CodeInvalidValue, "agent step immediately followed by a check step")

	manifestYAML = strings.Replace(instructionsManifest("instructions.txt"), "profile: dev}", "profile: dev, max_fix_attempts: 1}", 1)
	writeFile(t, dir, "instructions.txt", "Test instructions.")
	_, err = Load(writeFile(t, dir, "last.yaml", manifestYAML), testAdapters)
	requireFixAttemptsError(t, err, "steps[0]", CodeInvalidValue, "agent step immediately followed by a check step")
}

func requireFixAttemptsError(t *testing.T, err error, stepPath, code, message string) {
	t.Helper()
	var problems Errors
	if errors.As(err, &problems) {
		for _, problem := range problems {
			if problem.Path == "workflows.fix."+stepPath+".max_fix_attempts" &&
				problem.Code == code && strings.Contains(problem.Message, message) {
				return
			}
		}
	}
	t.Fatalf("error = %v, want %s at %s containing %q", err, code, stepPath, message)
}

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

func TestLoadAcceptsByteOrderMark(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tt := range []struct{ name, file, content string }{
		{"yaml", "goworker.yaml", specYAML},
		{"yaml with CRLF", "goworker-crlf.yaml", strings.ReplaceAll(specYAML, "\n", "\r\n")},
		{"json", "goworker.json", specJSON},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plain := mustCanonical(t, mustLoad(t, writeFile(t, dir, "plain-"+tt.file, tt.content)))
			marked := mustCanonical(t, mustLoad(t, writeFile(t, dir, "bom-"+tt.file, "\ufeff"+tt.content)))
			if !bytes.Equal(plain, marked) {
				t.Errorf("a byte order mark changed the configuration:\nplain:  %s\nmarked: %s", plain, marked)
			}
		})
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
		{"semantic", "apiVersion: goworker/v1\nworkflows:\n  w: {}\n", CodeRequired},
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
	manifestPath := writeFile(t, dir, "goworker.yaml", instructionsManifest("./prompts/dev.md"))

	c := mustLoad(t, manifestPath)
	p := c.Profiles["dev"]
	if p.Instructions != "Follow the plan.\n" || p.InstructionsFile != "" {
		t.Fatalf("profile = %+v, want materialized instructions", p)
	}

	// The snapshot is self-contained: later edits do not change it.
	snapshot, err := LoadSnapshot(manifestPath, testAdapters)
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
		{"NUL byte", "nul.md", func(t *testing.T, dir string) {
			writeFile(t, dir, "nul.md", "follow\x00plan")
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
	manifestYAML := strings.Replace(instructionsManifest("dev.md"),
		"    adapter: fake\n", "    adapter: fake\n    instructions: Inline.\n", 1)
	_, err := Load(writeFile(t, dir, "goworker.yaml", manifestYAML), testAdapters)
	requireCode(t, err, CodeConflict)
}

const skillManifest = `apiVersion: goworker/v1
skills:
  review: {path: skill}
projects:
  backend: {root: /work/backend}
profiles:
  dev: {adapter: fake, skills: [review]}
workflows:
  fix:
    projects: [backend]
    steps:
      - {id: implement, type: agent, profile: dev}
`
const skillDocument = "---\nname: review\ndescription: Review changes\n---\nFirst version\n"

func TestSkillsSnapshotAndAuthority(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "goworker.yaml", skillManifest)
	file := writeFile(t, dir, "skill/SKILL.md", skillDocument)
	extra := writeFile(t, dir, "skill/rules.txt", "old")
	snapshot, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	old, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	before, ok := authority.Of(old, "backend", "fix")
	if !ok {
		t.Fatal("no authority")
	}
	if got := old.Profiles["dev"].Skills; len(got) != 1 || got[0].Name != "review" || len(got[0].Files) != 2 {
		t.Fatalf("skills: %#v", got)
	}
	if err := os.WriteFile(extra, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	same, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(same.Profiles["dev"].Skills[0].Files[1].Data); got != "old" {
		t.Fatalf("snapshot changed: %q", got)
	}
	next, err := Load(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := authority.Of(next, "backend", "fix")
	if before == after {
		t.Fatal("skill change did not change authority")
	}
	if err := os.WriteFile(file, []byte(skillDocument), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsValidation(t *testing.T) {
	for _, tt := range []struct {
		name     string
		setup    func(*testing.T, string)
		manifest string
		want     string
	}{
		{"missing", func(t *testing.T, d string) {
			if err := os.Mkdir(filepath.Join(d, "skill"), 0700); err != nil {
				t.Fatal(err)
			}
		}, skillManifest, "SKILL.md"},
		{"bad name", func(t *testing.T, d string) { writeFile(t, d, "skill/SKILL.md", skillDocument) }, strings.ReplaceAll(skillManifest, "review", "Bad_Name"), "skills.Bad_Name"},
		{"name mismatch", func(t *testing.T, d string) {
			writeFile(t, d, "skill/SKILL.md", strings.Replace(skillDocument, "name: review", "name: other", 1))
		}, skillManifest, "does not match"},
		{"symlink", func(t *testing.T, d string) {
			writeFile(t, d, "skill/SKILL.md", skillDocument)
			symlink(t, "SKILL.md", filepath.Join(d, "skill", "link"))
		}, skillManifest, "symlink"},
		{"large", func(t *testing.T, d string) {
			writeFile(t, d, "skill/SKILL.md", skillDocument)
			writeFile(t, d, "skill/large", strings.Repeat("x", 256<<10))
		}, skillManifest, "exceeds"},
		{"too many files", func(t *testing.T, d string) {
			writeFile(t, d, "skill/SKILL.md", skillDocument)
			for i := range 64 {
				writeFile(t, d, fmt.Sprintf("skill/file-%d", i), "x")
			}
		}, skillManifest, "file limit"},
		{"duplicate", func(t *testing.T, d string) { writeFile(t, d, "skill/SKILL.md", skillDocument) }, strings.Replace(skillManifest, "skills: [review]", "skills: [review, review]", 1), "profiles.dev.skills[1]"},
		{"unknown", func(t *testing.T, d string) { writeFile(t, d, "skill/SKILL.md", skillDocument) }, strings.Replace(skillManifest, "skills: [review]", "skills: [missing]", 1), "profiles.dev.skills[0]"},
		{"traversal", func(_ *testing.T, _ string) {}, strings.Replace(skillManifest, "path: skill", "path: skill/../skill", 1), "skills.review.path"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := t.TempDir()
			tt.setup(t, d)
			_, err := Load(writeFile(t, d, "goworker.yaml", tt.manifest), testAdapters)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %v; want %q", err, tt.want)
			}
		})
	}
}

func TestYAMLTabErrorSaysToUseSpaces(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, data, want string }{
		{"tab", "apiVersion: goworker/v1\nprojects:\n\tp:\n", "; line 3 is indented with a tab, use spaces"},
		{"spaces and a tab", "apiVersion: goworker/v1\nprojects:\n  p:\n  \troot: /x\n", "; line 4 is indented with a tab, use spaces"},
		{"another character", "apiVersion: @x\n", "cannot start any token"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := decode([]byte(tt.data), formatYAML)
			if err == nil || !strings.HasSuffix(err.Error(), tt.want) {
				t.Fatalf("decode = %v, want it to end with %q", err, tt.want)
			}
		})
	}
}
