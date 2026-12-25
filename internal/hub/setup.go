package hub

import (
	"context"
	"fmt"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

// setupLog names the log of the setup command. A dot at the start keeps it apart
// from the steps, whose IDs begin with a letter or a digit.
const setupLog = ".setup"

// setUp runs the setup command of the project before the first step that runs
// commands in the workspace. A setup that a stop cut runs again.
func (r *taskRun) setUp(ctx context.Context, index int) error {
	command := r.project.Setup
	if len(command.Argv) == 0 || r.isSetUp {
		return nil
	}
	done, err := r.hub.db.Events(ctx, r.task.ID, tasks.WorkspaceSetUp)
	if err != nil {
		return err
	}
	if len(done) > 0 {
		r.isSetUp = true
		return nil
	}
	agent, err := r.hub.newAgent(checkAdapter, agents.Options{Argv: command.Argv})
	if err != nil {
		return err
	}
	path := statedir.FreshLog(r.tree.artifacts, setupLog)
	log, err := r.hub.files.Relative(path)
	if err != nil {
		return err
	}
	started := r.hub.now()
	result, err := agent.Run(ctx, agents.Step{Workspace: r.tree.path, LogPath: path, Timeout: command.Timeout}, nil)
	if err != nil {
		return fmt.Errorf("setup of the workspace: %w", err)
	}
	if result.ExitCode != 0 {
		output := checks.Excerpt(r.hub.checkBody(log), process.Clip(result.Output, process.OutputLimit))
		return fmt.Errorf("setup_failed: %s failed with exit status %d; see %s\n%s", command.Argv[0], result.ExitCode, log, output)
	}
	if err := r.record(ctx, tasks.WorkspaceSetUp, index, checkTiming{DurationMS: r.hub.now().Sub(started).Milliseconds()}); err != nil {
		return err
	}
	r.isSetUp = true
	return nil
}
