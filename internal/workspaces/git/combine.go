//go:build unix

package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

const (
	// privateRefs is where the project keeps the refs that are not the user's.
	privateRefs = "refs/goworker/"
	// noObject is the mode of the side of a change that has no file.
	noObject      = "000000"
	submoduleMode = "160000"
	// combineTimeout bounds the reading and merging of works, which takes
	// several git commands for each of them.
	combineTimeout = landTimeout
)

// Snapshot commits the current content of the workspace to the project, on top
// of base, and returns the commit. The content is that of Evidence: untracked
// files are in it, ignored ones are not. Nothing else changes, neither in the
// workspace nor in the checkout and branches of the project. ref, a name under
// refs/goworker/, keeps the commit until DropSnapshot. If ref already has a
// snapshot of the same content, Snapshot returns that one.
func (*Workspace) Snapshot(ctx context.Context, project, path, artifacts, base, ref string) (commit string, err error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	// Better to know before the branches work than when they are joined.
	if err := checkAttrSource(ctx, project); err != nil {
		return "", err
	}
	if err := checkPrivateRef(ctx, project, ref); err != nil {
		return "", err
	}
	tree, _, err := writeTree(ctx, project, path, artifacts, base)
	if err != nil {
		return "", err
	}
	kept, err := run(ctx, project, nil, "for-each-ref", "--format=%(refname) %(tree) %(parent) %(objectname)", ref)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(kept)) {
		if commit, ok := strings.CutPrefix(line, ref+" "+tree+" "+base+" "); ok {
			return strings.TrimSpace(commit), nil
		}
	}
	if commit, err = commitTree(ctx, project, tree, "goworker: snapshot", base); err != nil {
		return "", err
	}
	return commit, changePrivateRef(ctx, project, ref, commit)
}

// DropSnapshot deletes the ref of a snapshot, so that git may prune its commit.
// It is a no-op when the project does not have ref.
func (*Workspace) DropSnapshot(ctx context.Context, project, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	if err := checkPrivateRef(ctx, project, ref); err != nil {
		return err
	}
	return changePrivateRef(ctx, project, ref, "")
}

func changePrivateRef(ctx context.Context, project, ref, commit string) error {
	repo, _, err := openRepository(ctx, project)
	if err != nil {
		return err
	}
	ctx, unlock, err := repo.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return repo.setPrivateRef(ctx, project, ref, commit)
}

func checkPrivateRef(ctx context.Context, project, ref string) error {
	if !strings.HasPrefix(ref, privateRefs) {
		return fmt.Errorf("%q is not a ref under %s", ref, privateRefs)
	}
	if _, err := run(ctx, project, nil, "check-ref-format", ref); err != nil {
		return fmt.Errorf("invalid ref %q: %w", ref, err)
	}
	return nil
}

// Combine brings the changes of works, in that order, to the workspace that
// they started from: the Start of all of them is one Snapshot of it. It merges
// everything on Git objects first, and only then changes the files.
//
// Works that do not fit together return a *workspaces.WorkConflictError, and a
// workspace with other changes returns workspaces.ErrDiverged. Neither changes
// a file. After a Combine that was cut, or whose result was lost, the same call
// finishes the job: each work is applied once. Nothing else may use the
// workspace during the call.
func (*Workspace) Combine(ctx context.Context, project, path, artifacts, base string, works []workspaces.Work) error {
	if len(works) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, combineTimeout)
	defer cancel()
	if err := checkAttrSource(ctx, project); err != nil {
		return err
	}
	c, err := planCombination(ctx, project, path, artifacts, base, works)
	if err != nil {
		return err
	}
	defer c.close()
	if !c.done {
		// From here on a cancellation comes too late: stopping between two files
		// would only leave the rest to the next call.
		if err := errors.Join(ctx.Err(), c.mark(applying)); err != nil {
			return err
		}
		if err := c.apply(c.changes); err != nil {
			return fmt.Errorf("change the workspace: %w", err)
		}
	}
	return c.mark(applied)
}

