//go:build unix

// Package git implements workspaces.Workspace with one Git repository per task.
package git

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

var _ workspaces.Workspace = (*Workspace)(nil)

const (
	maxEvidence = 4 << 20
	gitTimeout  = 30 * time.Second
	// termGrace is how long git may take to exit after SIGTERM before its
	// process group is killed.
	termGrace = 5 * time.Second
)

// Workspace gives each task a Git repository of its own and captures diff
// evidence. The files of a workspace belong to its task, and so does its .git:
// an agent can rewrite both, so no method here opens that .git once the
// workspace exists. See view.
type Workspace struct {
	// PushTimeout bounds Push. Zero means two minutes.
	PushTimeout time.Duration
}

// New returns a Git-backed workspace adapter.
func New() *Workspace { return &Workspace{} }

// Ensure creates the workspace at path from commit, or from the tip of branch
// when commit is empty. An empty branch is the one the project has checked out.
func (w *Workspace) Ensure(ctx context.Context, project, path, branch, commit string) (string, error) {
	return w.ensure(ctx, project, path, branch, commit, "")
}

// EnsureWork is Ensure for a workspace that starts with work: its files are
// those of the last commit, and its changes are the ones since the first.
func (w *Workspace) EnsureWork(ctx context.Context, project, path, branch string, work workspaces.Work) (string, error) {
	return w.ensure(ctx, project, path, branch, work.Start, work.Head)
}

