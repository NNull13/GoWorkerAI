package skills

import (
	"fmt"
	"testing"
)

func TestParse(t *testing.T) {
	name, description, err := Parse([]byte("---\nname: review\ndescription: Review changes\n---\nInstructions\n"))
	if err != nil || name != "review" || description != "Review changes" {
		t.Fatalf("Parse = %q, %q, %v", name, description, err)
	}
}

func TestRejectInvalid(t *testing.T) {
	for _, data := range []string{"", "---\nname: BAD\ndescription: x\n---\n", "---\nname: ok\ndescription: ''\n---\n"} {
		if _, _, err := Parse([]byte(data)); err == nil {
			t.Fatalf("accepted %q", data)
		}
	}
	value := Skill{Name: "ok", Description: "x", Files: []File{{Path: "../outside", Data: []byte("x")}}}
	if err := Validate(value); err == nil {
		t.Fatal("accepted traversal")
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
	for i := range MaxFiles {
		tooMany.Files = append(tooMany.Files, File{Path: fmt.Sprintf("f%d", i)})
	}
	tests = append(tests, tooMany)
	for _, value := range tests {
		if err := Validate(value); err == nil {
			t.Fatalf("accepted invalid skill: %s", value.Name)
		}
	}
}
