package retention

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/statedir"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// BuildCaches keeps the build caches of each project, that of its agents and
// that of its checks, within the limit. It never removes files of a cache in use.
//
// Agents write these folders, so they may hold links made to reach other files.
// Everything here goes through os.Root and never follows a link.
type BuildCaches struct {
	Files statedir.Dir
	// Limits returns the retention of the active configuration.
	Limits func(ctx context.Context) (workflows.Retention, error)
	// Off leaves every cache alone, for when a process that nobody tracks may
	// still write in one.
	Off bool

	mu       sync.Mutex
	projects map[string]*projectCache // by the name of the folder, guarded by mu
}

type projectCache struct {
	mu    sync.Mutex
	users int // agents or checks that run now, guarded by mu
}

// cacheFile is anything in a cache that is not a folder.
type cacheFile struct {
	dirs    []string // from the folder of the project
	name    string
	size    int64
	modTime time.Time
}

// Use trims the cache of the agents of the project, unless one already works,
// and marks that one more does until release is called.
func (c *BuildCaches) Use(ctx context.Context, project string) (release func()) {
	limit := c.limit(ctx)
	p := c.project(project)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.users == 0 && limit > 0 {
		c.clean(ctx, project, limit, limit/5*4)
	}
	p.users++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.users--
	}
}

// UseForChecks is Use for the checks of a project, whose cache it returns. A nil
// BuildCaches leaves the checks the cache of the user.
func (c *BuildCaches) UseForChecks(ctx context.Context, project string) (dir string, release func(), err error) {
	if c == nil {
		return "", func() {}, nil
	}
	if dir, err = c.Files.CheckCache(project); err != nil {
		return "", nil, fmt.Errorf("build cache of the checks: %w", err)
	}
	return dir, c.Use(ctx, statedir.CheckCacheName(project)), nil
}

// Trim brings the cache of every idle project within the limit.
func (c *BuildCaches) Trim(ctx context.Context) {
	if limit := c.limit(ctx); limit > 0 {
		c.cleanIdle(ctx, limit, limit/5*4)
	}
}

// Empty removes the cache of every idle project, for a disk that lacks room.
func (c *BuildCaches) Empty(ctx context.Context) { c.cleanIdle(ctx, 0, 0) }

// limit returns the size a cache may have, or zero for no limit.
func (c *BuildCaches) limit(ctx context.Context) int64 {
	limits, err := c.Limits(ctx)
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) && ctx.Err() == nil {
			log.Printf("build cache limit: %v", err)
		}
		return 0
	}
	return limits.BuildCacheMaxBytes
}

func (c *BuildCaches) project(id string) *projectCache {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.projects == nil {
		c.projects = map[string]*projectCache{}
	}
	if c.projects[id] == nil {
		c.projects[id] = new(projectCache)
	}
	return c.projects[id]
}

func (c *BuildCaches) cleanIdle(ctx context.Context, limit, target int64) {
	ids, err := c.cached()
	if err != nil {
		log.Printf("clean build caches: %v", err)
	}
	for _, id := range ids {
		p := c.project(id)
		p.mu.Lock()
		if p.users == 0 {
			c.clean(ctx, id, limit, target)
		}
		p.mu.Unlock()
	}
}

// cached lists the projects that have a cache.
func (c *BuildCaches) cached() ([]string, error) {
	root, err := c.open()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return names(root)
}

// clean removes, when the cache of the project takes more than limit bytes, the
// files used longest ago until it takes at most target. A failure is logged and
// stops nothing. The caller holds the lock of the project.
func (c *BuildCaches) clean(ctx context.Context, project string, limit, target int64) {
	if c.Off {
		return
	}
	if err := c.remove(ctx, project, limit, target); err != nil && !errors.Is(err, fs.ErrNotExist) && ctx.Err() == nil {
		log.Printf("clean the build cache of %s: %v", project, err)
	}
}

