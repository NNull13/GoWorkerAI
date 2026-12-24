package statedir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// OpenRegular opens the regular file name in dir and returns its size. It
// refuses a symbolic link, a name that leads outside dir, and a file that is
// replaced between the check and the open.
func OpenRegular(dir, name string) (file *os.File, size int64, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = root.Close() }()
	linked, err := root.Lstat(name)
	if err != nil {
		return nil, 0, err
	}
	if !linked.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", filepath.Base(name))
	}
	file, err = root.Open(name)
	if err != nil {
		return nil, 0, err
	}
	opened, err := file.Stat()
	if err == nil && !os.SameFile(linked, opened) {
		err = fmt.Errorf("%s changed while it was read", filepath.Base(name))
	}
	if err != nil {
		return nil, 0, errors.Join(err, file.Close())
	}
	return file, opened.Size(), nil
}

// WriteFile replaces the file at path in one step. Only the user of the daemon can
// read it.
func WriteFile(path string, data []byte) error {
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
