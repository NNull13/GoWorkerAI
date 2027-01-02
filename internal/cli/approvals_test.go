package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestApproveAction(t *testing.T) {
	file := filepath.Join(t.TempDir(), "data.json")
	if err := os.WriteFile(file, []byte(`{"to":"ana"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name     string
		flags    []string
		wantExit int
		want     map[string]any
	}{
		{"corrected", []string{"--data", file}, 0, map[string]any{"decision": "approve", "data": `{"to":"ana"}`}},
		{"protected", []string{"--confirm-protected", "main"}, 0, map[string]any{"decision": "approve", "confirm_protected": "main"}},
		{"left out", []string{"--skip"}, 0, map[string]any{"decision": "skip"}},
		{"already happened", []string{"--done"}, 0, map[string]any{"decision": "done"}},
		{"both", []string{"--skip", "--done"}, 2, nil},
		{"left out with data", []string{"--skip", "--data", file}, 2, nil},
		{"no file", []string{"--data", file + ".x"}, 2, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, daemon := startDecisionDaemon(t, client.Inbox{})
			stubPrompt(t, false, "", io.Discard)
			var err error
			captureStdout(t, func() {
				err = Run(t.Context(), Deps{}, c, append([]string{"approve", "t_0001", "--hash", testHash}, tt.flags...), "")
			})
			if got := exitCode(err); got != tt.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tt.wantExit)
			}
			if tt.want == nil {
				return
			}
			got := daemon.last(t)
			for key, want := range tt.want {
				value := got[key]
				if key == "data" {
					raw, _ := json.Marshal(value)
					value = string(raw)
				}
				if value != want {
					t.Errorf("%s = %v, want %v", key, value, want)
				}
			}
		})
	}
}

// What a person reads before approving names the action, its data and the rest.
func TestConfirmApprovalShowsTheAction(t *testing.T) {
	approval := client.Approval{ID: "ap_1", TaskID: "t_1", Hash: testHash, Action: &client.ApprovalAction{
		Name: "merge", Data: json.RawMessage(`{"into":"main"}`), Why: "uncertain", Detail: "it did not end",
		Target: &client.ActionTarget{Branch: "main", Protected: "main"},
		Done:   []client.ActionDone{{Name: "tell", Result: json.RawMessage(`{"id":1}`)}}, Next: []client.ActionNext{{Name: "mail_ana"}},
	}}
	for decision, question := range map[client.Decision]string{
		client.DecisionApprove: "Do merge now?", client.DecisionSkip: "Go on without merge?", client.DecisionDone: "Did merge already happen?",
	} {
		var out, hints strings.Builder
		stubPrompt(t, true, "y\n", &out)
		if !confirmApproval(approval, client.DecisionRequest{Decision: decision}) {
			t.Errorf("%s was not confirmed", decision)
		}
		for _, want := range []string{question, `data: {"into":"main"}`, "already done: tell", "then: mail_ana", "protected branch: main", "uncertain: it did not end"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("prompt misses %q: %s", want, out.String())
			}
		}
		PrintDecisionHints(&hints, approval, "")
		for _, want := range []string{"--confirm-protected main", "--skip", "--done"} {
			if !strings.Contains(hints.String(), want) {
				t.Errorf("hints miss %q: %s", want, hints.String())
			}
		}
	}
}

// The branch that a person reads is the one of the data that they send.
func TestWriteActionNamesTheBranch(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, data, target, corrected, want string }{
		{"as proposed", `{"branch":"fix/a"}`, "fix/a", "", "changes: fix/a\n"},
		{"without a name", `{"title":"A"}`, "goworker/t_1", `{"title":"B"}`, "changes: goworker/t_1\n"},
		{"corrected", `{"branch":"fix/a"}`, "fix/a", `{"branch":"fix/b"}`, "changes: fix/b\n"},
		{"cleared", `{"branch":"fix/a"}`, "fix/a", `{"branch":""}`, "changes: goworker/t_1\n"},
		{"left out", `{"branch":"fix/a"}`, "fix/a", `{"title":"B"}`, "changes: goworker/t_1\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			writeAction(&out, "", client.ApprovalAction{Name: "open_pull_request", Data: json.RawMessage(tt.data), Target: &client.ActionTarget{Branch: tt.target, DefaultBranch: "goworker/t_1"}}, json.RawMessage(tt.corrected))
			if !strings.Contains(out.String(), tt.want) {
				t.Errorf("output = %q, want %q", out.String(), tt.want)
			}
		})
	}
}
