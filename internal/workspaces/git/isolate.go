//go:build unix

package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// repository locates the repository of a project.
type repository struct {
	dir    string // $GIT_DIR of the project, its own one for a linked worktree
	common string // the directory that holds objects and refs
	format string // object format
}

// openRepository locates the repository of project and resolves revs, which must exist.
func openRepository(ctx context.Context, project string, revs ...string) (repository, []string, error) {
	args := []string{"rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--show-object-format"}
	out, err := run(ctx, project, nil, append(args, revs...)...)
	if err != nil {
		return repository{}, nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 3+len(revs) {
		return repository{}, nil, fmt.Errorf("unexpected repository paths of %s", project)
	}
	return repository{lines[0], lines[1], lines[2]}, lines[3:], nil
}

// lockKey is the context key of the file that holds the lock of a project.
type lockKey struct{}

// lock waits until nothing else changes the private refs or the workspaces of
// the project. Every git that runs with the context it returns holds the lock
// too: after a daemon is killed, the next one waits here for the git that is
// still running. Where the file system has no locks, it does not wait.
func (r repository) lock(ctx context.Context) (context.Context, func(), error) {
	file, err := os.Open(r.common)
	if err != nil {
		return nil, nil, err
	}
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, nil, errors.Join(fmt.Errorf("wait for another git of goworker in %s: %w", r.common, ctx.Err()), file.Close())
		case <-time.After(20 * time.Millisecond):
		}
	}
	return context.WithValue(ctx, lockKey{}, file), func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}

// setPrivateRef points a private ref at commit, or deletes it without one. The
// caller holds the lock. Only the daemon writes these refs, and only with the
// lock, so a lock file of Git there is of a git that was killed.
func (r repository) setPrivateRef(ctx context.Context, project, ref, commit string) error {
	if err := os.Remove(filepath.Join(r.common, ref+".lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	args := []string{"update-ref", "--no-deref", ref, commit}
	if commit == "" {
		args = []string{"update-ref", "--no-deref", "-d", ref}
	}
	_, err := run(ctx, project, nil, args...)
	return err
}

// view runs git on the files of a workspace through the repository of its
// project. The workspace's own .git is untrusted and never opened: no
// configuration, hook, ref, attribute, exclude, or alternate in it reaches the
// daemon, and Git never adds a path named .git.
type view struct {
	path string
	env  []string
}

// viewConfig replaces project settings that belong to the user's checkout, or
// that would make git start a program inside the workspace.
var viewConfig = []string{
	"core.fsmonitor=false",
	"core.untrackedCache=false",
	"core.splitIndex=false",
	"core.sparseCheckout=false",
	"submodule.recurse=false",
}

func newView(ctx context.Context, project, path, index string) (view, error) {
	repo, _, err := openRepository(ctx, project)
	if err != nil {
		return view{}, err
	}
	return repo.view(path, index), nil
}

func (r repository) view(path, index string) view {
	env := []string{"GIT_DIR=" + r.dir, "GIT_WORK_TREE=" + path, "GIT_INDEX_FILE=" + index,
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(viewConfig))}
	for i, setting := range viewConfig {
		key, value, _ := strings.Cut(setting, "=")
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, value))
	}
	return view{path, env}
}

func (v view) run(ctx context.Context, args ...string) ([]byte, error) {
	return run(ctx, v.path, v.env, args...)
}

// forgetSubmodules removes from the index the submodules that hold a repository
// in the workspace. Git runs "git status" inside a submodule it knows, which
// obeys the configuration found there; for one it does not know, it only reads
// the checked out commit, which gives the same index entry.
func (v view) forgetSubmodules(ctx context.Context) error {
	var links submodules
	if err := runTo(ctx, &links, v.path, v.env, "ls-files", "--stage", "-z"); err != nil {
		return err
	}
	args := []string{"update-index", "--force-remove", "--"}
	for _, path := range links.paths {
		if !missing(filepath.Join(v.path, path, ".git")) {
			args = append(args, path)
		}
	}
	if len(args) == 3 {
		return nil
	}
	_, err := v.run(ctx, args...)
	return err
}

// submodules collects the paths of the submodules in the output of
// "git ls-files --stage -z", which has no size limit of its own.
type submodules struct {
	paths []string
	rest  []byte
}

func (s *submodules) Write(p []byte) (int, error) {
	s.rest = append(s.rest, p...)
	for {
		entry, rest, ok := bytes.Cut(s.rest, []byte{0})
		if !ok {
			return len(p), nil
		}
		if _, path, ok := bytes.Cut(entry, []byte("\t")); ok && bytes.HasPrefix(entry, []byte("160000 ")) {
			s.paths = append(s.paths, string(path))
		}
		s.rest = rest
	}
}

// partial names the directory where the workspace at path is prepared.
func partial(path string) string { return path + ".new" }

