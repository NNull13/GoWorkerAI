package execution

import (
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestCoordinatorHearsOfItsOtherProjects(t *testing.T) {
	t.Parallel()
	cfg := workflows.Catalog{
		Profiles: map[string]workflows.Profile{"lead": {Tools: []string{"task.submit"}}, "dev": {}},
		Tools:    []workflows.Tool{{Name: "task.submit", Kind: "hub", Workflows: []string{"build"}, Projects: []string{"api", "web"}}},
		Workflows: map[string]workflows.Workflow{"build": {Inputs: []workflows.Input{
			{Name: "task", Type: workflows.InputString, Required: true}, {Name: "summary", Type: workflows.InputString},
		}}},
	}
	launches := func(profile string) string {
		step := StepRun{TaskRun: &TaskRun{Cfg: cfg}, Step: workflows.Step{Profile: profile}}
		return step.launchedWorkflows()
	}
	if got := launches("lead"); !strings.HasSuffix(got, "\n- build: task (string, required), summary (string)") {
		t.Errorf("lead can launch %q", got)
	}
	if got := launches("dev"); got != "" {
		t.Errorf("dev can launch %q", got)
	}
	tell := func(profile string) string {
		step := StepRun{TaskRun: &TaskRun{Cfg: cfg, task: tasks.Task{Project: "api"}}, Step: workflows.Step{Profile: profile}}
		return step.reachedProjects()
	}
	if got := tell("lead"); !strings.Contains(got, "of the team: web.") {
		t.Errorf("lead reads %q", got)
	}
	if got := tell("dev"); got != "" {
		t.Errorf("dev reads %q", got)
	}
}

func TestAgentReadsWhatItsToolsAreFor(t *testing.T) {
	t.Parallel()
	cfg := workflows.Catalog{Tools: []workflows.Tool{
		{Name: "add_tax", Kind: "code", Description: "Adds the tax\nto an amount."},
		{Name: "chat", Kind: "webhook", Description: "Tells the team."},
		{Name: "count_words", Kind: "code", Description: "Counts words."},
	}}
	step := StepRun{TaskRun: &TaskRun{Cfg: cfg}}
	if got, want := step.grantedTools(workflows.Profile{Tools: []string{"add_tax", "chat"}}), "\nYou were given these tools:\n- add_tax: Adds the tax to an amount.\n- chat: Tells the team."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := step.grantedTools(workflows.Profile{}); got != "" {
		t.Errorf("without tools: %q", got)
	}
}
