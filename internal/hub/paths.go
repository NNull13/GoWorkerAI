package hub

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// relState converts an absolute path inside the hub's state directory into a
// slash-separated path relative to the state directory. Paths outside the state
// directory (or equal to it) are refused.
func (h *Hub) relState(abs string) (string, error) {
	if h.stateDir == "" {
		return "", errors.New("state directory is not set")
	}
	if abs == "" {
		return "", errors.New("state path is empty")
	}
	base, err := filepath.Abs(h.stateDir)
	if err != nil {
		return "", err
	}
	target, err := filepath.Abs(abs)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return "", err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside state directory", abs)
	}
	return filepath.ToSlash(rel), nil
}

// absState resolves a slash-separated path relative to the hub's state
// directory back to an absolute filesystem path. Empty paths, absolute paths,
// and any path containing a ".." segment are refused.
func (h *Hub) absState(rel string) (string, error) {
	if h.stateDir == "" {
		return "", errors.New("state directory is not set")
	}
	if rel == "" {
		return "", errors.New("state-relative path is empty")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("state-relative path %q must not be absolute", rel)
	}
	slashed := strings.ReplaceAll(rel, `\`, "/")
	if slices.Contains(strings.Split(slashed, "/"), "..") {
		return "", fmt.Errorf("state-relative path %q must not contain '..'", rel)
	}
	cleaned := path.Clean(slashed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("state-relative path %q escapes state directory", rel)
	}
	base, err := filepath.Abs(h.stateDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.FromSlash(cleaned)), nil
}

// privatePaths returns the parts of the state directory that the agents of a
// task must not read: the operator's credentials, the database, and the
// artifacts and workspaces of every task except its own.
func (h *Hub) privatePaths(taskID string) (deny, allow []string, err error) {
	// A sandbox compares real paths.
	state, err := filepath.EvalSymlinks(h.stateDir)
	if err != nil {
		return nil, nil, err
	}
	if state, err = filepath.Abs(state); err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		// The database has companions, such as its log and its backups.
		if name := entry.Name(); strings.HasPrefix(name, "state.sqlite") {
			deny = append(deny, filepath.Join(state, name))
		}
	}
	deny = append(deny, client.OperatorTokenPath(state), filepath.Join(state, "tokens"), filepath.Join(state, "mail"), filepath.Join(state, "webhooks"), filepath.Join(state, "deliveries"))
	for _, name := range []string{"artifacts", "workspaces"} {
		deny = append(deny, filepath.Join(state, name))
		allow = append(allow, filepath.Join(state, name, taskID))
	}
	return deny, allow, nil
}
