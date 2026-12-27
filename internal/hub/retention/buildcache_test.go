package retention

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const testLimit = 100

func newCaches(t *testing.T, limit int64) *BuildCaches {
	t.Helper()
	return &BuildCaches{
		Files: statedir.New(t.TempDir(), ""),
		Limits: func(context.Context) (workflows.Retention, error) {
			return workflows.Retention{BuildCacheMaxBytes: limit}, nil
		},
	}
}

// writeAged writes a file of size bytes that was last used age ago.
func writeAged(t *testing.T, path string, size int, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	used := time.Now().Add(-age)
	if err := os.Chtimes(path, used, used); err != nil {
		t.Fatal(err)
	}
}

func present(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
}

func TestBuildCacheRemovesTheOldestBelowTheLimit(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	cache := filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo")
	oldest := filepath.Join(cache, "go-build", "aa", "oldest")
	old := filepath.Join(cache, "00", "old")
	recent := filepath.Join(cache, "go-build", "bb", "recent")
	newest := filepath.Join(cache, "newest")
	writeAged(t, oldest, 40, 4*time.Hour)
	writeAged(t, old, 40, 3*time.Hour)
	writeAged(t, recent, 40, 2*time.Hour)
	writeAged(t, newest, 30, time.Hour)
	elsewhere := filepath.Join(c.Files.Root, "artifacts", "keep")
	writeAged(t, elsewhere, 500, 100*time.Hour)

	c.Trim(t.Context())

	// 150 bytes go down to at most 80, the limit with its margin.
	for path, kept := range map[string]bool{oldest: false, old: false, recent: true, newest: true, elsewhere: true} {
		if present(path) != kept {
			t.Errorf("%s exists = %v, want %v", path, !kept, kept)
		}
	}
	for dir, kept := range map[string]bool{filepath.Dir(oldest): false, filepath.Dir(old): false, filepath.Dir(recent): true, cache: true} {
		if present(dir) != kept {
			t.Errorf("folder %s exists = %v, want %v", dir, !kept, kept)
		}
	}
}

func TestBuildCacheWithinTheLimitOrWithoutOneStays(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]int64{"within": testLimit, "no limit": 0} {
		t.Run(name, func(t *testing.T) {
			c := newCaches(t, limit)
			file := filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo", "file")
			writeAged(t, file, testLimit, time.Hour)
			c.Trim(t.Context())
			c.Use(t.Context(), "repo")()
			if !present(file) {
				t.Error("the file was removed")
			}
		})
	}
}

func TestBuildCacheNeverFollowsLinks(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	outside := t.TempDir()
	target := filepath.Join(outside, "file")
	inFolder := filepath.Join(outside, "folder", "deep", "file")
	writeAged(t, target, 500, 100*time.Hour)
	writeAged(t, inFolder, 500, 100*time.Hour)
	// A link inside the cache to a file of the same cache is not followed either.
	cache := filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo")
	writeAged(t, filepath.Join(cache, "big"), 500, time.Hour)
	fileLink, folderLink := filepath.Join(cache, "file-link"), filepath.Join(cache, "go-build")
	link(t, target, fileLink)
	link(t, filepath.Join(outside, "folder"), folderLink)
	link(t, "big", filepath.Join(cache, "inner-link"))

	c.Empty(t.Context())

	for _, path := range []string{target, inFolder} {
		if !present(path) {
			t.Errorf("%s, outside the cache, was removed", path)
		}
	}
	left, err := os.ReadDir(cache)
	if err != nil || len(left) != 0 {
		t.Errorf("left in the cache = %v, %v; want the links removed as links", left, err)
	}
}

func TestBuildCacheRefusesFoldersThatAreLinks(t *testing.T) {
	t.Parallel()
	for name, at := range map[string][]string{
		"all caches":    {statedir.BuildCacheDir},
		"project cache": {statedir.BuildCacheDir, "repo"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCaches(t, testLimit)
			// The link stays inside the state directory, where os.Root alone would follow it.
			victim := filepath.Join(c.Files.Root, "victim")
			file := filepath.Join(victim, "file")
			if name == "all caches" {
				file = filepath.Join(victim, "repo", "file")
			}
			writeAged(t, file, 500, time.Hour)
			path := filepath.Join(append([]string{c.Files.Root}, at...)...)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			link(t, victim, path)

			c.Empty(t.Context())
			c.Use(t.Context(), "repo")()

			if !present(file) {
				t.Error("a file behind a link was removed")
			}
		})
	}
}

