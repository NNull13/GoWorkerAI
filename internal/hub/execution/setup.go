package execution

import (
	"context"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/output"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// setUp runs the setup command of the project before the first step that runs
// commands in the workspace. A setup that a stop cut runs again.
func (r *TaskRun) setUp(ctx context.Context, index int) error {
	command := r.project.Setup
	if len(command.Argv) == 0 || r.isSetUp {
		return nil
	}
	done, err := r.Runner.Store.Events(ctx, r.task.ID, tasks.WorkspaceSetUp)
	if err != nil {
		return err
	}
	if len(done) > 0 {
		r.isSetUp = true
		return nil
	}
	agent, err := r.Runner.NewAgent(checks.Adapter, agents.Options{Argv: command.Argv})
	if err != nil {
		return err
	}
	path := statedir.FreshLog(r.Tree.Artifacts, statedir.SetupLog)
	log, err := r.Runner.Files.Relative(path)
	if err != nil {
		return err
	}
	cache, release, err := r.Runner.Caches.UseForChecks(ctx, r.task.Project)
	if err != nil {
		return err
	}
	defer release()
	started := r.Runner.Now()
	result, err := agent.Run(ctx, agents.Step{Workspace: r.Tree.Path, LogPath: path, Timeout: command.Timeout, BuildCache: cache}, nil)
	if err != nil {
		return fmt.Errorf("setup of the workspace: %w", err)
	}
	if result.ExitCode != 0 {
		printed := checks.Excerpt(r.Runner.CheckBody(log), process.Clip(result.Output, process.OutputLimit))
		return fmt.Errorf("setup_failed: %s failed with exit status %d; see %s\n%s", command.Argv[0], result.ExitCode, log, printed)
	}
	if err := r.record(ctx, tasks.WorkspaceSetUp, index, output.CheckTiming{DurationMS: r.Runner.Now().Sub(started).Milliseconds()}); err != nil {
		return err
	}
	r.isSetUp = true
	return nil
}
