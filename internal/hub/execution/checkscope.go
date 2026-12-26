package execution

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/evidence"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type changedPathWorkspace interface {
	ChangedPaths(ctx context.Context, project, workspace, artifacts, base string) ([]string, error)
}

func (h *Runner) checkOutput(failed *CheckError, executable string, argv []string) (string, bool) {
	data := h.Files.ReadLog(failed.Log)
	header, output, found := strings.Cut(data, "\n---\n")
	want := fmt.Sprintf("adapter: command\nargv: %q\n", append([]string{executable}, argv[1:]...))
	trailer := "\n---\nstatus: exit status " + strconv.Itoa(failed.ExitCode) + "\n"
	body, ended := strings.CutSuffix(output, trailer)
	complete := failed.ExitCode == 1 && found && ended && strings.HasPrefix(header, want) && int64(len(data)-len(trailer)) <= process.DefaultLogLimit
	return body, complete
}

// ClassifyCheck says whether the change of the task can be the cause of a failed check.
func (h *Runner) ClassifyCheck(ctx context.Context, failed *CheckError, check workflows.Command, touches []string, tree evidence.Worktree, retry bool) error {
	failed.ScopeResult = checks.ScopeUnknown
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if failed.lint {
		// Lint output is not go test output: every lint failure is in scope.
		failed.ScopeResult = checks.ScopeIn
		return nil
	}
	argv := check.Argv
	if len(argv) == 0 {
		return nil
	}
	command, supported := checks.ParseCommand(argv)
	if !supported && check.Format != workflows.CheckFormatGoTest {
		return nil
	}
	executable, err := exec.LookPath(argv[0])
	if err != nil {
		return nil
	}
	output, full := h.checkOutput(failed, executable, argv)
	if !full {
		return nil
	}
	failures, complete := checks.ParseOutput(output, command.JSON)
	if !complete {
		return nil
	}
	failed.Failures = failures
	failed.Parsed = true
	// Wrapper output identifies tests, but cannot establish the build flags,
	// working directories, or other commands that contributed to the exit status.
	if !retry || !supported || len(touches) == 0 || slices.ContainsFunc(touches, checks.UnclearTouch) {
		return nil
	}
	ws, ok := tree.Workspaces.(changedPathWorkspace)
	if !ok {
		return nil
	}
	paths, err := ws.ChangedPaths(ctx, tree.Project, tree.Path, tree.Artifacts, tree.Base)
	if fatal := ScopeProcessError(ctx, err); fatal != nil {
		return fatal
	}
	if err != nil || slices.ContainsFunc(paths, checks.UnclearPath) {
		return nil
	}
	root, err := filepath.EvalSymlinks(tree.Path)
	if err != nil {
		return nil
	}
	dirs, err := checks.PackageDirs(ctx, executable, root, command, failures)
	if fatal := ScopeProcessError(ctx, err); fatal != nil {
		return fatal
	}
	if err != nil {
		return nil
	}
	failed.ScopeResult = checks.Scope(slices.Concat(touches, paths), dirs)
	return nil
}

// ScopeProcessError tells a stopped task apart from a check that cannot be classified.
func ScopeProcessError(ctx context.Context, err error) error {
	if errors.Is(err, process.ErrUncertain) || errors.Is(err, agents.ErrUncertain) {
		return agents.FromProcess(err)
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return context.Cause(ctx)
}