// planCombination does all of Combine that can fail because of the works or the
// workspace. It changes no file of the workspace.
func planCombination(ctx context.Context, project, path, artifacts, base string, works []workspaces.Work) (*combination, error) {
	start := works[0].Start
	for i, work := range works {
		if work.Start != start {
			return nil, fmt.Errorf("work %d does not start where work 0 does", i)
		}
		if ok, err := isAncestor(ctx, project, start, work.Head); err != nil {
			return nil, err
		} else if !ok {
			return nil, fmt.Errorf("work %d does not contain the commit where it starts", i)
		}
	}
	result, err := mergeWorks(ctx, project, base, works)
	if err != nil {
		return nil, err
	}
	changes, err := treeChanges(ctx, project, start, result)
	if err != nil {
		return nil, err
	}
	for _, ch := range changes {
		if ch.oldMode == submoduleMode || ch.newMode == submoduleMode {
			return nil, fmt.Errorf("the works change the submodule %s, which cannot be combined", ch.path)
		}
	}
	// Files leave first, to make room for a folder with the name of a file, or
	// the other way around.
	slices.SortStableFunc(changes, func(a, b change) int {
		switch {
		case a.leaves() == b.leaves():
			return 0
		case a.leaves():
			return -1
		default:
			return 1
		}
	})
	edits, err := workspaceEdits(ctx, project, path, artifacts, start)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	c := &combination{root: root, path: path, record: filepath.Join(artifacts, "combine"), id: start + " " + result, changes: changes}
	// The new files are written beside the workspace, so moving each is one step.
	if err = prepareFiles(ctx, project, path, start, result); err == nil {
		c.done, err = c.check(edits)
	}
	if err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// checkAttrSource fails when git is older than GIT_ATTR_SOURCE. That git would
// ignore it without a word, and the files of a task could then hide a conflict.
func checkAttrSource(ctx context.Context, dir string) error {
	out, err := run(ctx, dir, nil, "version")
	if err != nil {
		return err
	}
	return attrSourceSince(string(out))
}

func attrSourceSince(version string) error {
	version = strings.TrimPrefix(strings.TrimSpace(version), "git version ")
	var major, minor int
	if _, err := fmt.Sscanf(version, "%d.%d", &major, &minor); err != nil {
		return fmt.Errorf("unknown Git version %q", version)
	}
	if major < 2 || major == 2 && minor < 41 {
		return fmt.Errorf("branches at the same time need Git 2.41 or later, and this computer has %s: update Git and try again", version)
	}
	return nil
}

// mergeWorks merges works one after the other and returns the tree of the
// result.
func mergeWorks(ctx context.Context, project, base string, works []workspaces.Work) (string, error) {
	// How to merge a file is up to the project: the attributes are those of the
	// commit that the task started from, not the ones that a task wrote.
	env := []string{"GIT_ATTR_SOURCE=" + base}
	// merged[i] has the works before i. Its only parent is their start, which is
	// then what git compares both sides of each merge with.
	merged := []string{works[0].Start}
	tree := ""
	for i, work := range works {
		var err error
		tree, err = mergeTree(ctx, project, env, merged[i], work.Head)
		conflict, ok := errors.AsType[*workspaces.ConflictError](err)
		if ok {
			// The work that brings the conflict is the first one with which it shows.
			first := i - 1
			for j, before := range merged[1:i] {
				_, err := mergeTree(ctx, project, env, before, work.Head)
				if earlier, ok := errors.AsType[*workspaces.ConflictError](err); ok {
					first, conflict = j, earlier
					break
				} else if err != nil {
					return "", err
				}
			}
			return "", &workspaces.WorkConflictError{First: first, Second: i, Files: conflict.Files}
		}
		if err != nil {
			return "", err
		}
		commit, err := commitTree(ctx, project, tree, "goworker: combine", works[0].Start)
		if err != nil {
			return "", err
		}
		merged = append(merged, commit)
	}
	return tree, nil
}

// change is a path that differs between two trees. A side without the file has
// the mode noObject.
type change struct{ path, oldMode, newMode string }

func (c change) leaves() bool { return c.newMode == noObject }

// treeChanges lists the changes between two trees of the project, except those
// in the skills that an adapter installs, which are not the task's work.
func treeChanges(ctx context.Context, project, from, to string) ([]change, error) {
	var out bytes.Buffer
	if err := runTo(ctx, &out, project, nil, append([]string{"diff-tree", "-r"}, changeArgs(from, to)...)...); err != nil {
		return nil, err
	}
	return parseChanges(out.String())
}

func changeArgs(trees ...string) []string {
	return append(append([]string{"--raw", "-z", "--no-renames"}, trees...),
		"--", ":(top)", ":(top,exclude).agents/skills", ":(top,exclude).agents/skills/**")
}

// parseChanges reads the output of a git diff with --raw and -z.
func parseChanges(raw string) ([]change, error) {
	var changes []change
	for raw != "" {
		var fields, name string
		var ok bool
		fields, raw, _ = strings.Cut(raw, "\x00")
		name, raw, ok = strings.Cut(raw, "\x00")
		modes := strings.Fields(strings.TrimPrefix(fields, ":"))
		if !ok || len(modes) != 5 {
			return nil, errors.New("incomplete Git change metadata")
		}
		changes = append(changes, change{name, modes[0], modes[1]})
	}
	return changes, nil
}

// workspaceEdits lists what the workspace changes since start. It reads the
// files with the attributes of start, also when others already took their place.
func workspaceEdits(ctx context.Context, project, path, artifacts, start string) ([]change, error) {
	v, cleanup, err := stage(ctx, project, path, artifacts, start, "GIT_ATTR_SOURCE="+start)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	var out bytes.Buffer
	if err := runTo(ctx, &out, path, v.env, append([]string{"diff-index", "--cached"}, changeArgs(start)...)...); err != nil {
		return nil, err
	}
	return parseChanges(out.String())
}

// newFiles is the folder, inside partial, with the files that Combine will move
// to the workspace.
const newFiles = "files"

// prepareFiles writes the files of result that start does not have like that in
// a folder beside the workspace, and checks that git reads them back the same.
func prepareFiles(ctx context.Context, project, path, start, result string) error {
	dir := partial(path)
	files := filepath.Join(dir, newFiles)
	if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(files, 0o700)); err != nil {
		return err
	}
	written, err := newView(ctx, project, files, filepath.Join(dir, "index"))
	if err != nil {
		return err
	}
	// Git takes the missing files of start as unchanged, and writes the others.
	if _, err := written.run(ctx, "read-tree", start); err != nil {
		return err
	}
	if _, err := written.run(ctx, "read-tree", "-m", "-u", start, result); err != nil {
		return err
	}
	// A second index knows nothing of the files, so git has to read them.
	read, err := newView(ctx, project, files, filepath.Join(dir, "index-read"))
	if err != nil {
		return err
	}
	if _, err := read.run(ctx, "read-tree", result); err != nil {
		return err
	}
	if _, err := read.run(ctx, "add", "--ignore-removal", "--", "."); err != nil {
		return err
	}
	tree, err := read.run(ctx, "write-tree")
	if err == nil && strings.TrimSpace(string(tree)) != result {
		err = errors.New("the combined files do not read back as they were written")
	}
	return err
}

