package hub

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestSubmitKeepsTheAcceptanceCriteria(t *testing.T) {
	h, _, parent, _, catalog := submitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`)
	child, err := h.AgentSubmitTask(t.Context(), bindTestSession(t, h, parent, catalog), AgentLaunch{Workflow: "child", Acceptance: "  The tests pass\n", Inputs: childInputs(1)})
	if err != nil || child.Acceptance != "The tests pass" {
		t.Fatalf("child = %+v, %v", child, err)
	}
	req := storage.Request{Workflow: "child", Project: parent.Project, Inputs: childInputs(2), Key: "k", Acceptance: "It is fast"}
	first, _, err := h.Submit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if again, dup, err := h.Submit(t.Context(), req); err != nil || !dup || again.ID != first.ID || again.Acceptance != "It is fast" {
		t.Errorf("repeat = %+v, %v, %v", again, dup, err)
	}
	req.Acceptance = "It is small"
	if _, _, err := h.Submit(t.Context(), req); err == nil {
		t.Error("the same key took other criteria")
	}
	req.Key, req.Acceptance = "", strings.Repeat("x", maxAcceptance+1)
	if _, _, err := h.Submit(t.Context(), req); err == nil || !strings.Contains(err.Error(), "at most 8000 bytes") {
		t.Errorf("long criteria: %v", err)
	}
}

func TestAcceptancePrompt(t *testing.T) {
	if got := acceptancePrompt(workflows.Step{}, "", workflows.AccessReadOnly); got != "" {
		t.Errorf("without criteria = %q", got)
	}
	for _, tt := range []struct {
		name, access, want string
		step               workflows.Step
	}{
		{"maker", "", "Your work is done only when", workflows.Step{}},
		{"reviewer", workflows.AccessReadOnly, "Check them one by one", workflows.Step{}},
		{"coordinator", workflows.AccessReadOnly, "Give each task that you launch", workflows.Step{Wake: &workflows.Wake{}}},
	} {
		if got := acceptancePrompt(tt.step, "The tests pass", tt.access); !strings.Contains(got, "\nThe tests pass\n") || !strings.Contains(got, tt.want) {
			t.Errorf("%s = %q, want %q", tt.name, got, tt.want)
		}
	}
}