func (c *BuildCaches) remove(ctx context.Context, project string, limit, target int64) error {
	root, err := c.open(project)
	if err != nil {
		return err
	}
	files, scanErr := scanCache(ctx, root, nil, nil)
	if err := root.Close(); err != nil {
		return err
	}
	var total int64
	for _, f := range files {
		total += f.size
	}
	if total <= limit {
		return scanErr
	}
	slices.SortFunc(files, func(a, b cacheFile) int {
		return cmp.Or(a.modTime.Compare(b.modTime), cmp.Compare(a.name, b.name))
	})
	// One line tells enough: thousands of files can fail for one reason.
	var failed error
	removed, freed := 0, int64(0)
	for _, f := range files {
		if total <= target || ctx.Err() != nil {
			break
		}
		if err := c.removeFile(project, f); err != nil {
			failed = cmp.Or(failed, err)
			continue
		}
		total -= f.size
		freed += f.size
		removed++
	}
	if removed > 0 {
		log.Printf("cleaned the build cache of %s: %d files (%d bytes)", project, removed, freed)
	}
	return errors.Join(scanErr, failed, ctx.Err())
}

// open opens the folder of all caches, or the one below it that the names lead
// to. Each folder on the way, from the state directory, must be a real one.
func (c *BuildCaches) open(path ...string) (*os.Root, error) {
	if c.Files.Root == "" {
		return nil, errors.New("state directory is not set")
	}
	root, err := os.OpenRoot(c.Files.Root)
	if err != nil {
		return nil, err
	}
	for _, name := range append([]string{statedir.BuildCacheDir}, path...) {
		next, err := openDir(root, name)
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

// openDir opens the folder name of parent. A link to a folder is refused, even
// one put in its place while it was being opened.
func openDir(parent *os.Root, name string) (*os.Root, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, fmt.Errorf("%q is not the name of a folder", name)
	}
	seen, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !seen.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", name)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := dir.Stat(".")
	if err == nil && !os.SameFile(seen, opened) {
		err = fmt.Errorf("%s changed while it was opened", name)
	}
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	return dir, nil
}

func names(dir *os.Root) ([]string, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// scanCache adds to files what dir holds, at any depth. What cannot be read is
// left out and reported.
func scanCache(ctx context.Context, dir *os.Root, dirs []string, files []cacheFile) ([]cacheFile, error) {
	if err := ctx.Err(); err != nil {
		return files, err
	}
	list, failed := names(dir)
	for _, name := range list {
		info, err := dir.Lstat(name)
		switch {
		case err != nil:
		case info.IsDir():
			var sub *os.Root
			if sub, err = openDir(dir, name); err == nil {
				files, err = scanCache(ctx, sub, append(slices.Clip(dirs), name), files)
				_ = sub.Close()
			}
		default:
			files = append(files, cacheFile{dirs: dirs, name: name, size: info.Size(), modTime: info.ModTime()})
		}
		failed = cmp.Or(failed, err)
	}
	return files, failed
}

// removeFile removes one file, or one link, and then the folders it left empty.
// It checks again every folder on the way.
func (c *BuildCaches) removeFile(project string, f cacheFile) error {
	dir, err := c.open(append([]string{project}, f.dirs...)...)
	if err != nil {
		return err
	}
	err = dir.Remove(f.name)
	if errors.Is(err, fs.ErrPermission) {
		// Some tools, such as the Go module cache, leave their folders read-only.
		if info, statErr := dir.Stat("."); statErr == nil && dir.Chmod(".", info.Mode().Perm()|0o700) == nil {
			err = dir.Remove(f.name)
		}
	}
	if err := errors.Join(err, dir.Close()); err != nil {
		return err
	}
	for depth := len(f.dirs); depth > 0; depth-- {
		parent, err := c.open(append([]string{project}, f.dirs[:depth-1]...)...)
		if err != nil {
			return err
		}
		// Only an empty folder can be removed.
		kept := parent.Remove(f.dirs[depth-1])
		if err := parent.Close(); err != nil {
			return err
		}
		if kept != nil {
			break
		}
	}
	return nil
}
