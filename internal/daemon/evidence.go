package daemon

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const maxEvidence = 4 << 20

type boundedBuffer struct {
	bytes.Buffer
	exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	limit := min(maxEvidence-b.Len(), len(p))
	if limit < len(p) {
		b.exceeded = true
	}
	_, _ = b.Buffer.Write(p[:limit])
	return len(p), nil
}

func gitEvidence(ctx context.Context, workspace, index string, args ...string) ([]byte, error) {
	var output boundedBuffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = workspace
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	var stderr boundedBuffer
	cmd.Stdout = &output
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	if output.exceeded {
		return nil, errors.New("Git evidence exceeds capture limit")
	}
	return output.Bytes(), nil
}

func baseCommit(ctx context.Context, workspace, artifacts string, first bool) (string, error) {
	path := filepath.Join(artifacts, "base")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && first {
		if data, err = gitEvidence(ctx, workspace, "", "rev-parse", "HEAD"); err == nil {
			err = writeArtifact(path, data)
		}
	}
	if err != nil {
		return "", err
	}
	base := strings.TrimSpace(string(data))
	if raw, err := hex.DecodeString(base); err != nil || (len(raw) != 20 && len(raw) != 32) {
		return "", errors.New("invalid workspace base commit")
	}
	return base, nil
}

func workspaceEvidence(ctx context.Context, workspace, artifacts, base string) (string, []byte, error) {
	dir, err := os.MkdirTemp(artifacts, ".git-index-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	// An independent index includes new files without staging changes in the worktree.
	if _, err := gitEvidence(ctx, workspace, index, "read-tree", "HEAD"); err != nil {
		return "", nil, err
	}
	if _, err := gitEvidence(ctx, workspace, index, "add", "--all", "--"); err != nil {
		return "", nil, err
	}
	diff, err := gitEvidence(ctx, workspace, index, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", base, "--")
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
