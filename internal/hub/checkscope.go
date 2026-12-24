package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/checks"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type changedPathWorkspace interface {
	ChangedPaths(ctx context.Context, project, workspace, artifacts, base string) ([]string, error)
}

// checkLog returns the log of a check, or nothing when it cannot be read.
func (h *Hub) checkLog(rel string) string {
	filename, err := h.absState(rel)
	if err != nil {
		return ""
	}
	info, err := os.Lstat(filename)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(filename)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, process.DefaultLogLimit+256))
	if err != nil {
		return ""
	}
	return string(data)
}

func (h *Hub) checkOutput(failed *checkError, executable string, argv []string) (string, bool) {
	data := h.checkLog(failed.Log)
	header, output, found := strings.Cut(data, "\n---\n")
	want := fmt.Sprintf("adapter: command\nargv: %q\n", append([]string{executable}, argv[1:]...))
	trailer := "\n---\nstatus: exit status " + strconv.Itoa(failed.ExitCode) + "\n"
	body, ended := strings.CutSuffix(output, trailer)
	complete := failed.ExitCode == 1 && found && ended && strings.HasPrefix(header, want) && int64(len(data)-len(trailer)) <= process.DefaultLogLimit
	return body, complete
}

func (h *Hub) classifyCheck(ctx context.Context, failed *checkError, project workflows.Project, touches []string, workspace, artifacts, base string, retry bool) error {
	failed.ScopeResult = checks.ScopeUnknown
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if failed.lint {
		// Lint output is not go test output: every lint failure is in scope.
		failed.ScopeResult = checks.ScopeIn
		return nil
	}
	argv := project.Check.Argv
	if len(argv) == 0 {
		return nil
	}
	command, supported := checks.ParseCommand(argv)
	if !supported && project.Check.Format != workflows.CheckFormatGoTest {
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
	failed.parsed = true
	// Wrapper output identifies tests, but cannot establish the build flags,
	// working directories, or other commands that contributed to the exit status.
	if !retry || !supported || len(touches) == 0 || slices.ContainsFunc(touches, checks.UnclearTouch) {
		return nil
	}
	ws, ok := h.ws.(changedPathWorkspace)
	if !ok {
		return nil
	}
	paths, err := ws.ChangedPaths(ctx, project.Root, workspace, artifacts, base)
	if fatal := scopeProcessError(ctx, err); fatal != nil {
		return fatal
	}
	if err != nil || slices.ContainsFunc(paths, checks.UnclearPath) {
		return nil
	}
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil
	}
	dirs, err := checks.PackageDirs(ctx, executable, root, command, failures)
	if fatal := scopeProcessError(ctx, err); fatal != nil {
		return fatal
	}
	if err != nil {
		return nil
	}
	failed.ScopeResult = checks.Scope(slices.Concat(touches, paths), dirs)
	return nil
}

func scopeProcessError(ctx context.Context, err error) error {
	if errors.Is(err, process.ErrUncertain) || errors.Is(err, agents.ErrUncertain) {
		return agents.FromProcess(err)
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return context.Cause(ctx)
}

// checkBody returns what the check printed, from its log.
func (h *Hub) checkBody(rel string) string {
	_, body, _ := strings.Cut(h.checkLog(rel), "\n---\n")
	return body
}
