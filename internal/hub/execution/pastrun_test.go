package execution

import (
	"encoding/json"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Each event after a stop says that the step which was cut is not the next one.
func TestCutStepOfAPastRun(t *testing.T) {
	flow := workflows.Workflow{Steps: []workflows.Step{
		{ID: "a", Kind: workflows.StepAgent}, {ID: "ok", Kind: workflows.StepCheck}, {ID: "route", Decision: &workflows.Decision{}}, {ID: "b", Kind: workflows.StepAgent},
	}}
	readied := func(reason string) tasks.Event {
		return tasks.Event{Kind: tasks.EventKind(tasks.Ready), Step: 0, Data: json.RawMessage(`{"reason":"` + reason + `"}`)}
	}
	stopped := readied(tasks.ReadyDaemonStopped)
	for _, tt := range []struct {
		name  string
		after []tasks.Event
		want  string
	}{
		{"nothing after it", nil, prompts.CutPreamble},
		{"the step finished", []tasks.Event{{Kind: tasks.StepCompleted, Data: json.RawMessage(`{"step":"a"}`)}}, ""},
		{"its check failed", []tasks.Event{{Kind: tasks.CheckFailed, Data: json.RawMessage(`{"step":"a"}`)}}, ""},
		{"a decision", []tasks.Event{{Kind: tasks.StepDecided, Step: 2, Data: json.RawMessage(`{"step":"route","path":"big"}`)}}, ""},
		{"a skipped step", []tasks.Event{{Kind: tasks.StepSkipped, Step: 3, Data: json.RawMessage(`{"step":"b"}`)}}, ""},
		{"another stop", []tasks.Event{{Kind: tasks.StepSkipped, Step: 3, Data: json.RawMessage(`{"step":"b"}`)}, stopped}, prompts.CutPreamble},
		{"a usage limit", []tasks.Event{readied(tasks.ReadyQuotaElapsed)}, prompts.ModelFallbackPreamble},
		{"a login", []tasks.Event{readied(tasks.ReadyLoginResumed)}, prompts.LoginPreamble},
	} {
		t.Run(tt.name, func(t *testing.T) {
			past := &pastRun{workflow: flow, evidence: evidence.Results{Latest: map[string]workflows.StepEvidence{}, Taken: workflows.Taken{}}}
			for _, event := range append([]tasks.Event{stopped}, tt.after...) {
				if err := past.observe(t.Context(), "t_0001", event); err != nil {
					t.Fatal(err)
				}
			}
			if past.evidence.Cut != tt.want {
				t.Errorf("cut = %q, want %q", past.evidence.Cut, tt.want)
			}
		})
	}
}
