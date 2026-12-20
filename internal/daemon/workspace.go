package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	gitworkspace "github.com/NNull13/GoWorkerAI/internal/adapters/workspace/git"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
)

// workspaces is the only route from the daemon to Git.
var workspaces runtime.Workspace = gitworkspace.New()

func ensureWorkspace(ctx context.Context, project, workspace string) error {
	return workspaces.Ensure(ctx, project, workspace)
}

func removeWorkspace(ctx context.Context, project, workspace string) error {
	return workspaces.Remove(ctx, project, workspace)
}

func baseCommit(ctx context.Context, workspace, artifacts string, first bool) (string, error) {
	return workspaces.Base(ctx, workspace, artifacts, first)
}

func workspaceEvidence(ctx context.Context, workspace, artifacts, base string) (string, []byte, error) {
	diff, err := workspaces.Evidence(ctx, workspace, artifacts, base)
	if err != nil {
		return "", nil, err
	}
	return hashJSON([]string{base, string(diff)}), diff, nil
}

func writeArtifact(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".artifact-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
