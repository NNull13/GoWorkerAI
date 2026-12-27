package report

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func workWorkflow() workflows.Workflow {
	return workflows.Workflow{Steps: []workflows.Step{
		{ID: "implement", Kind: workflows.StepAgent, Role: "Implementer", Check: true},
		{ID: "implement.check", Kind: workflows.StepCheck},
		{ID: "review", Kind: workflows.StepAgent, Role: "Reviewer", Rework: &workflows.Rework{Step: "implement"}},
		{ID: "gate", Kind: workflows.StepApproval, Judge: "review", Revise: "implement"},
	}}
}

func happened(kind tasks.EventKind, step int, data string) tasks.Event {
	return tasks.Event{Kind: kind, Step: step, Data: json.RawMessage(data)}
}

func ran(step, member, model string, cost *int64) storage.StepUsage {
	return storage.StepUsage{StepID: step, Member: member, Provider: "claude", Model: model, Duration: time.Second, CostMicroUSD: cost}
}

func TestWork(t *testing.T) {
	t.Parallel()
	const byPerson, byRules = `{"actor":{"kind":"operator"}}`, `{"actor":{"kind":"auto"}}`
	cost := new(int64)
	*cost = 5
	made := func(member string) []tasks.Event {
		return []tasks.Event{
			happened(tasks.MemberAssigned, 0, `{"member":"`+member+`"}`),
			happened(tasks.StepCompleted, 0, `{"step":"implement"}`),
			happened(tasks.CheckPassed, 1, `{"step":"implement.check"}`),
		}
	}
	reviewed := func(verdict string) []tasks.Event {
		return []tasks.Event{
			happened(tasks.MemberAssigned, 2, `{"member":"rev"}`),
			happened(tasks.StepCompleted, 2, `{"step":"review","handoff":true,"output":"{\"verdict\":\"`+verdict+`\"}"}`),
		}
	}
	back := []tasks.Event{happened(tasks.ReviewRevise, 2, `{"step":"review","target":"implement"}`)}
	decide := func(kind tasks.EventKind, actor string) []tasks.Event { return []tasks.Event{happened(kind, 3, actor)} }
	failedCheck := []tasks.Event{
		happened(tasks.MemberAssigned, 0, `{"member":"dev"}`), happened(tasks.StepCompleted, 0, `{"step":"implement"}`),
		happened(tasks.CheckFailed, 1, `{"step":"implement.check"}`),
	}
	both := []storage.StepUsage{ran("implement", "dev", "a", cost), ran("review", "rev", "b", cost)}

	for _, tt := range []struct {
		name   string
		status tasks.Status
		reason string
		step   int
		steps  []storage.StepUsage
		events []tasks.Event
		check  func(dev, rev client.MemberWork) bool
	}{
		{"accepted at first", tasks.Succeeded, "", 4, both,
			slices.Concat(made("dev"), reviewed("approve"), decide(tasks.ApprovalApproved, byPerson)),
			func(dev, rev client.MemberWork) bool {
				return dev.Outcome == client.WorkAccepted && dev.Rounds == 1 && dev.SentBack == client.WorkSentBack{} && dev.Checked &&
					dev.Kind == client.WorkMade && dev.Role == "Implementer" && *dev.CostMicroUSD == 5 && dev.DurationMS == 1000 &&
					rev.Kind == client.WorkReviewed && rev.Rounds == 1 && rev.PersonDecided == 1 && rev.PersonDisagreed == 0
			}},
		{"the reviewer sends it back", tasks.Succeeded, "", 4, append(both, ran("implement", "dev", "a", nil), ran("implement", "dev", "c", cost)),
			slices.Concat(made("dev"), reviewed("changes"), back, made("dev"), reviewed("approve"), decide(tasks.ApprovalApproved, byRules)),
			func(dev, rev client.MemberWork) bool {
				return dev.Rounds == 2 && dev.SentBack.Review == 1 && dev.CostMicroUSD == nil && len(dev.Runs) == 2 && dev.Runs[0].N == 2 &&
					rev.Rounds == 2 && rev.ReviewsSentBack == 1 && rev.PersonDecided == 0
			}},
		{"a person disagrees with the reviewer", tasks.TaskRejected, "no", 3, both,
			slices.Concat(made("dev"), reviewed("approve"), decide(tasks.ApprovalChangesRequested, byPerson), made("dev"),
				reviewed("approve"), decide(tasks.ApprovalChangesRequested, byRules), made("dev"), reviewed("approve"), decide(tasks.ApprovalRejected, byPerson)),
			func(dev, rev client.MemberWork) bool {
				return dev.Outcome == client.WorkNotAccepted && dev.SentBack == client.WorkSentBack{Person: 1, Rules: 1} &&
					rev.PersonDecided == 2 && rev.PersonDisagreed == 2
			}},
		{"a repaired check", tasks.Succeeded, "", 4, both, slices.Concat(failedCheck, made("dev")[2:], failedCheck),
			func(dev, _ client.MemberWork) bool { return dev.Checked && dev.CheckFailures == 1 }},
		{"the check never passes", tasks.Failed, "check_failed: exit 1", 1, both, failedCheck,
			func(dev, rev client.MemberWork) bool {
				return dev.Outcome == client.WorkNotAccepted && dev.CheckFailures == 1 && rev.Outcome == client.WorkNotCounted
			}},
		{"nothing changed", tasks.Failed, "no_changes: the agent made no changes", 0, both, made("dev"),
			func(dev, _ client.MemberWork) bool { return dev.Outcome == client.WorkNotAccepted }},
		{"the login failed", tasks.Failed, "login_required: sign in", 0, both, made("dev"),
			func(dev, _ client.MemberWork) bool { return dev.Outcome == client.WorkNotCounted }},
		{"cancelled", tasks.Cancelled, "", 0, both, made("dev"),
			func(dev, _ client.MemberWork) bool { return dev.Outcome == client.WorkNotCounted }},
		{"two members share a step", tasks.Succeeded, "", 4, []storage.StepUsage{ran("implement", "dev", "a", cost), ran("implement", "ana", "a", cost)},
			slices.Concat(made("dev"), back, made("ana")),
			func(dev, ana client.MemberWork) bool {
				return dev.Member == "dev" && dev.Rounds == 1 && dev.SentBack.Review == 1 && ana.Member == "ana" && ana.Rounds == 1 && ana.SentBack.Review == 0
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := tasks.Task{ID: "t_0001", Workflow: "demo", Status: tt.status, Reason: tt.reason, Step: tt.step, Inputs: json.RawMessage(`{"n":1,"brief":"\nFix it\nsoon"}`)}
			got := Work(storage.TaskWork{Task: task, Events: tt.events, Steps: tt.steps}, workWorkflow())
			if len(got) != 2 || got[0].Title != "Fix it" || !tt.check(got[0], got[1]) {
				t.Errorf("work = %+v", got)
			}
		})
	}

	// A step without a member, and a workflow that the configuration does not hold, have no rows.
	alone := storage.TaskWork{Task: tasks.Task{Status: tasks.Succeeded}, Steps: []storage.StepUsage{ran("implement", "", "a", cost)}}
	if got := Work(alone, workWorkflow()); len(got) != 0 {
		t.Errorf("without a member = %+v", got)
	}
	if got := Work(storage.TaskWork{Steps: both, Events: made("dev")}, workflows.Workflow{}); len(got) != 0 {
		t.Errorf("without a workflow = %+v", got)
	}
}
