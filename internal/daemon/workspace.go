package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

// workspaceEvidence returns the snapshot hash and the diff of the workspace against base.
func workspaceEvidence(ctx context.Context, ws workspaces.Workspace, workspace, artifacts, base string) (string, []byte, error) {
	diff, err := ws.Evidence(ctx, workspace, artifacts, base)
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