func TestBuildCacheIgnoresNamesThatLeaveIt(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	file := filepath.Join(c.Files.Root, "file")
	writeAged(t, file, 500, time.Hour)
	writeAged(t, filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo", "other"), 1, time.Hour)
	for _, project := range []string{"", ".", "..", "repo/.."} {
		c.Use(t.Context(), project)()
	}
	if !present(file) {
		t.Error("a file outside the caches was removed")
	}
}

func TestBuildCacheWaitsWhileAnAgentWorks(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	file := filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo", "file")
	first := c.Use(t.Context(), "repo")
	writeAged(t, file, 500, time.Hour)
	second := c.Use(t.Context(), "repo")
	c.Trim(t.Context())
	c.Empty(t.Context())
	first()
	c.Trim(t.Context())
	if !present(file) {
		t.Fatal("the cache was cleaned while an agent worked")
	}
	second()
	c.Trim(t.Context())
	if present(file) {
		t.Error("the cache was not cleaned once no agent worked")
	}
}

func TestBuildCacheOfTheChecksIsApart(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	agents, err := c.Files.BuildCache("repo")
	if err != nil {
		t.Fatal(err)
	}
	dir, release, err := c.UseForChecks(t.Context(), "repo")
	if err != nil || dir == agents || filepath.Dir(dir) != filepath.Dir(agents) {
		t.Fatalf("UseForChecks = %q, %v; the agents have %q", dir, err, agents)
	}
	mine, theirs := filepath.Join(dir, "file"), filepath.Join(agents, "file")
	writeAged(t, mine, 500, time.Hour)
	writeAged(t, theirs, 500, time.Hour)
	c.Trim(t.Context())
	if !present(mine) || present(theirs) {
		t.Fatalf("while a check runs: checks %t, agents %t; want only the cache in use", present(mine), present(theirs))
	}
	release()
	c.Trim(t.Context())
	if present(mine) {
		t.Error("the cache of the checks has no limit")
	}
}

func TestBuildCacheOfTheChecksRefusesALink(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(c.Files.Root, statedir.BuildCacheDir), 0o700); err != nil {
		t.Fatal(err)
	}
	link(t, outside, filepath.Join(c.Files.Root, statedir.BuildCacheDir, statedir.CheckCacheName("repo")))
	if dir, _, err := c.UseForChecks(t.Context(), "repo"); err == nil {
		t.Fatalf("checks would compile into %s", dir)
	}
}

func TestBuildCacheIsTrimmedBeforeAnAgentStarts(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	file := filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo", "file")
	writeAged(t, file, 500, time.Hour)
	release := c.Use(t.Context(), "repo")
	defer release()
	if present(file) {
		t.Error("the cache was over its limit when the agent started")
	}
}

func TestBuildCacheRemovesFromReadOnlyFolders(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("folders have no write permission to take away")
	}
	c := newCaches(t, testLimit)
	dir := filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo", "mod")
	writeAged(t, filepath.Join(dir, "file"), 500, time.Hour)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	c.Trim(t.Context())
	if present(dir) {
		t.Error("the read-only folder is still there")
	}
}

func TestBuildCacheStaysWhenOff(t *testing.T) {
	t.Parallel()
	c := newCaches(t, testLimit)
	c.Off = true
	file := filepath.Join(c.Files.Root, statedir.BuildCacheDir, "repo", "file")
	writeAged(t, file, 500, time.Hour)
	c.Empty(t.Context())
	c.Use(t.Context(), "repo")()
	if !present(file) {
		t.Error("the cache was cleaned")
	}
}

func TestAutomaticPruneTrimsBuildCaches(t *testing.T) {
	now := time.Now()
	p, _, stateDir := newPruner(t, now)
	caches := newCaches(t, testLimit)
	caches.Files = statedir.New(stateDir, "")
	clock := now
	p.Now = func() time.Time { return clock }
	p.Limits, p.Caches = caches.Limits, caches
	var files []string
	for _, project := range []string{"api", "web"} {
		file := filepath.Join(stateDir, statedir.BuildCacheDir, project, "file")
		writeAged(t, file, 500, time.Hour)
		files = append(files, file)
	}
	p.auto(t.Context())
	clock = now.Add(firstDelay)
	p.auto(t.Context())
	if left := slices.DeleteFunc(files, func(f string) bool { return !present(f) }); len(left) != 0 {
		t.Errorf("automatic prune left %v", left)
	}
}
