package execution_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/command"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

// setupProject is a repository that ignores its dependencies, with a setup that
// installs them. What runs notes its name in the file runs.
type setupProject struct {
	*hub.Hub
	db         storage.Store
	root, runs string
}

func newSetupProject(t *testing.T, access, setup string) *setupProject {
	t.Helper()
	p := &setupProject{db: hubtest.OpenStore(t), root: t.TempDir(), runs: filepath.Join(t.TempDir(), "runs")}
	hubtest.RecoveryGit(t, p.root, "init", "-q", "-b", "develop")
	hubtest.RecoveryGit(t, p.root, "config", "user.name", "Setup Test")
	hubtest.RecoveryGit(t, p.root, "config", "user.email", "setup@example.test")
	if err := os.WriteFile(filepath.Join(p.root, ".gitignore"), []byte("deps\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hubtest.RecoveryGit(t, p.root, "add", ".")
	hubtest.RecoveryGit(t, p.root, "commit", "-qm", "start")
	p.Hub = hub.New(hub.Deps{Store: p.db, StateDir: t.TempDir(), Specs: hubtest.Adapters(), Workspace: gitws.New(),
		NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
			if name == checks.Adapter {
				return command.New(options.Argv)
			}
			return hubtest.FuncAgent(func(_ context.Context, step agents.Step, _ func(agents.Event)) (agents.Result, error) {
				file, err := os.OpenFile(p.runs, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					return agents.Result{}, err
				}
				defer file.Close()
				if _, err := fmt.Fprintln(file, "agent"); err != nil {
					return agents.Result{}, err
				}
				return agents.Result{Message: "Done."}, os.WriteFile(filepath.Join(step.Workspace, "work"), []byte("work"), 0o600)
			}), nil
		},
	})
	hubtest.StartHub(t, p.Hub)
	note := "echo %s >> '" + p.runs + "'; "
	config := fmt.Sprintf(`{"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":%q,"setup":{"argv":["sh","-c",%q]},"check":{"argv":["sh","-c",%q]}}},
		"profiles":{"agent":{"adapter":"fake","access":%q}},
		"workflows":{
			"demo":{"projects":["repo"],"steps":[{"id":"write","type":"agent","profile":"agent","check":true},{"id":"gate","type":"approval","of":["write"]}]},
			"read":{"projects":["repo"],"steps":[{"id":"look","type":"agent","profile":"agent"}]}}}`,
		p.root, fmt.Sprintf(note, "setup")+setup, fmt.Sprintf(note, "check")+"test -e deps/lib", access)
	if _, err := p.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *setupProject) start(t *testing.T, workflow string) tasks.Task {
	t.Helper()
	task, _, err := p.Submit(t.Context(), storage.Request{Workflow: workflow, Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (p *setupProject) wantRuns(t *testing.T, want string) {
	t.Helper()
	data, err := os.ReadFile(p.runs)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(string(data)), ","); got != want {
		t.Fatalf("runs = %q, want %q", got, want)
	}
}

const installs = "mkdir deps && touch deps/lib"

func TestSetupRunsOnceInEachWorkspace(t *testing.T) {
	t.Parallel()
	p := newSetupProject(t, "edit_and_run", installs)
	task := p.start(t, "demo")
	gate := hubtest.WaitForApprovals(t, p.db, 1)[0]
	p.wantRuns(t, "setup,agent,check")
	if _, err := p.RequestChanges(t.Context(), gate.ID, gate.Hash, "again"); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForEvents(t, p.db, task.ID, tasks.EventKind(tasks.AwaitingApproval), 2)
	p.wantRuns(t, "setup,agent,check,agent,check")
	gate = hubtest.WaitForApprovals(t, p.db, 1)[0]
	if strings.Contains(string(gate.Subject), "deps/lib") {
		t.Error("the dependencies count as work of the task")
	}
	if _, err := p.Decide(t.Context(), gate.ID, gate.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	hubtest.WaitForStatus(t, p.db, task.ID, tasks.Succeeded)
	if _, err := p.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{Into: "develop"}); err != nil {
		t.Fatal(err)
	}
	p.wantRuns(t, "setup,agent,check,agent,check,setup,check")
	logs, err := p.TaskLogs(t.Context(), task.ID)
	if err != nil || logs[0].Kind != client.LogSetup {
		t.Fatalf("logs = %+v, %v; want the setup first", logs, err)
	}
}

func TestSetupWaitsForAStepThatRunsCommands(t *testing.T) {
	t.Parallel()
	p := newSetupProject(t, "edit", installs)
	hubtest.WaitForStatus(t, p.db, p.start(t, "read").ID, tasks.Succeeded)
	p.wantRuns(t, "agent")
	p.start(t, "demo")
	hubtest.WaitForApprovals(t, p.db, 1)
	p.wantRuns(t, "agent,agent,setup,check")
}

func TestSetupThatFailsStopsBeforeTheAgent(t *testing.T) {
	t.Parallel()
	p := newSetupProject(t, "edit_and_run", "echo no such package; exit 3")
	failed := hubtest.WaitForStatus(t, p.db, p.start(t, "demo").ID, tasks.Failed)
	p.wantRuns(t, "setup")
	for _, want := range []string{"setup_failed: sh failed with exit status 3; see artifacts/", "no such package"} {
		if !strings.Contains(failed.Reason, want) {
			t.Errorf("reason = %q, want %q in it", failed.Reason, want)
		}
	}
}
