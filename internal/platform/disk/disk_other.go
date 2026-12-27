//go:build !linux && !darwin && !windows

package disk

import "errors"

// Free reports that this system cannot tell its free space.
func Free(string) (uint64, error) { return 0, errors.ErrUnsupported }
