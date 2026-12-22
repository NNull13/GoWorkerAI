package workflows

import (
	"encoding/json"
	"strings"
)

// Rework bounds and defaults.
const (
	DefaultReworkRounds = 2
	MaxReworkRounds     = 5
)

// Rework sends the work of an earlier agent step back for another round when
// the handoff of the step that declares it has Field equal to Equals. The
// handoff's findings reach the earlier step as reviewer feedback.
type Rework struct {
	// Step is the ID of the earlier edit-capable agent step that runs again.
	Step string
	// Field names a string enum field of the declaring step's output.
	Field  string
	Equals string
	// MaxRounds bounds the rounds of one task step.
	MaxRounds int
}

// Matches reports whether a validated handoff asks for another round.
func (r Rework) Matches(handoff string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(handoff), &fields) != nil {
		return false
	}
	var value string
	return json.Unmarshal(fields[r.Field], &value) == nil && value == r.Equals
}

// Review returns the reviewer verdict and findings of a typed handoff: its
// string verdict field and Findings. ok is false when the handoff has no
// string verdict.
func Review(handoff string) (verdict, findings string, ok bool) {
	var fields map[string]any
	if json.Unmarshal([]byte(handoff), &fields) != nil {
		return "", "", false
	}
	verdict, ok = fields["verdict"].(string)
	if !ok {
		return "", "", false
	}
	return verdict, findingsField(fields), true
}

// Findings returns the findings field of a typed handoff, or its summary
// field when findings is empty.
func Findings(handoff string) string {
	var fields map[string]any
	if json.Unmarshal([]byte(handoff), &fields) != nil {
		return ""
	}
	return findingsField(fields)
}

func findingsField(fields map[string]any) string {
	text, _ := fields["findings"].(string)
	if strings.TrimSpace(text) == "" {
		text, _ = fields["summary"].(string)
	}
	return text
}

// LatestReview returns the verdict and findings of the last typed handoff in
// evidence that carries a verdict, as Review reads them.
func LatestReview(evidence []StepEvidence) (verdict, findings string, ok bool) {
	for i := len(evidence) - 1; i >= 0; i-- {
		if !evidence[i].Handoff {
			continue
		}
		if verdict, findings, ok = Review(evidence[i].Output); ok {
			return verdict, findings, true
		}
	}
	return "", "", false
}
