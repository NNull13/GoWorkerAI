//go:build unix

package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// readOnlyFile names the artifact with the tree of the workspace before a
// read-only step and the step. It stays until the step proves to have changed
// nothing, so it also survives a restart.
const readOnlyFile = "read-only"

// BeginReadOnly records the content of the workspace before a read-only step.
func (*Workspace) BeginReadOnly(ctx context.Context, project, path, artifacts, base, step string) error {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	tree, _, err := writeTree(ctx, project, path, artifacts, base)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(artifacts, readOnlyFile), []byte(tree+" "+step+"\n"))
}

// CheckReadOnly returns the files that changed since BeginReadOnly and the step
// that it was called for. Without changes, or without a step to check, it
// returns no files. It leaves the workspace alone.
func (*Workspace) CheckReadOnly(ctx context.Context, project, path, artifacts, base string) (step string, files []string, err error) {
	saved, step, err := readOnlyTree(artifacts)
	if err != nil || saved == "" {
		return "", nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	tree, _, err := writeTree(ctx, project, path, artifacts, base)
	if err != nil {
		return step, nil, err
	}
	if tree == saved {
		return step, nil, os.Remove(filepath.Join(artifacts, readOnlyFile))
	}
	changes, err := treeChanges(ctx, project, saved, tree)
	for _, ch := range changes {
		files = append(files, ch.path)
	}
	return step, files, err
}

// PartialWork is Evidence without what a read-only step may have written: when
// one did not end well, the work is that of the steps before it.
func (w *Workspace) PartialWork(ctx context.Context, project, path, artifacts, base string) ([]byte, error) {
	saved, _, err := readOnlyTree(artifacts)
	if err != nil {
		return nil, err
	}
	if saved == "" {
		return w.Evidence(ctx, project, path, artifacts, base)
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	return view{path: project}.patch(ctx, base, saved)
}

// readOnlyTree returns what BeginReadOnly recorded, or nothing when no
// read-only step is left to check.
func readOnlyTree(artifacts string) (tree, step string, err error) {
	data, err := os.ReadFile(filepath.Join(artifacts, readOnlyFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", "", nil
	}
	tree, step, _ = strings.Cut(strings.TrimSpace(string(data)), " ")
	return tree, step, err
}
