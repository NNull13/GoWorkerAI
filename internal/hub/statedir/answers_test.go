package statedir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSaveAnswer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "write.log")
	for _, answer := range []string{"first answer, which is longer", "second"} {
		if err := SaveAnswer(log, answer); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "write.answer.md"))
		if err != nil || string(data) != answer {
			t.Fatalf("answer = %q, %v, want %q", data, err, answer)
		}
	}
	if err := SaveAnswer(log, "x"+strings.Repeat("é", MaxAnswerBytes)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(AnswerPath(log))
	if err != nil || len(data) > MaxAnswerBytes || len(data) < MaxAnswerBytes-1 || !utf8.Valid(data) {
		t.Errorf("long answer has %d bytes, %v", len(data), err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Errorf("files = %v, %v, want only the answer", files, err)
	}
	if err := SaveAnswer(filepath.Join(dir, "gone", "write.log"), "x"); err == nil {
		t.Error("no error without the folder")
	}
}
