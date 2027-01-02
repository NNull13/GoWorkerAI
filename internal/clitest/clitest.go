//go:build unix

// Package clitest writes the shell scripts that stand in for provider CLIs in
// tests. Test support only: production code must not import this package.
package clitest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
)

// launcher runs the body stored next to the path it was started as.
const launcher = "#!/bin/sh\n. \"$0.body\"\n"

// Write creates an executable /bin/sh script at path that runs body.
//
// macOS scans every new executable file the first time it runs, which takes
// about 300 ms and competes with the tests for CPU. There the script is a hard
// link to one launcher that was already scanned, and body is stored in
// path.body. Other systems get a plain script.
func Write(t testing.TB, path, body string) {
	t.Helper()
	if err := write(path, body, runtime.GOOS == "darwin"); err != nil {
		t.Fatal(err)
	}
}

func write(path, body string, shared bool) error {
	if shared {
		if source, err := sharedLauncher(); err == nil && os.Link(source, path) == nil {
			return os.WriteFile(path+".body", []byte(body+"\n"), 0o600)
		}
		// The launcher only saves time, for example when TMPDIR is on another
		// volume, so a plain script replaces it.
	}
	// A process that another test starts meanwhile would inherit the open file, and
	// Linux does not run a file that somebody can still write ("text file busy").
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700)
}

// sharedLauncher returns the launcher kept in the temporary directory, which
// is private to the user on macOS, so that every test process reuses it.
var sharedLauncher = sync.OnceValues(func() (string, error) {
	return ensureLauncher(filepath.Join(os.TempDir(), "goworker-clitest-launcher"))
})

func ensureLauncher(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err == nil && string(data) == launcher {
		return path, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read launcher: %w", err)
	}
	// Another test process may create it at the same time: rename replaces the
	// file in one step, and both write the same content.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-*")
	if err != nil {
		return "", fmt.Errorf("create launcher: %w", err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(launcher)
	if err = errors.Join(err, f.Chmod(0o700), f.Close()); err != nil {
		return "", fmt.Errorf("write launcher: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return "", fmt.Errorf("install launcher: %w", err)
	}
	return path, nil
}
