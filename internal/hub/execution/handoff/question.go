package handoff

import (
	"encoding/json"
	"strings"
)

// MaxQuestionBytes bounds the question of an agent. A longer one loses its end.
const MaxQuestionBytes = 4 << 10

// Question returns what the agent asks when its report ends with exactly
// {"status":"needs_answer","question":"..."}. Any other report, also one whose
// handoff has those fields and more, is an answer and not a question.
func Question(report string) (string, bool) {
	candidate, ok := lastJSONBlock(report)
	if !ok {
		candidate = strings.TrimSpace(report)
	}
	if !strings.HasPrefix(strings.TrimSpace(candidate), "{") {
		return "", false
	}
	var fields map[string]string
	if json.Unmarshal([]byte(candidate), &fields) != nil || len(fields) != 2 || fields["status"] != "needs_answer" {
		return "", false
	}
	question := strings.TrimSpace(fields["question"])
	if len(question) > MaxQuestionBytes {
		question = strings.ToValidUTF8(question[:MaxQuestionBytes-len("…")], "") + "…"
	}
	return question, question != ""
}
