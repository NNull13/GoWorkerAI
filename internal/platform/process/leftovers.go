//go:build unix

package process

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// startSlack is how long before its record a process may have started. It covers
// a busy machine, and is short so that a clock that was set does not mislead.
const startSlack = 10 * time.Second

// clockError is how much later than its record a process may seem to have
// started, because the kernel rounds both times.
const clockError = 50 * time.Millisecond

type recordsKey struct{}

// WithRecords returns a context under which Run keeps a file in dir for each
// process group that it started and has not seen end. A parent that is killed
// leaves these files behind, and EndLeftovers reads them.
func WithRecords(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, recordsKey{}, dir)
}

// EndLeftovers ends the process groups that a killed parent left recorded in
// dir, all at once, and creates dir if it is missing. It signals a group only
// if its leader is the process that was recorded, because the system may have
// given the number to another one. The parent that recorded them must be gone.
func EndLeftovers(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	errs := make([]error, len(entries))
	var wg sync.WaitGroup
	for i, entry := range entries {
		wg.Go(func() { errs[i] = endLeftover(filepath.Join(dir, entry.Name())) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func endLeftover(path string) error {
	recorded, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(filepath.Base(path))
	if err != nil || pid <= 1 {
		return fmt.Errorf("process: %s does not name a process", path)
	}
	started, err := startedAt(pid)
	ours := err == nil && started == string(recorded)
	if len(recorded) == 0 && !groupGone(pid) {
		if ours, err = startedForRecord(pid, path); err != nil || !ours {
			return errors.Join(fmt.Errorf("process %d may be of the previous daemon, which was killed while it started it: %w", pid, ErrUncertain), err)
		}
	}
	if ours {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		if !awaitGone(pid, DefaultTermGrace) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			if !awaitGone(pid, DefaultKillWait) {
				return fmt.Errorf("process %d of the previous daemon: %w", pid, ErrUncertain)
			}
		}
	}
	return os.Remove(path)
}

// startedForRecord reports whether pid is the process that the empty record in
// path was made for. That process had the number when the file was written, so
// one with the number that started before the file is the same. One that seems
// to have started later, or long before, proves nothing: the clock may have
// been set.
func startedForRecord(pid int, path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	started, err := startTime(pid)
	if err != nil {
		return false, err
	}
	before := info.ModTime().Sub(started)
	return before >= -clockError && before <= startSlack, nil
}

func awaitGone(pgid int, d time.Duration) bool {
	for deadline := time.Now().Add(d); !groupGone(pgid); time.Sleep(pollInterval) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// record writes the file of the group that pid leads, if ctx asks for it, and
// returns what removes it. The file is a safety net: a process that cannot be
// recorded, for example because the disk is full, runs all the same. The record
// is empty until the start of the process is known.
func record(ctx context.Context, pid int) (forget func()) {
	dir, ok := ctx.Value(recordsKey{}).(string)
	if !ok {
		return func() {}
	}
	path := filepath.Join(dir, strconv.Itoa(pid))
	_ = os.WriteFile(path, nil, 0o600)
	if started, err := startedAt(pid); err == nil {
		_ = os.WriteFile(path, []byte(started), 0o600)
	}
	return func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			_ = os.WriteFile(path, []byte("ended"), 0o600) // it matches no process
		}
	}
}
