package handoff

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestQuestion(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, report, want string
	}{
		{"block", "I read it.\n```json\n{\"status\":\"needs_answer\",\"question\":\" Which order? \"}\n```", "Which order?"},
		{"only the object", `{"question":"Which order?","status":"needs_answer"}`, "Which order?"},
		{"more fields are a handoff", `{"status":"needs_answer","question":"Which order?","amount":"1"}`, ""},
		{"another status", `{"status":"done","question":"Which order?"}`, ""},
		{"no question", `{"status":"needs_answer","question":"  "}`, ""},
		{"prose", "Which order?", ""},
		{"not an object", `["needs_answer","Which order?"]`, ""},
		{"empty", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := Question(tt.report); got != tt.want || ok != (tt.want != "") {
				t.Errorf("Question() = %q, %t, want %q", got, ok, tt.want)
			}
		})
	}
	long, ok := Question(`{"status":"needs_answer","question":"` + strings.Repeat("é", MaxQuestionBytes) + `"}`)
	if !ok || len(long) > MaxQuestionBytes || !utf8.ValidString(long) || !strings.HasSuffix(long, "…") {
		t.Errorf("long question has %d bytes, %t", len(long), ok)
	}
}
