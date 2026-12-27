//go:build linux || darwin

package disk

import (
	"fmt"
	"syscall"
)

// Free returns the bytes that the user of the process can still write on the
// filesystem of path.
func Free(path string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, fmt.Errorf("read free space of %s: %w", path, err)
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}
