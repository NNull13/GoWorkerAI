// Package statedir names the files that the hub keeps in its state directory, and
// reads and writes them without following what an agent could plant there.
package statedir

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

// The parts of the state directory.
const (
	artifacts  = "artifacts"
	workspaces = "workspaces"
	deliveries = "deliveries"
	tokens     = "tokens"
	mail       = "mail"
	webhooks   = "webhooks"
	secrets    = "secrets"
	tools      = "tools"
	// BuildCacheDir holds what is compiled for each project: one folder for the
	// commands of its agents and another for the checks of the daemon.
	BuildCacheDir = "build-cache"
)

// PartialWork names the artifact that holds the work of a failed task, which can
// be the only copy of it.
const PartialWork = "partial-work.diff"

// SetupLog names the log of the setup command. A dot at the start keeps it apart
// from the steps, whose IDs begin with a letter or a digit.
const SetupLog = ".setup"

// checkCache starts the name of the build cache of the checks. A dot keeps it
// apart from the projects, whose IDs begin with a letter or a digit.
const checkCache = ".checks-"

// Dir is a state directory. An empty Root keeps no files.
type Dir struct {
	Root string
	// Artifacts holds what the steps of each task leave.
	Artifacts string
}

// New returns the state directory at root. artifactsDir replaces the directory
// of the artifacts when it is not empty.
func New(root, artifactsDir string) Dir {
	if artifactsDir == "" {
		artifactsDir = filepath.Join(root, artifacts)
	}
	return Dir{Root: root, Artifacts: artifactsDir}
}

// TaskArtifacts is where the steps of a task leave their logs and changes.
func (d Dir) TaskArtifacts(taskID string) string { return filepath.Join(d.Artifacts, taskID) }

// Workspaces holds the workspace of each unfinished task.
func (d Dir) Workspaces() string { return filepath.Join(d.Root, workspaces) }

// Workspace is the directory where the agents of a task work.
func (d Dir) Workspace(taskID string) string { return filepath.Join(d.Root, workspaces, taskID) }

// Delivery is where the work of a task is merged and checked before it lands.
func (d Dir) Delivery(taskID string) string { return filepath.Join(d.Root, deliveries, taskID) }

// Tokens holds the access tokens made for programs.
func (d Dir) Tokens() string { return filepath.Join(d.Root, tokens) }

// MailPasswords holds the password of each mailbox.
func (d Dir) MailPasswords() string { return filepath.Join(d.Root, mail) }

// Secrets holds what the tools of the agents sign in with.
func (d Dir) Secrets() string { return filepath.Join(d.Root, secrets) }

// Tools holds what the daemon builds from the tools made of code, and their drafts.
func (d Dir) Tools() string { return filepath.Join(d.Root, tools) }

// WebhookKeys holds the key of each webhook trigger.
func (d Dir) WebhookKeys() string { return filepath.Join(d.Root, webhooks) }

// BuildCache makes the directory where the agents of a project keep what their
// commands compile, and returns its real path, which is what a sandbox compares.
// Agents write it, so the checks of the daemon must never read it.
func (d Dir) BuildCache(projectID string) (string, error) {
	return d.buildCache(projectID)
}

// CheckCacheName is the name that the build cache of the checks of a project has
// in BuildCacheDir.
func CheckCacheName(projectID string) string { return checkCache + projectID }

// CheckCache is BuildCache for the checks of the daemon. No agent may write it.
func (d Dir) CheckCache(projectID string) (string, error) {
	return d.buildCache(CheckCacheName(projectID))
}

func (d Dir) buildCache(name string) (string, error) {
	dir := filepath.Join(d.Root, BuildCacheDir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if info, err := os.Lstat(dir); err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", fmt.Errorf("build cache %s is a link", dir)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return filepath.Abs(dir)
}

// Relative converts an absolute path inside the state directory into a
// slash-separated path relative to the state directory. Paths outside the state
// directory (or equal to it) are refused.
func (d Dir) Relative(abs string) (string, error) {
	if d.Root == "" {
		return "", errors.New("state directory is not set")
	}
	if abs == "" {
		return "", errors.New("state path is empty")
	}
	base, err := filepath.Abs(d.Root)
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

// Absolute resolves a slash-separated path relative to the state
// directory back to an absolute filesystem path. Empty paths, absolute paths,
// and any path containing a ".." segment are refused.
func (d Dir) Absolute(rel string) (string, error) {
	if d.Root == "" {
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
	base, err := filepath.Abs(d.Root)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, filepath.FromSlash(cleaned)), nil
}

// Private returns the parts of the state directory that the agents of a
// task must not read: the operator's credentials, the keys and the code of the
// tools, the database, and the artifacts and workspaces of every task except its own.
func (d Dir) Private(taskID string) (deny, allow []string, err error) {
	// A sandbox compares real paths.
	state, err := filepath.EvalSymlinks(d.Root)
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
	deny = append(deny, client.OperatorTokenPath(state), filepath.Join(state, tokens), filepath.Join(state, mail), filepath.Join(state, webhooks), filepath.Join(state, deliveries),
		filepath.Join(state, secrets), filepath.Join(state, tools))
	for _, name := range []string{artifacts, workspaces} {
		deny = append(deny, filepath.Join(state, name))
		allow = append(allow, filepath.Join(state, name, taskID))
	}
	return deny, allow, nil
}
