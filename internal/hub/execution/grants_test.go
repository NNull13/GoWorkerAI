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
