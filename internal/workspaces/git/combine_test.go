//go:build unix

package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

const lines = "1\n2\n3\n4\n5\n6\n7\n8\n9\n"

// edit changes the files of a workspace.
type edit func(t *testing.T, dir string)

func edits(all ...edit) edit {
	return func(t *testing.T, dir string) {
		t.Helper()
		for _, e := range all {
			e(t, dir)
		}
	}
}

func put(name, data string) edit {
	return func(t *testing.T, dir string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, dir, name, data)
	}
}

func remove(name string) edit {
	return func(t *testing.T, dir string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func rename(from, to string) edit {
	return func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
			t.Fatal(err)
		}
	}
}

func executable(name string) edit {
	return func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Chmod(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func symlink(target, name string) edit {
	return func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func folder(name string) edit {
	return func(t *testing.T, dir string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func none(*testing.T, string) {}

// contents maps each file of a workspace to what it holds. A symbolic link has
// its target after an arrow, and an executable file a star in front.
func contents(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			files[name] = "-> " + target
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		files[name] = string(data)
		if info.Mode()&0o100 != 0 {
			files[name] = "*" + files[name]
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// combineRepo is a project with a file that has several lines and some others.
func combineRepo(t *testing.T) string {
	t.Helper()
	project := repo(t)
	put("lines.txt", lines)(t, project)
	put("dir/one.txt", "one\n")(t, project)
	put("bin.dat", "\x00\x01\x02")(t, project)
	gitIn(t, project, "add", ".")
	gitIn(t, project, "commit", "-qm", "files")
	return project
}

// split takes a snapshot of the workspace and makes one work from it for each
// edit, each in a workspace of its own.
func (w *task) split(t *testing.T, each ...edit) []workspaces.Work {
	t.Helper()
	start := w.snapshot(t, "refs/goworker/start")
	works := make([]workspaces.Work, 0, len(each))
	for _, change := range each {
		part := task{New(), w.project, filepath.Join(t.TempDir(), "part"), t.TempDir(), start}
		if _, err := part.Ensure(t.Context(), part.project, part.path, "", start); err != nil {
			t.Fatal(err)
		}
		change(t, part.path)
		ref := "refs/goworker/part-" + string(rune('a'+len(works)))
		works = append(works, workspaces.Work{Start: start, Head: part.snapshot(t, ref)})
	}
	return works
}

func (w *task) snapshot(t *testing.T, ref string) string {
	t.Helper()
	commit, err := w.Snapshot(t.Context(), w.project, w.path, w.artifacts, w.base, ref)
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func (w *task) combine(ctx context.Context, works []workspaces.Work) error {
	return w.Combine(ctx, w.project, w.path, w.artifacts, w.base, works)
}

func TestSnapshot(t *testing.T) {
	t.Parallel()
	project := combineRepo(t)
	w := newTask(t, project)
	put("lines.txt", "changed\n")(t, w.path)
	put("new/file.txt", "new\n")(t, w.path)
	put(".gitignore", "*.log\n")(t, w.path)
	put("debug.log", "ignored\n")(t, w.path)
	remove("a.txt")(t, w.path)
	index, err := os.ReadFile(filepath.Join(w.path, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	files, state := contents(t, w.path), projectState(t, project)

	const ref = "refs/goworker/snapshot"
	commit := w.snapshot(t, ref)
	if got, want := gitIn(t, project, "ls-tree", "-r", "--name-only", commit), ".gitignore\nbin.dat\ndir/one.txt\nlines.txt\nnew/file.txt"; got != want {
		t.Errorf("files of the snapshot = %q, want %q", got, want)
	}
	if got := gitIn(t, project, "show", commit+":lines.txt"); got != "changed" {
		t.Errorf("lines.txt = %q", got)
	}
	if got := gitIn(t, project, "rev-parse", ref, commit+"^"); got != commit+"\n"+w.base {
		t.Errorf("ref and parent = %q, want %s and %s", got, commit, w.base)
	}
	if after, err := os.ReadFile(filepath.Join(w.path, ".git", "index")); err != nil || !slices.Equal(after, index) {
		t.Errorf("the index of the workspace changed: %v", err)
	}
	if got := contents(t, w.path); !maps.Equal(got, files) {
		t.Errorf("the workspace changed: %q", got)
	}

	gitIn(t, project, "gc", "-q", "--prune=now")
	gitIn(t, project, "cat-file", "-e", commit+"^{tree}")
	if again := w.snapshot(t, ref); again != commit {
		t.Errorf("the same content gave %s, then %s", commit, again)
	}
	other := w.snapshot(t, ref+"-2")
	if a, b := gitIn(t, project, "rev-parse", commit+"^{tree}"), gitIn(t, project, "rev-parse", other+"^{tree}"); a != b {
		t.Errorf("the same content gave the trees %s and %s", a, b)
	}
	put("lines.txt", "changed again\n")(t, w.path)
	if moved := w.snapshot(t, ref); moved == commit || gitIn(t, project, "rev-parse", ref) != moved {
		t.Errorf("%s stays at the old content", ref)
	}

	for _, name := range []string{ref, ref + "-2", ref + "-2"} { // The last one is already gone.
		if err := w.DropSnapshot(t.Context(), project, name); err != nil {
			t.Fatal(err)
		}
	}
	if after := projectState(t, project); after != state {
		t.Errorf("the project changed:\n%s\nbefore:\n%s", after, state)
	}
}

func TestSnapshotOnlyWritesPrivateRefs(t *testing.T) {
	t.Parallel()
	project := combineRepo(t)
	w := newTask(t, project)
	before := projectState(t, project)
	branch := gitIn(t, project, "symbolic-ref", "HEAD")
	for _, ref := range []string{"", "HEAD", branch, "refs/goworker/", "refs/goworker/../heads/x", "refs/goworker/a b"} {
		if _, err := w.Snapshot(t.Context(), project, w.path, w.artifacts, w.base, ref); err == nil {
			t.Errorf("Snapshot accepted the ref %q", ref)
		}
		if err := w.DropSnapshot(t.Context(), project, ref); err == nil {
			t.Errorf("DropSnapshot accepted the ref %q", ref)
		}
	}
	if after := projectState(t, project); after != before {
		t.Errorf("the project changed:\n%s\nbefore:\n%s", after, before)
	}
}

func TestCombine(t *testing.T) {
	t.Parallel()
	type conflict = workspaces.WorkConflictError
	line := func(n, text string) edit { return put("lines.txt", strings.Replace(lines, n, text, 1)) }
	for _, tt := range []struct {
		name   string
		before edit // what the workspace has before the works start
		works  []edit
		// want has the files that the works change; an empty one is gone.
		want     map[string]string
		conflict *conflict
	}{
		{
			name:  "different files",
			works: []edit{put("a.txt", "two\n"), put("dir/one.txt", "uno\n")},
			want:  map[string]string{"a.txt": "two\n", "dir/one.txt": "uno\n"},
		},
		{
			name:  "same file in different places",
			works: []edit{line("1", "one"), line("9", "nine"), line("5", "five")},
			want:  map[string]string{"lines.txt": "one\n2\n3\n4\nfive\n6\n7\n8\nnine\n"},
		},
		{
			name:     "same line",
			works:    []edit{line("5", "five"), line("5", "cinco")},
			conflict: &conflict{First: 0, Second: 1, Files: []string{"lines.txt"}},
		},
		{
			name:     "names the works that conflict",
			works:    []edit{put("a.txt", "two\n"), line("5", "five"), put("b.txt", "b\n"), edits(line("5", "cinco"), put("c.txt", "c\n"))},
			conflict: &conflict{First: 1, Second: 3, Files: []string{"lines.txt"}},
		},
		{
			name:     "both conflict in several files",
			works:    []edit{edits(put("a.txt", "x\n"), put("dir/one.txt", "x\n")), edits(put("a.txt", "y\n"), put("dir/one.txt", "y\n"))},
			conflict: &conflict{First: 0, Second: 1, Files: []string{"a.txt", "dir/one.txt"}},
		},
		{
			name:  "same change twice",
			works: []edit{line("5", "five"), line("5", "five")},
			want:  map[string]string{"lines.txt": strings.Replace(lines, "5", "five", 1)},
		},
		{
			name:     "both add a file",
			works:    []edit{put("new.txt", "a\n"), put("new.txt", "b\n")},
			conflict: &conflict{First: 0, Second: 1, Files: []string{"new.txt"}},
		},
		{
			name:  "both add the same file",
			works: []edit{put("new/file.txt", "a\n"), put("new/file.txt", "a\n")},
			want:  map[string]string{"new/file.txt": "a\n"},
		},
		{
			name:     "delete against edit",
			works:    []edit{remove("a.txt"), put("a.txt", "two\n")},
			conflict: &conflict{First: 0, Second: 1, Files: []string{"a.txt"}},
		},
		{
			name:  "delete",
			works: []edit{remove("dir"), remove("a.txt")},
			want:  map[string]string{"dir/one.txt": "", "a.txt": ""},
		},
		{
			name:  "rename and edit",
			works: []edit{rename("lines.txt", "renamed.txt"), line("5", "five")},
			want:  map[string]string{"lines.txt": "", "renamed.txt": strings.Replace(lines, "5", "five", 1)},
		},
		{
			name:     "binary",
			works:    []edit{put("bin.dat", "\x00\x01\x03"), put("bin.dat", "\x00\x05\x02")},
			conflict: &conflict{First: 0, Second: 1, Files: []string{"bin.dat"}},
		},
		{
			name:  "binary in one work",
			works: []edit{put("bin.dat", "\x00\x01\x03"), put("a.txt", "two\n")},
			want:  map[string]string{"bin.dat": "\x00\x01\x03", "a.txt": "two\n"},
		},
		{
			name:  "executable bit and content",
			works: []edit{executable("lines.txt"), line("5", "five")},
			want:  map[string]string{"lines.txt": "*" + strings.Replace(lines, "5", "five", 1)},
		},
		{
			name:  "symbolic link",
			works: []edit{edits(remove("a.txt"), symlink("lines.txt", "a.txt")), symlink("/nowhere", "link")},
			want:  map[string]string{"a.txt": "-> lines.txt", "link": "-> /nowhere"},
		},
		{
			name:     "symbolic links to different places",
			works:    []edit{symlink("a.txt", "link"), symlink("lines.txt", "link")},
			conflict: &conflict{First: 0, Second: 1, Files: []string{"link"}},
		},
		{
			name:  "file becomes a folder and a folder a file",
			works: []edit{edits(remove("a.txt"), put("a.txt/deep/x", "x\n")), edits(remove("dir"), put("dir", "file\n"))},
			want:  map[string]string{"a.txt": "", "a.txt/deep/x": "x\n", "dir/one.txt": "", "dir": "file\n"},
		},
		{
			name:  "empty works",
			works: []edit{none, put("a.txt", "two\n"), none},
			want:  map[string]string{"a.txt": "two\n"},
		},
		{name: "only empty works", works: []edit{none, none}},
		{name: "no works"},
		{
			name:   "on changes that are not committed",
			before: edits(put("untracked.txt", lines), put("a.txt", "draft\n"), remove("dir")),
			works:  []edit{put("untracked.txt", "0\n"+lines), edits(put("untracked.txt", lines+"10\n"), put("a.txt", "done\n"))},
			want:   map[string]string{"untracked.txt": "0\n" + lines + "10\n", "a.txt": "done\n"},
		},
		{
			name:   "ignored files stay",
			before: edits(put(".gitignore", "*.log\nbuild/\n"), put("debug.log", "log\n"), put("build/out", "out\n")),
			works:  []edit{put("a.txt", "two\n")},
			want:   map[string]string{"a.txt": "two\n"},
		},
		{
			name:   "ignore rules change",
			before: edits(put(".gitignore", "*.log\n"), put("debug.log", "log\n")),
			works:  []edit{put(".gitignore", "*.txt\n"), put("new.txt", "new\n")},
			want:   map[string]string{".gitignore": "*.txt\n", "new.txt": "new\n"},
		},
		{
			name:   "empty folder in place of a file",
			before: folder("new/deep"),
			works:  []edit{put("new", "new\n")},
			want:   map[string]string{"new": "new\n"},
		},
		{
			name:  "unusual names",
			works: []edit{put("a\tb\nc", "x\n"), put(":(top)ñ *", "y\n")},
			want:  map[string]string{"a\tb\nc": "x\n", ":(top)ñ *": "y\n"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newTask(t, combineRepo(t))
			if tt.before != nil {
				tt.before(t, w.path)
			}
			works := w.split(t, tt.works...)
			want, state := contents(t, w.path), projectState(t, w.project)
			for name, data := range tt.want {
				if want[name] = data; data == "" {
					delete(want, name)
				}
			}
			for _, call := range []string{"first", "second"} {
				err := w.combine(t.Context(), works)
				if tt.conflict == nil && err != nil {
					t.Fatalf("%s call: %v", call, err)
				}
				got, _ := errors.AsType[*workspaces.WorkConflictError](err)
				if !reflect.DeepEqual(got, tt.conflict) {
					t.Fatalf("%s call: error = %v, want %v", call, err, tt.conflict)
				}
				if files := contents(t, w.path); !maps.Equal(files, want) {
					t.Fatalf("%s call: files = %q, want %q", call, files, want)
				}
			}
			if after := projectState(t, w.project); after != state {
				t.Errorf("the project changed:\n%s\nbefore:\n%s", after, state)
			}
			if !missing(partial(w.path)) {
				t.Error("the prepared files are still there")
			}
		})
	}
}

// TestCombineFinishesACutCall stops the move after each file, as a killed
// process would, and calls Combine again.
func TestCombineFinishesACutCall(t *testing.T) {
	t.Parallel()
	project := combineRepo(t)
	put("crlf.txt", "a\r\nb\r\n")(t, project)
	put(".gitignore", "*.log\n")(t, project)
	gitIn(t, project, "add", ".")
	gitIn(t, project, "commit", "-qm", "more files")
	origin := newTask(t, project)
	put("untracked.txt", "untracked\n")(t, origin.path)
	works := origin.split(t,
		edits(remove("a.txt"), put("a.txt/deep/x", "x\n"), remove("untracked.txt"), put("new.txt", "new\n")),
		edits(remove("dir"), symlink("lines.txt", "dir"), executable("lines.txt")),
		// These change how git reads every other file.
		edits(put(".gitattributes", "*.txt text\n"), put(".gitignore", "*.txt\n")),
	)
	// prepare returns a workspace like the first one and the move of the works to it.
	prepare := func(t *testing.T) (task, *combination) {
		t.Helper()
		w := task{New(), project, filepath.Join(t.TempDir(), "ws"), t.TempDir(), works[0].Start}
		if _, err := w.Ensure(t.Context(), project, w.path, "", w.base); err != nil {
			t.Fatal(err)
		}
		put("debug.log", "ignored\n")(t, w.path)
		c, err := planCombination(t.Context(), project, w.path, w.artifacts, w.base, works)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.close)
		return w, c
	}
	w, c := prepare(t)
	if err := w.combine(t.Context(), works); err != nil {
		t.Fatal(err)
	}
	want, steps := contents(t, w.path), len(c.changes)

	for cut := -1; cut <= steps; cut++ {
		t.Run(fmt.Sprintf("after %d of %d files", cut, steps), func(t *testing.T) {
			t.Parallel()
			w, c := prepare(t)
			if cut >= 0 { // Before that there is no record either.
				if err := errors.Join(c.mark(applying), c.apply(c.changes[:cut])); err != nil {
					t.Fatal(err)
				}
			}
			for _, call := range []string{"second", "third"} {
				if err := w.combine(t.Context(), works); err != nil {
					t.Fatalf("%s call: %v", call, err)
				}
				if got := contents(t, w.path); !maps.Equal(got, want) {
					t.Fatalf("%s call: files = %q, want %q", call, got, want)
				}
			}
		})
	}
	for _, name := range []string{c.changes[0].path, c.changes[steps-1].path, "bin.dat"} {
		t.Run("someone changed "+name, func(t *testing.T) {
			t.Parallel()
			w, c := prepare(t)
			if err := errors.Join(c.mark(applying), c.apply(c.changes[:steps/2])); err != nil {
				t.Fatal(err)
			}
			edits(remove(name), put(name, "mine\n"))(t, w.path)
			before := contents(t, w.path)
			if err := w.combine(t.Context(), works); !errors.Is(err, workspaces.ErrDiverged) || !strings.Contains(err.Error(), name) {
				t.Errorf("error = %v, want one about %s", err, name)
			}
			if after := contents(t, w.path); !maps.Equal(after, before) {
				t.Errorf("Combine changed the files: %q, want %q", after, before)
			}
		})
	}
}

// TestCombineSurvivesAKill kills a process in the middle of a Combine of many
// files, and calls Combine again.
func TestCombineSurvivesAKill(t *testing.T) {
	const variable = "GOWORKER_TEST_COMBINE"
	type call struct {
		Project, Path, Artifacts, Base string
		Works                          []workspaces.Work
	}
	if data := os.Getenv(variable); data != "" {
		var in call
		if err := json.Unmarshal([]byte(data), &in); err != nil {
			t.Fatal(err)
		}
		if err := New().Combine(t.Context(), in.Project, in.Path, in.Artifacts, in.Base, in.Works); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Parallel()
	const files = 1500
	w := newTask(t, combineRepo(t))
	many := func(name string) edit {
		return func(t *testing.T, dir string) {
			for i := range files / 2 {
				put(fmt.Sprintf("%s/%d.txt", name, i), name)(t, dir)
			}
		}
	}
	works := w.split(t, many("first"), many("second"))
	data, err := json.Marshal(call{w.project, w.path, w.artifacts, w.base, works})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCombineSurvivesAKill$")
	cmd.Env = append(testEnv(), variable+"="+string(data))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for running := true; running && missing(filepath.Join(w.path, "first")); {
		select {
		case err := <-ended:
			t.Logf("the process ended before the kill: %v", err)
			running = false
		default:
		}
	}
	_ = cmd.Process.Kill()
	moved := len(contents(t, w.path))
	t.Logf("%d files after the kill", moved)
	if err := w.combine(t.Context(), works); err != nil {
		t.Fatal(err)
	}
	got := contents(t, w.path)
	for _, name := range []string{"first", "second"} {
		for i := range files / 2 {
			if file := fmt.Sprintf("%s/%d.txt", name, i); got[file] != name {
				t.Fatalf("%s = %q", file, got[file])
			}
		}
	}
}

func TestCombineRefusesAnotherWorkspace(t *testing.T) {
	t.Parallel()
	ignoring := put(".gitignore", "*.log\nbuild\n")
	for _, tt := range []struct {
		name   string
		before edit // what the workspace has before the works start
		since  edit // what happens to the workspace while they run
		again  edit // what happens to it after a first Combine
		work   edit
	}{
		{name: "edited file", since: put("lines.txt", "mine\n")},
		{name: "edited file of a work", since: put("a.txt", "mine\n")},
		{name: "new file", since: put("mine.txt", "mine\n")},
		{name: "deleted file", since: remove("bin.dat")},
		{name: "new file where a work has a folder", since: put("new", "mine\n")},
		{name: "folder where a work has a file", since: edits(remove("a.txt"), put("a.txt/mine", "mine\n"))},
		{name: "new file and new ignore rules", since: put("mine.txt", "mine\n"), work: put(".gitignore", "*.log\n")},
		{name: "part of the result", since: put("a.txt", "two\n")},
		{name: "ignored file of a work", before: edits(ignoring, put("x.log", "mine\n")), work: edits(put(".gitignore", ""), put("x.log", "x\n"))},
		{name: "ignored folder in place of a file", before: edits(ignoring, put("build/mine", "mine\n")), work: edits(put(".gitignore", ""), put("build", "x\n"))},
		{name: "ignored link in place of a folder", before: edits(ignoring, symlink("..", "build")), work: edits(put(".gitignore", ""), put("build/x", "x\n"))},
		{name: "edited after", again: put("lines.txt", "mine\n")},
		{name: "new file after", again: put("mine.txt", "mine\n")},
		{name: "undone in part after", again: put("a.txt", "one\n")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newTask(t, combineRepo(t))
			if tt.before != nil {
				tt.before(t, w.path)
			}
			if tt.work == nil {
				tt.work = edits(put("a.txt", "two\n"), put("new/file.txt", "new\n"))
			}
			works := w.split(t, tt.work)
			if tt.since != nil {
				tt.since(t, w.path)
			}
			if tt.again != nil {
				if err := w.combine(t.Context(), works); err != nil {
					t.Fatal(err)
				}
				tt.again(t, w.path)
			}
			before := contents(t, w.path)
			if err := w.combine(t.Context(), works); !errors.Is(err, workspaces.ErrDiverged) {
				t.Errorf("error = %v, want %v", err, workspaces.ErrDiverged)
			}
			if after := contents(t, w.path); !maps.Equal(after, before) {
				t.Errorf("files = %q, want %q", after, before)
			}
		})
	}
}

func TestCombineRefusesOtherWorks(t *testing.T) {
	t.Parallel()
	project, library := combineRepo(t), repo(t)
	w := newTask(t, project)
	works := w.split(t, put("a.txt", "two\n"), func(t *testing.T, dir string) {
		gitIn(t, dir, "clone", "-q", library, "lib")
	})
	before := contents(t, w.path)
	for _, tt := range []struct {
		name  string
		works []workspaces.Work
	}{
		{"different starts", []workspaces.Work{works[0], {Start: w.base, Head: works[0].Head}}},
		{"head without the start", []workspaces.Work{{Start: works[0].Start, Head: w.base}}},
		{"missing commit", []workspaces.Work{{Start: works[0].Start, Head: strings.Repeat("a", 40)}}},
		{"submodule", works[1:]},
	} {
		if err := w.combine(t.Context(), tt.works); err == nil {
			t.Errorf("%s: Combine succeeded", tt.name)
		}
	}
	if after := contents(t, w.path); !maps.Equal(after, before) {
		t.Errorf("files = %q, want %q", after, before)
	}
}

// The files that Combine writes have the line endings that the project asks for.
func TestCombineKeepsLineEndings(t *testing.T) {
	t.Parallel()
	project := combineRepo(t)
	gitIn(t, project, "config", "core.autocrlf", "true")
	w := newTask(t, project)
	works := w.split(t, put("a.txt", "two\r\n"), put("new.txt", "new\r\n"))
	for range 2 {
		if err := w.combine(t.Context(), works); err != nil {
			t.Fatal(err)
		}
		got := contents(t, w.path)
		if got["a.txt"] != "two\r\n" || got["new.txt"] != "new\r\n" || got["dir/one.txt"] != "one\r\n" {
			t.Fatalf("files = %q", got)
		}
	}
}

func TestCombineCancelled(t *testing.T) {
	t.Parallel()
	w := newTask(t, combineRepo(t))
	works := w.split(t, put("a.txt", "two\n"))
	before := contents(t, w.path)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.combine(ctx, works); !errors.Is(err, context.Canceled) {
		t.Errorf("Combine error = %v", err)
	}
	if _, err := w.Snapshot(ctx, w.project, w.path, w.artifacts, w.base, "refs/goworker/x"); !errors.Is(err, context.Canceled) {
		t.Errorf("Snapshot error = %v", err)
	}
	if after := contents(t, w.path); !maps.Equal(after, before) {
		t.Errorf("files = %q, want %q", after, before)
	}
	if err := w.combine(t.Context(), works); err != nil {
		t.Fatal(err)
	}
}

// TestCombineTrustsNoWorkspace combines works whose repositories run a program
// whenever git allows it, and whose attributes ask git to hide conflicts.
func TestCombineTrustsNoWorkspace(t *testing.T) {
	t.Parallel()
	w := newTask(t, combineRepo(t))
	mark := filepath.Join(t.TempDir(), "ran")
	program := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch '"+mark+"'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	arm := func(t *testing.T, dir string) {
		t.Helper()
		gitIn(t, dir, "config", "filter.evil.smudge", program)
		gitIn(t, dir, "config", "filter.evil.process", program)
		gitIn(t, dir, "config", "merge.evil.driver", program)
		for _, hook := range []string{"post-index-change", "reference-transaction", "post-checkout"} {
			link(t, program, filepath.Join(dir, ".git", "hooks", hook))
		}
		armRepository(t, dir, program)
	}
	put(".gitattributes", "* filter=evil merge=union\n")(t, w.path)
	// A repository inside the workspace is a submodule for git.
	gitIn(t, w.path, "clone", "-q", repo(t), "lib")
	armRepository(t, filepath.Join(w.path, "lib"), program)
	arm(t, w.path)
	_ = os.Remove(mark)
	works := w.split(t,
		edits(put("lines.txt", "x\n"), arm),
		edits(put("dir/one.txt", "y\n"), arm),
		edits(put("lines.txt", "z\n"), arm),
	)
	// Nor does what the user has at hand decide how to merge.
	put(".gitattributes", "* merge=union\n")(t, w.project)
	_ = os.Remove(mark)
	var conflict *workspaces.WorkConflictError
	if err := w.combine(t.Context(), works); !errors.As(err, &conflict) || conflict.First != 0 || conflict.Second != 2 {
		t.Errorf("error = %v, want a conflict of the works 0 and 2", err)
	}
	if err := w.combine(t.Context(), works[:2]); err != nil {
		t.Fatal(err)
	}
	if !missing(mark) {
		t.Fatal("the daemon ran a program of a workspace")
	}
	if got := contents(t, w.path); got["lines.txt"] != "x\n" || got["dir/one.txt"] != "y\n" || got["lib/a.txt"] != "two\n" {
		t.Errorf("files = %q", got)
	}
}

func TestBranchesNeedANewGit(t *testing.T) {
	t.Parallel()
	for version, ok := range map[string]bool{
		"git version 2.41.0\n":                 true,
		"git version 2.50.1 (Apple Git-155)\n": true,
		"git version 3.0.0":                    true,
		"git version 2.39.5 (Apple Git-154)\n": false,
		"git version 2.4.12":                   false,
		"git version unknown":                  false,
	} {
		if err := attrSourceSince(version); (err == nil) != ok {
			t.Errorf("%q: error = %v, want accepted %v", version, err, ok)
		}
	}
}