func (*Workspace) ensure(ctx context.Context, project, path, branch, commit, head string) (string, error) {
	// Git would only say that it cannot run in a folder that does not exist.
	if _, err := os.Stat(project); errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("the project folder is not there: %s", project)
	}
	if _, err := os.Stat(path); err == nil {
		// Nothing uses the workspace between two attempts: a lock there is of a
		// git that was killed, and it would stop every other one. The agent may
		// have put a link to another repository there, whose lock is in use.
		if root, err := os.OpenRoot(path); err == nil {
			_ = root.Remove(filepath.Join(".git", "index.lock"))
			_ = root.Close()
		}
		return "", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	if branch == "" {
		// A detached HEAD has no branch: symbolic-ref then exits with status 1.
		head, err := run(ctx, project, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil && exitCode(err) != 1 {
			return "", explainStart(ctx, project, "HEAD", "", err)
		}
		branch = strings.TrimSpace(string(head))
	}
	start := "HEAD"
	switch {
	case commit != "":
		start = commit
	case branch != "":
		start = branchRef(branch)
	}
	if err := create(ctx, project, path, start, branch, head); err != nil {
		return branch, explainStart(ctx, project, start, branch, err)
	}
	return branch, nil
}

// explainStart replaces cause, the error of a workspace that could not be
// created, when the project has nothing to start from.
func explainStart(ctx context.Context, project, start, branch string, cause error) error {
	missing := func(rev string) bool {
		_, err := run(ctx, project, nil, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
		return exitCode(err) == 1
	}
	if _, err := os.ReadDir(project); errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("the daemon is not allowed to read the project folder: %s", project)
	}
	// Git fails with the same status for any other reason, so its words decide.
	if _, err := run(ctx, project, []string{"LC_ALL=C"}, "rev-parse", "--git-dir"); err != nil && strings.Contains(err.Error(), "not a git repository") {
		return fmt.Errorf("the project folder is not a Git repository: %s", project)
	}
	switch {
	case !missing(start):
		return cause
	case missing("HEAD"):
		return errors.New("the project has no commit yet; make the first one")
	case branch != "" && start == branchRef(branch):
		return fmt.Errorf("the project has no branch %s", branch)
	}
	return cause
}

// Remove deletes the workspace at path and the project ref that kept its
// starting commit.
func (*Workspace) Remove(ctx context.Context, project, path string) error {
	if missing(path) && missing(partial(path)) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	repo, _, err := openRepository(ctx, project)
	if err != nil {
		return err
	}
	ctx, unlock, err := repo.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	// The ref goes first: while it exists, so do files that lead back here.
	for _, ref := range []string{pinRef(path), workRef(path)} {
		if err := repo.setPrivateRef(ctx, project, ref, ""); err != nil {
			return err
		}
	}
	linked, err := linkedWorktree(ctx, project, path)
	if err != nil {
		return err
	}
	if linked {
		if _, err := run(ctx, project, nil, "worktree", "remove", "--force", path); err != nil {
			return err
		}
	}
	return errors.Join(os.RemoveAll(path), os.RemoveAll(partial(path)))
}

// HasCommit reports whether the project still has commit.
func (*Workspace) HasCommit(ctx context.Context, project, commit string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	_, err := run(ctx, project, nil, "rev-parse", "--quiet", "--verify", "--end-of-options", commit+"^{commit}")
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

// Base returns the recorded base commit. The first call records the commit
// that the workspace was created from.
func (*Workspace) Base(ctx context.Context, project, path, artifacts string) (string, error) {
	file := filepath.Join(artifacts, "base")
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		gitCtx, cancel := context.WithTimeout(ctx, gitTimeout)
		defer cancel()
		if data, err = run(gitCtx, project, nil, "rev-parse", "--verify", pinRef(path)); err == nil {
			if err = os.MkdirAll(artifacts, 0o700); err == nil {
				err = writeAtomic(file, data)
			}
		}
	}
	if err != nil {
		return "", fmt.Errorf("read workspace base commit: %w", err)
	}
	base := strings.TrimSpace(string(data))
	if raw, err := hex.DecodeString(base); err != nil || (len(raw) != 20 && len(raw) != 32) {
		return "", errors.New("invalid workspace base commit")
	}
	return base, nil
}

// Evidence returns the patch from base to the workspace, untracked files
// included. Its format does not depend on the project's diff or color settings.
// A patch that is too large with its binary files names them by their hashes
// instead of holding them, so it still tells any two contents apart.
func (*Workspace) Evidence(ctx context.Context, project, path, artifacts, base string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	v, cleanup, err := stage(ctx, project, path, artifacts, base, "LC_ALL=C")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	return v.patch(ctx, "--cached", base)
}

// patch returns the diff that revs select, in the format of Evidence.
func (v view) patch(ctx context.Context, revs ...string) ([]byte, error) {
	patch := func(binary string) ([]byte, error) {
		args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--find-renames", "--src-prefix=a/", "--dst-prefix=b/", binary}, revs...)
		return v.run(ctx, append(args, "--", ".", ":(exclude).agents/skills", ":(exclude).agents/skills/**")...)
	}
	diff, err := patch("--binary")
	if errors.Is(err, workspaces.ErrTooLarge) {
		return patch("--full-index")
	}
	return diff, err
}

// ChangedPaths lists paths that differ from base using the evidence index.
// It returns an error if ignored files could make the inventory incomplete.
func (*Workspace) ChangedPaths(ctx context.Context, project, path, artifacts, base string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	v, cleanup, err := stage(ctx, project, path, artifacts, base)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	// Tests can read ignored files such as go.work, generated sources, or
	// fixtures. Keeping them out of the evidence index must not hide them here.
	ignored, err := v.run(ctx, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, err
	}
	if len(ignored) != 0 {
		return nil, errors.New("workspace contains ignored files")
	}
	args := []string{"-z", "--no-renames", base, "--", ".", ":(exclude).agents/skills", ":(exclude).agents/skills/**"}
	names, err := v.run(ctx, append([]string{"diff", "--cached", "--name-only"}, args...)...)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	// Check both sides so a deleted symlink or a file that replaced one
	// cannot be mistaken for an ordinary Go source change.
	modes, err := v.run(ctx, append([]string{"diff", "--cached", "--raw"}, args...)...)
	if err != nil {
		return nil, err
	}
	records := strings.Split(strings.TrimSuffix(string(modes), "\x00"), "\x00")
	paths := strings.Split(strings.TrimSuffix(string(names), "\x00"), "\x00")
	if len(records) != 2*len(paths) {
		return nil, errors.New("incomplete Git change metadata")
	}
	for i, name := range paths {
		fields := strings.Fields(records[2*i])
		if len(fields) != 5 || records[2*i+1] != name ||
			!regularGitMode(strings.TrimPrefix(fields[0], ":")) || !regularGitMode(fields[1]) {
			return nil, errors.New("workspace contains a non-regular change")
		}
	}
	return paths, nil
}

func regularGitMode(mode string) bool {
	return mode == "000000" || mode == "100644" || mode == "100755"
}

// Deliver commits the same content staged for evidence and creates a local
// branch for it. Commits that an agent made in the workspace stay there.
func (*Workspace) Deliver(ctx context.Context, project, path, artifacts, base, branch, message string) (name, commit string, err error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	tree, changed, err := writeTree(ctx, project, path, artifacts, base)
	if err != nil {
		return "", "", err
	}
	if !changed {
		return "", "", workspaces.ErrNoChanges
	}
	return publish(ctx, project, tree, base, branch, message)
}

// RecoverCommit records the current workspace content on a new branch, also
// when nothing changed. Like PartialWork, it leaves out what a read-only step
// may have written.
func (w *Workspace) RecoverCommit(ctx context.Context, project, path, artifacts, branch string) (name, commit string, err error) {
	base, err := w.Base(ctx, project, path, artifacts)
	if err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	tree, _, err := readOnlyTree(artifacts)
	if err == nil && tree == "" {
		tree, _, err = writeTree(ctx, project, path, artifacts, base)
	}
	if err != nil {
		return "", "", err
	}
	return publish(ctx, project, tree, base, branch, "goworker: recover "+strings.TrimPrefix(branch, "goworker/"))
}

// HasChanges reports whether the workspace content differs from its base,
// untracked files included.
func (w *Workspace) HasChanges(ctx context.Context, project, path, artifacts string) (bool, error) {
	base, err := w.Base(ctx, project, path, artifacts)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	_, changed, err := writeTree(ctx, project, path, artifacts, base)
	return changed, err
}

// writeTree stores the workspace content in the project as a tree and reports
// whether it differs from base and from the work that it started with, if any.
func writeTree(ctx context.Context, project, path, artifacts, base string) (tree string, changed bool, err error) {
	v, cleanup, err := stage(ctx, project, path, artifacts, base)
	if err != nil {
		return "", false, err
	}
	defer cleanup()
	out, err := v.run(ctx, "write-tree")
	if err != nil {
		return "", false, err
	}
	baseTree, err := v.run(ctx, "rev-parse", base+"^{tree}")
	if err != nil || bytes.Equal(out, baseTree) {
		return strings.TrimSpace(string(out)), false, err
	}
	workTree, err := v.run(ctx, "rev-parse", "--quiet", "--verify", workRef(path)+"^{tree}")
	if exitCode(err) == 1 {
		err = nil
	}
	return strings.TrimSpace(string(out)), !bytes.Equal(out, workTree), err
}

// publish commits tree on top of base and creates branch for it. When the
// project already has a branch of that name with other content, it takes the
// next free name: branch-2, branch-3, and so on. It never moves a branch.
func publish(ctx context.Context, project, tree, base, branch, message string) (name, commit string, err error) {
	checked, err := run(ctx, project, nil, "check-ref-format", "--branch", branch)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSuffix(string(checked), "\n") != branch {
		return "", "", fmt.Errorf("expected a literal branch name: %q", branch)
	}
	if commit, err = commitTree(ctx, project, tree, message, base); err != nil {
		return "", "", err
	}
	name = branch
	for n := 2; ; n++ {
		// An empty old value makes concurrent branch creation fail without moving the ref.
		_, err := run(ctx, project, nil, "update-ref", "--no-deref", branchRef(name), commit, "")
		if err == nil {
			return name, commit, nil
		}
		// A name is taken by its branch, or by a branch below it.
		taken, listErr := run(ctx, project, nil, "for-each-ref", "--count=1",
			"--format=%(refname)%00%(objectname)%00%(tree)%00%(parent)%00%(contents)", branchRef(name))
		if listErr != nil || len(taken) == 0 {
			return "", "", errors.Join(err, listErr)
		}
		// An earlier try of this same delivery may have stopped after this point.
		fields := strings.SplitN(string(taken), "\x00", 5)
		if len(fields) == 5 && fields[0] == branchRef(name) && fields[2] == tree && fields[3] == base &&
			strings.TrimSpace(fields[4]) == strings.TrimSpace(message) {
			return name, fields[1], nil
		}
		name = fmt.Sprintf("%s-%d", branch, n)
	}
}

// commitTree commits tree with the project's Git identity, or the service
// identity when the project configures none.
func commitTree(ctx context.Context, project, tree, message string, parents ...string) (string, error) {
	// The project's identity counts only when both fields are configured.
	var identity []string
	for _, key := range []string{"user.name", "user.email"} {
		value, err := run(ctx, project, nil, "config", "--get", key)
		if err != nil && exitCode(err) != 1 {
			return "", err
		}
		if strings.TrimSpace(string(value)) == "" {
			identity = []string{"GIT_AUTHOR_NAME=goworker", "GIT_AUTHOR_EMAIL=goworker@localhost",
				"GIT_COMMITTER_NAME=goworker", "GIT_COMMITTER_EMAIL=goworker@localhost"}
		}
	}
	args := []string{"commit-tree", tree, "--no-gpg-sign", "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	commit, err := run(ctx, project, identity, args...)
	return strings.TrimSpace(string(commit)), err
}

// stage returns a view of the workspace whose temporary index holds its
// content, and a function that deletes that index. env is added to the
// environment of every git of that view.
func stage(ctx context.Context, project, path, artifacts, base string, env ...string) (view, func(), error) {
	dir, err := os.MkdirTemp(artifacts, ".git-index-")
	if err != nil {
		return view{}, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	v, err := newView(ctx, project, path, filepath.Join(dir, "index"))
	if err == nil {
		v.env = append(v.env, env...)
		err = v.addContent(ctx, base)
	}
	if err != nil {
		cleanup()
		return view{}, nil, err
	}
	return v, cleanup, nil
}

// addContent fills the index with the content of the workspace. Evidence and
// delivery share it, so their trees agree.
func (v view) addContent(ctx context.Context, base string) error {
	if _, err := v.run(ctx, "read-tree", base); err != nil {
		return err
	}
	if err := v.forgetSubmodules(ctx); err != nil {
		return err
	}
	if _, err := v.run(ctx, "add", "--all", "--", "."); err != nil {
		return err
	}
	// Restore the skill path in the temporary index even if it was tracked.
	_, err := v.run(ctx, "reset", "-q", base, "--", ".agents/skills")
	return err
}

// boundedBuffer keeps at most maxEvidence bytes. It wraps the buffer in a
// field so io.Copy cannot bypass Write through a promoted ReadFrom.
type boundedBuffer struct {
	buf      bytes.Buffer
	exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	limit := min(maxEvidence-b.buf.Len(), len(p))
	if limit < len(p) {
		b.exceeded = true
	}
	_, _ = b.buf.Write(p[:limit])
	return len(p), nil
}

// run executes git in dir with the process package's allowlisted environment
// plus env (so no command sees the daemon's secrets or ambient GIT_* variables)
// and returns bounded stdout, also on failure: some commands report their
// result with a non-zero exit status. No Git hook runs. Git leads its
// own process group: on cancellation or timeout the group gets SIGTERM, then
// SIGKILL after termGrace, and stragglers are killed once git exits.
func run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	var stdout boundedBuffer
	err := runTo(ctx, &stdout, dir, env, args...)
	if err == nil && stdout.exceeded {
		return nil, workspaces.ErrTooLarge
	}
	return stdout.buf.Bytes(), err
}

// runTo is run with another destination for stdout.
func runTo(ctx context.Context, stdout io.Writer, dir string, env []string, args ...string) error {
	var stderr boundedBuffer
	// A relative core.hooksPath of the project would name files of the workspace.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(process.Environ(), env...)
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = termGrace
	if lock, ok := ctx.Value(lockKey{}).(*os.File); ok {
		cmd.ExtraFiles = []*os.File{lock}
	}
	if err := cmd.Start(); err != nil {
		// Without the folder, the error of the system names git as missing.
		if _, statErr := os.Stat(dir); statErr != nil {
			err = statErr
		}
		return fmt.Errorf("git %s: %w", args[0], err)
	}
	pgid := cmd.Process.Pid
	err := cmd.Wait()
	// Sweep group members (for example background filter children) that outlived git.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	if err != nil {
		message := strings.TrimSpace(stderr.buf.String())
		// Git reports a full disk only in its message, in one of these two forms.
		if strings.Contains(message, "No space left on device") || strings.Contains(message, "Out of diskspace") {
			err = fmt.Errorf("%w: %w", syscall.ENOSPC, err)
		}
		return fmt.Errorf("git %s: %w: %s", args[0], err, message)
	}
	return nil
}

// exitCode returns the exit status err reports, or -1 when git did not exit
// on its own.
func exitCode(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	return -1
}

func writeAtomic(path string, data []byte) error {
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
