package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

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
	before, ok := workflows.Authority(old, "backend", "fix")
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
	after, _ := workflows.Authority(next, "backend", "fix")
	if before == after {
		t.Fatal("skill change did not change authority")
	}
	if err := os.WriteFile(file, []byte(skillDocument), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsValidation(t *testing.T) {
	for _, tc := range []struct {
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
			symlink(t, "SKILL.md", filepath.Join(d, "skill/link"))
		}, skillManifest, "symlink"},
		{"large", func(t *testing.T, d string) {
			writeFile(t, d, "skill/SKILL.md", skillDocument)
			writeFile(t, d, "skill/large", strings.Repeat("x", 256<<10))
		}, skillManifest, "exceeds"},
		{"too many files", func(t *testing.T, d string) {
			writeFile(t, d, "skill/SKILL.md", skillDocument)
			for i := 0; i < 64; i++ {
				writeFile(t, d, fmt.Sprintf("skill/file-%d", i), "x")
			}
		}, skillManifest, "file limit"},
		{"duplicate", func(t *testing.T, d string) { writeFile(t, d, "skill/SKILL.md", skillDocument) }, strings.Replace(skillManifest, "skills: [review]", "skills: [review, review]", 1), "profiles.dev.skills[1]"},
		{"unknown", func(t *testing.T, d string) { writeFile(t, d, "skill/SKILL.md", skillDocument) }, strings.Replace(skillManifest, "skills: [review]", "skills: [missing]", 1), "profiles.dev.skills[0]"},
		{"traversal", func(t *testing.T, d string) {}, strings.Replace(skillManifest, "path: skill", "path: skill/../skill", 1), "skills.review.path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			tc.setup(t, d)
			_, err := Load(writeFile(t, d, "goworker.yaml", tc.manifest), testAdapters)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v; want %q", err, tc.want)
			}
		})
	}
}
