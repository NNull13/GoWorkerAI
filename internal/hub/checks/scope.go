package checks

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Results of comparing a change with the tests that failed.
const (
	ScopeUnknown = "unknown"
	ScopeIn      = "in_scope"
	ScopeOut     = "out_of_scope"
)

// Scope tells whether a change of the paths can be what broke the packages in
// dirs, the directories that PackageDirs gives.
func Scope(paths []string, dirs map[string]bool) string {
	possibleData := false
	for _, name := range paths {
		for dir := range dirs {
			if pathInPackage(name, dir) {
				return ScopeIn
			}
			// Go tests and embedded files can use descendants without
			// importing their directories as packages.
			possibleData = possibleData || dir == "." || strings.HasPrefix(name, dir+"/")
		}
	}
	if possibleData {
		return ScopeUnknown
	}
	return ScopeOut
}

// UnclearPath reports a changed path whose effect on a Go package cannot be told
// from its name: an unusual path, or a file that configures the whole module.
// Other non-Go files only matter inside a failing package's directory, which
// the package comparison covers.
func UnclearPath(name string) bool {
	return unsafeScopePath(name) || slices.Contains([]string{"go.mod", "go.sum", "go.work", "go.work.sum"}, path.Base(name))
}

func unsafeScopePath(name string) bool {
	return name == "" || path.Clean(name) != name || !filepath.IsLocal(name) ||
		slices.Contains(strings.Split(name, "/"), "vendor")
}

// UnclearTouch is UnclearPath for a declared touch, which can be a directory that
// ends in a slash.
func UnclearTouch(name string) bool {
	if dir, ok := strings.CutSuffix(name, "/"); ok {
		return unsafeScopePath(dir)
	}
	return UnclearPath(name)
}

func pathInPackage(name, dir string) bool {
	prefix := strings.HasSuffix(name, "/")
	name = strings.TrimSuffix(name, "/")
	// A plain file belongs to its direct package directory. An explicit
	// directory prefix can also cover nested packages.
	if prefix {
		return name == dir || strings.HasPrefix(dir, name+"/")
	}
	return name == dir || path.Dir(name) == dir
}