// pinRef names the project ref that keeps the starting commit of the workspace
// at path. The workspace borrows the project's objects, so git must not prune
// them while it exists. The hash tells state directories apart.
func pinRef(path string) string {
	sum := sha256.Sum256([]byte(path))
	return "refs/goworker/" + filepath.Base(path) + "-" + hex.EncodeToString(sum[:6])
}

// workRef names the project ref that keeps the work that the workspace at path
// started with.
func workRef(path string) string { return pinRef(path) + "-work" }

// create makes a repository at path with the files of the commit start names
// and a detached HEAD there. It reads the project's objects in place and has no
// remote, hook, or project setting that runs a program. Of the project's
// branches it has a copy of branch, unless that is empty. With head, the files are those of
// that commit, as changes that are not committed. The workspace appears
// at path only when it is complete.
func create(ctx context.Context, project, path, start, branch, head string) error {
	revs := []string{start + "^{commit}"}
	if branch != "" {
		revs = append(revs, branchRef(branch))
	}
	repo, revs, err := openRepository(ctx, project, revs...)
	if err != nil {
		return err
	}
	ctx, unlock, err := repo.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	commit := revs[0]
	parent, dir := filepath.Dir(path), partial(path)
	if err := errors.Join(os.MkdirAll(parent, 0o700), os.RemoveAll(dir)); err != nil {
		return err
	}
	if _, err := run(ctx, parent, []string{"GIT_DEFAULT_REF_FORMAT=files"}, "init", "--quiet", "--template=", "--object-format="+repo.format, dir); err != nil {
		return err
	}
	if err := repo.setPrivateRef(ctx, project, pinRef(path), commit); err != nil {
		return err
	}
	if head != "" {
		if err := repo.setPrivateRef(ctx, project, workRef(path), head); err != nil {
			return err
		}
	}
	gitDir := filepath.Join(dir, ".git")
	files := map[string][]byte{
		"HEAD":                    []byte(commit + "\n"),
		"objects/info/alternates": []byte(filepath.Join(repo.common, "objects") + "\n"),
	}
	exclude, err := os.ReadFile(filepath.Join(repo.common, "info", "exclude"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Skills that an adapter installs for a step are not the task's work.
	files["info/exclude"] = append(exclude, "\n/.agents/skills/\n"...)
	if shallow, err := os.ReadFile(filepath.Join(repo.common, "shallow")); err == nil {
		files["shallow"] = shallow
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Tags only serve commands such as git describe, so a failure to list them
	// is no reason to refuse the task.
	refs, err := run(ctx, project, nil, "for-each-ref", "--merged="+commit, "--format=%(objectname) %(refname)", "refs/tags")
	if err != nil {
		refs = nil
	}
	if branch != "" {
		// The project check may compare the work with this branch.
		refs = fmt.Appendf(refs, "%s %s\n", revs[1], branchRef(branch))
	}
	files["packed-refs"] = refs
	tree := commit
	if head != "" {
		diff, err := run(ctx, project, nil, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--find-renames", "--src-prefix=a/", "--dst-prefix=b/", commit, head)
		if err != nil {
			return err
		}
		tree, files[filepath.Base(workspaces.WorkDiffFile)] = head, diff
	}
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o700); err != nil {
		return err
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(gitDir, name), data, 0o600); err != nil {
			return err
		}
	}
	if err := copySettings(ctx, project, gitDir); err != nil {
		return err
	}
	if _, err := repo.view(dir, filepath.Join(gitDir, "index")).run(ctx, "read-tree", "--reset", "-u", tree); err != nil {
		return err
	}
	return os.Rename(dir, path)
}

// configValue quotes a value for a Git configuration file.
var configValue = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// copySettings gives the workspace the project's own settings for identity and
// line endings, so an agent can commit there and sees the diffs a user would.
func copySettings(ctx context.Context, project, gitDir string) error {
	out, err := run(ctx, project, nil, "config", "--local", "-z", "--get-regexp", `^(user\.(name|email)|core\.(autocrlf|eol))$`)
	if err != nil && exitCode(err) != 1 {
		return err
	}
	file := filepath.Join(gitDir, "config")
	config, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		key, value, ok := strings.Cut(entry, "\n")
		if !ok {
			continue
		}
		section, name, _ := strings.Cut(key, ".")
		config = fmt.Appendf(config, "[%s]\n\t%s = \"%s\"\n", section, name, configValue.Replace(value))
	}
	return os.WriteFile(file, config, 0o600)
}

// linkedWorktree reports whether path is a linked worktree of project, as the
// workspaces of earlier versions were.
func linkedWorktree(ctx context.Context, project, path string) (bool, error) {
	out, err := run(ctx, project, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, nil
	}
	return slices.Contains(strings.Split(string(out), "\x00"), "worktree "+resolved), nil
}
