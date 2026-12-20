package hub

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// relState converts an absolute path inside the hub's state directory into a
// slash-separated path relative to the state directory. Paths outside the state
// directory (or equal to it) are refused.
func (s *Hub) relState(abs string) (string, error) {
	if s.stateDir == "" {
		return "", errors.New("state directory is not set")
	}
	if abs == "" {
		return "", errors.New("state path is empty")
	}
	base, err := filepath.Abs(s.stateDir)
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
func (s *Hub) absState(rel string) (string, error) {
	if s.stateDir == "" {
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
	base, err := filepath.Abs(s.stateDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.FromSlash(cleaned)), nil
}
