package archtest

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// maxFiles is how many source files a folder may hold before it has to become
// several modules.
const maxFiles = 16

// wide names the folders that hold more files than that, and how many.
var wide = map[string]int{
	"internal/cli":            32,
	"internal/manifest":       22,
	"internal/storage/sqlite": 18,
}

var testFunction = regexp.MustCompile(`(?m)^func (Test|Fuzz|Benchmark|Example)\w*\(`)

// TestLayout keeps the code in small modules, with one test file for each file
// of logic. A test file is named after its source, which for the window is a
// script. Besides those, a folder may have one integration_test.go for behavior
// across files, one contract_test.go for a promise to others, and one
// helpers_test.go without tests.
func TestLayout(t *testing.T) {
	root := "../.."
	scripts := map[string]bool{}
	sources := map[string]int{}
	var tests []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			name := entry.Name()
			if relative != "." && strings.HasPrefix(name, ".") || name == "testdata" || relative == "evals" || relative == "examples" || relative == "internal/archtest" {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(relative, "_test.go"):
			tests = append(tests, relative)
		case strings.HasSuffix(relative, ".go"):
			sources[filepath.ToSlash(filepath.Dir(relative))]++
		case strings.HasPrefix(relative, "desktop/frontend/") && strings.HasSuffix(relative, ".js"):
			scripts[strings.TrimSuffix(entry.Name(), ".js")] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for folder, n := range sources {
		if limit := max(maxFiles, wide[folder]); n > limit {
			t.Errorf("%s has %d source files, more than %d: split it into modules", folder, n, limit)
		}
	}
	for _, path := range tests {
		dir, file := filepath.Split(path)
		name := strings.TrimSuffix(file, "_test.go")
		switch name {
		case "integration", "contract":
			continue
		case "helpers":
			data, err := os.ReadFile(filepath.Join(root, path))
			if err != nil {
				t.Fatal(err)
			}
			if testFunction.Match(data) {
				t.Errorf("%s has tests: move them to the file of what they test", path)
			}
			continue
		}
		found, err := filepath.Glob(filepath.Join(root, dir, name+".*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(found) == 0 && (dir != "desktop/" || !scripts[name]) {
			t.Errorf("%s has no source of the same name: move its tests to the file of what they test", path)
		}
	}
}