// The states of a combination in its record.
const (
	applying = "applying"
	applied  = "applied"
)

// combination is the move of a workspace from the content that its works
// started from to the combined one. While it happens, each file is either the
// old or the new one, never half of it, so a cut move can be told and finished.
type combination struct {
	root    *os.Root // the folder with the workspace and the prepared files
	path    string   // the workspace
	record  string   // the file that says how far the move got
	id      string   // what the record is about: both contents
	changes []change
	done    bool // the workspace already has the combined content
}

func (c *combination) close() {
	_ = c.root.Close()
	_ = os.RemoveAll(partial(c.path))
}

func (c *combination) mark(state string) error {
	return writeAtomic(c.record, []byte(state+" "+c.id+"\n"))
}

// recorded reports whether the record says that this combination is in state.
func (c *combination) recorded(state string) (bool, error) {
	data, err := os.ReadFile(c.record)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return string(data) == state+" "+c.id+"\n", err
}

// check reports whether the workspace, which has edits, already has the combined
// content. It fails unless applying the changes then loses nothing: every
// file must be as it was before the works or as they leave it.
func (c *combination) check(edits []change) (done bool, err error) {
	inProgress, err := c.recorded(applying)
	if err != nil {
		return false, err
	}
	finished, err := c.recorded(applied)
	if err != nil {
		return false, err
	}
	edited := make(map[string]bool, len(edits))
	for _, edit := range edits {
		edited[edit.path] = true
	}
	leaving := make(map[string]bool)
	ignores := false
	for _, ch := range c.changes {
		if ch.leaves() {
			leaving[ch.path] = true
		}
		ignores = ignores || filepath.Base(ch.path) == ".gitignore"
	}
	var foreign []string
	allOld, allNew := true, true
	for _, ch := range c.changes {
		present, blocked, err := c.look(ch.path, leaving)
		if err != nil {
			return false, err
		}
		isOld := !edited[ch.path] && present == (ch.oldMode != noObject)
		isNew := !present && ch.leaves()
		if present && !ch.leaves() {
			if isNew, err = c.same(ch.path); err != nil {
				return false, err
			}
		}
		blocked = blocked && !ch.leaves()
		if blocked || !isOld && !isNew {
			foreign = append(foreign, ch.path)
		}
		allOld, allNew = allOld && isOld, allNew && isNew
		delete(edited, ch.path)
	}
	for _, edit := range edits {
		// A new .gitignore may uncover files that were there all the time.
		uncovered := edit.oldMode == noObject && ignores && (inProgress || finished)
		if edited[edit.path] && !uncovered {
			foreign = append(foreign, edit.path)
		}
	}
	switch {
	case len(foreign) > 0:
		return false, fmt.Errorf("%w: %s", workspaces.ErrDiverged, firstNames(foreign))
	case allNew:
		return !allOld || len(c.changes) == 0, nil
	case allOld, inProgress, len(edits) == 0:
		return false, nil
	default:
		return false, fmt.Errorf("%w: it has only part of their changes", workspaces.ErrDiverged)
	}
}

