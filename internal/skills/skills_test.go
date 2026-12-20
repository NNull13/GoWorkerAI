package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestParseAndInstall(t *testing.T) {
	data := []byte("---\nname: review\ndescription: Review changes\n---\nInstructions\n")
	name, description, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	value := Skill{Name: name, Description: description, Files: []File{{Path: "SKILL.md", Data: data}, {Path: "scripts/test", Data: []byte("content")}}}
	dir := t.TempDir()
	if err := Install(dir, []Skill{value}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "review", "scripts", "test")
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "content" {
		t.Fatalf("read: %q %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode: %v %v", info, err)
	}
}

func TestRejectInvalid(t *testing.T) {
	for _, data := range []string{"", "---\nname: BAD\ndescription: x\n---\n", "---\nname: ok\ndescription: ''\n---\n"} {
		if _, _, err := Parse([]byte(data)); err == nil {
			t.Fatalf("accepted %q", data)
		}
	}
	value := Skill{Name: "ok", Description: "x", Files: []File{{Path: "../outside", Data: []byte("x")}}}
	if err := Install(t.TempDir(), []Skill{value}); err == nil {
		t.Fatal("accepted traversal")
	}
}

func TestAttemptDir(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "work")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := AttemptDir("", workspace); err == nil {
		t.Fatal("accepted missing log path")
	}
	if _, err := AttemptDir(filepath.Join(workspace, "run.log"), workspace); err == nil {
		t.Fatal("accepted log inside workspace")
	}
	dir, err := AttemptDir(filepath.Join(root, "run.log"), workspace)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("attempt permissions: %v %v", info, err)
	}
}

func TestValidateFileLimitsAndCollisions(t *testing.T) {
	doc := []byte("---\nname: review\ndescription: Review\n---\ntext\n")
	valid := Skill{Name: "review", Description: "Review", Files: []File{{Path: "SKILL.md", Data: doc}}}
	tests := []Skill{
		{Name: "review", Description: "Review", Files: []File{{Path: "SKILL.md", Data: doc}, {Path: "SKILL.md", Data: doc}}},
		{Name: "review", Description: "Review", Files: []File{{Path: "SKILL.md", Data: doc}, {Path: "large", Data: make([]byte, MaxBytes)}}},
		{Name: "review", Description: "Wrong", Files: valid.Files},
	}
	tooMany := valid
	for i := 0; i < MaxFiles; i++ {
		tooMany.Files = append(tooMany.Files, File{Path: fmt.Sprintf("f%d", i)})
	}
	tests = append(tests, tooMany)
	for _, value := range tests {
		if err := Validate(value); err == nil {
			t.Fatalf("accepted invalid skill: %s", value.Name)
		}
	}
	dir := t.TempDir()
	if err := Install(dir, []Skill{valid}); err != nil {
		t.Fatal(err)
	}
	if err := Install(dir, []Skill{valid}); err == nil {
		t.Fatal("overwrote existing skill")
	}
}
