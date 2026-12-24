package agents

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
)

func TestInstallSkills(t *testing.T) {
	doc := []byte("---\nname: review\ndescription: Review changes\n---\nInstructions\n")
	value := skills.Skill{Name: "review", Description: "Review changes", Files: []skills.File{{Path: "SKILL.md", Data: doc}, {Path: "scripts/test", Data: []byte("content")}}}
	dir := t.TempDir()
	if err := InstallSkills(dir, []skills.Skill{value}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "review", "scripts", "test")
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "content" {
		t.Fatalf("read: %q %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", info, err)
	}
	if err := InstallSkills(dir, []skills.Skill{value}); err == nil {
		t.Fatal("overwrote an existing skill")
	}
	value.Files = append(value.Files, skills.File{Path: "../outside", Data: []byte("x")})
	if err := InstallSkills(t.TempDir(), []skills.Skill{value}); err == nil {
		t.Fatal("accepted a path outside the skill")
	}
}

func TestSkillsDir(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "work")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := SkillsDir("", workspace); err == nil {
		t.Fatal("accepted missing log path")
	}
	if _, err := SkillsDir(filepath.Join(workspace, "run.log"), workspace); err == nil {
		t.Fatal("accepted log inside workspace")
	}
	dir, err := SkillsDir(filepath.Join(root, "run.log"), workspace)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("attempt permissions: %v %v", info, err)
	}
}