// look reports whether the workspace has a file or a symbolic link at name, and
// whether something that is not leaving takes its place.
func (c *combination) look(name string, leaving map[string]bool) (present, blocked bool, err error) {
	for i, r := range name {
		if r != '/' {
			continue
		}
		info, err := c.root.Lstat(c.inWorkspace(name[:i]))
		if errors.Is(err, os.ErrNotExist) {
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		if !info.IsDir() {
			return false, !leaving[name[:i]], nil
		}
	}
	info, err := c.root.Lstat(c.inWorkspace(name))
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil || !info.IsDir() {
		return err == nil, false, err
	}
	err = fs.WalkDir(c.root.FS(), c.inWorkspace(name), func(file string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !leaving[strings.TrimPrefix(file, c.inWorkspace("")+"/")] {
			blocked = true
			return fs.SkipAll
		}
		return err
	})
	return false, blocked, err
}

func (c *combination) inWorkspace(name string) string {
	return filepath.Join(filepath.Base(c.path), name)
}

func (c *combination) prepared(name string) string {
	return filepath.Join(filepath.Base(partial(c.path)), newFiles, name)
}

// same reports whether the workspace already has the new file at name.
func (c *combination) same(name string) (bool, error) {
	files := [2]string{c.inWorkspace(name), c.prepared(name)}
	var infos [2]fs.FileInfo
	for i, file := range files {
		var err error
		if infos[i], err = c.root.Lstat(file); err != nil {
			return false, err
		}
	}
	const owner = 0o100 // the only permission that Git records
	if infos[0].Mode().Type() != infos[1].Mode().Type() || infos[0].Mode()&owner != infos[1].Mode()&owner {
		return false, nil
	}
	if infos[0].Mode()&fs.ModeSymlink != 0 {
		have, err := c.root.Readlink(files[0])
		want, wantErr := c.root.Readlink(files[1])
		return have == want, errors.Join(err, wantErr)
	}
	if !infos[0].Mode().IsRegular() || infos[0].Size() != infos[1].Size() {
		return false, nil
	}
	have, err := c.root.Open(files[0])
	if err != nil {
		return false, err
	}
	defer have.Close()
	want, err := c.root.Open(files[1])
	if err != nil {
		return false, err
	}
	defer want.Close()
	return sameContent(have, want)
}

func sameContent(a, b io.Reader) (bool, error) {
	const size = 64 << 10
	left, right := make([]byte, size), make([]byte, size)
	for {
		n, err := io.ReadFull(a, left)
		m, otherErr := io.ReadFull(b, right)
		if !bytes.Equal(left[:n], right[:m]) {
			return false, nil
		}
		if err != nil || otherErr != nil {
			ended := func(err error) bool { return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) }
			if ended(err) && ended(otherErr) {
				return true, nil
			}
			return false, errors.Join(err, otherErr)
		}
	}
}

// apply makes changes in the workspace, one file at a time. Making a change
// again is harmless.
func (c *combination) apply(changes []change) error {
	for _, ch := range changes {
		move := c.bring
		if ch.leaves() {
			move = c.remove
		}
		if err := move(ch.path); err != nil {
			return err
		}
	}
	return nil
}

// remove deletes the file at name and, as Git does, the folders that it leaves
// empty.
func (c *combination) remove(name string) error {
	file := c.inWorkspace(name)
	if info, err := c.root.Lstat(file); err != nil || info.IsDir() {
		return nil // An earlier call removed it.
	}
	if err := c.root.Remove(file); err != nil {
		return err
	}
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		if c.root.Remove(c.inWorkspace(dir)) != nil {
			break
		}
	}
	return nil
}

// bring moves the new file at name to the workspace, over the old one if any.
func (c *combination) bring(name string) error {
	file := c.inWorkspace(name)
	if info, err := c.root.Lstat(file); err == nil && info.IsDir() {
		if err := c.removeEmpty(file); err != nil {
			return err
		}
	}
	if err := c.root.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		return err
	}
	return c.root.Rename(c.prepared(name), file)
}

// removeEmpty deletes a folder that has only folders in it.
func (c *combination) removeEmpty(dir string) error {
	var dirs []string
	err := fs.WalkDir(c.root.FS(), dir, func(name string, _ fs.DirEntry, err error) error {
		dirs = append(dirs, name)
		return err
	})
	if err != nil {
		return err
	}
	for _, name := range slices.Backward(dirs) {
		if err := c.root.Remove(name); err != nil {
			return err
		}
	}
	return nil
}
