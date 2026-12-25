package hub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestProjectWithoutACheckLeavesItOut(t *testing.T) {
	t.Parallel()
	p := newSetupProject(t, "edit_and_run", "true")
	docs := t.TempDir()
	recoveryGit(t, docs, "init", "-q", "-b", "develop")
	recoveryGit(t, docs, "-c", "user.name=Docs Test", "-c", "user.email=docs@example.test", "commit", "-q", "--allow-empty", "-m", "start")
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":%q,"check":{"argv":["sh","-c",%q]}},"docs":{"root":%q}},
		"profiles":{"agent":{"adapter":"fake","access":"edit_and_run"}},
		"workflows":{"demo":{"projects":["repo","docs"],"steps":[{"id":"write","type":"agent","profile":"agent","check":true},{"id":"gate","type":"approval","of":["write"]}]}}}`,
		p.root, "echo check >> '"+p.runs+"'", docs)
	active, err := p.db.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(t.Context(), []byte(config), active.ID, true); err != nil {
		t.Fatal(err)
	}
	task, _, err := p.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	gate := waitForApprovals(t, p.db, 1)[0]
	p.wantRuns(t, "agent")
	waitForEvents(t, p.db, task.ID, tasks.StepSkipped, 1)
	if passed, err := p.db.Events(t.Context(), task.ID, tasks.CheckPassed); err != nil || len(passed) != 0 {
		t.Fatalf("check_passed events = %v, %v; nothing was checked", passed, err)
	}
	var subject tasks.Subject[workflows.StepEvidence]
	if err := json.Unmarshal(gate.Subject, &subject); err != nil || len(subject.Evidence) != 1 || subject.Evidence[0].Step != "write" {
		t.Fatalf("evidence = %+v, %v; want only the agent step", subject.Evidence, err)
	}
	if !strings.Contains(string(subject.Risk), "no check") {
		t.Errorf("risk = %s; want that no check passed", subject.Risk)
	}
	// The next round leaves the check out too.
	if _, err := p.RequestChanges(t.Context(), gate.ID, gate.Hash, "again"); err != nil {
		t.Fatal(err)
	}
	gate = nextApproval(t, p.db, gate.ID)
	p.wantRuns(t, "agent,agent")
	if _, err := p.Decide(t.Context(), gate.ID, gate.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, p.db, task.ID, tasks.Succeeded)

	if _, _, err := p.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"}); err != nil {
		t.Fatal(err)
	}
	waitForApprovals(t, p.db, 1)
	p.wantRuns(t, "agent,agent,agent,check")
}

func TestCoordinatorHearsOfItsOtherProjects(t *testing.T) {
	t.Parallel()
	cfg := workflows.Catalog{
		Profiles: map[string]workflows.Profile{"lead": {Tools: []string{"task.submit"}}, "dev": {}},
		Tools:    []workflows.Tool{{Name: "task.submit", Kind: "hub", Workflows: []string{"build"}, Projects: []string{"api", "web"}}},
	}
	tell := func(profile string) string {
		step := stepRun{taskRun: &taskRun{cfg: cfg, task: tasks.Task{Project: "api"}}, step: workflows.Step{Profile: profile}}
		return step.reachedProjects()
	}
	if got := tell("lead"); !strings.Contains(got, "of the team: web.") {
		t.Errorf("lead reads %q", got)
	}
	if got := tell("dev"); got != "" {
		t.Errorf("dev reads %q", got)
	}
}
