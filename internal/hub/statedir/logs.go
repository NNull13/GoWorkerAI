package statedir

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
)

// repairDir matches the directory that holds the logs of one repair attempt.
var repairDir = regexp.MustCompile(`^\.fix-([1-9]\d{0,8})$`)

// Log is a log that a step of a task left. Its path comes from reading the
// task's artifacts, never from a caller.
type Log struct {
	// Step ran it, in the round of the step given and in the repair given, which
	// is zero outside repairs.
	Step          string
	Round, Repair int
	Size          int64
	At            time.Time
	Path          string
}

// Logs lists the regular .log files in the task's artifacts directory and its
// .fix-N directories, oldest first. Symbolic links and anything else are left
// out, so a link planted in the directory is neither listed nor read. A task
// whose artifacts were pruned has none.
func (d Dir) Logs(taskID string) ([]Log, error) {
	root := d.TaskArtifacts(taskID)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var logs []Log
	for _, entry := range entries {
		match := repairDir.FindStringSubmatch(entry.Name())
		switch {
		case entry.Type().IsRegular():
			logs = appendLog(logs, entry, root, 0)
		case entry.IsDir() && match != nil:
			repair, _ := strconv.Atoi(match[1]) // the pattern admits digits only
			dir := filepath.Join(root, entry.Name())
			inner, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			for _, file := range inner {
				if file.Type().IsRegular() {
					logs = appendLog(logs, file, dir, repair)
				}
			}
		}
	}
	slices.SortFunc(logs, func(a, b Log) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Repair, b.Repair), cmp.Compare(a.Step, b.Step), cmp.Compare(a.Round, b.Round))
	})
	return logs, nil
}

func appendLog(logs []Log, entry os.DirEntry, dir string, repair int) []Log {
	step, round, ok := parseLogName(entry.Name())
	info, err := entry.Info()
	if !ok || err != nil {
		return logs
	}
	return append(logs, Log{Step: step, Round: round, Repair: repair, Size: info.Size(), At: info.ModTime().UTC(), Path: filepath.Join(dir, entry.Name())})
}

// FreshLog returns the path in dir for the raw log of the step id. A step that runs again after a usage
// limit pause keeps its first log and gets a numbered one, because logs are
// created exclusively.
func FreshLog(dir, id string) string {
	path := filepath.Join(dir, id+".log")
	for n := 2; ; n++ {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return path
		}
		path = filepath.Join(dir, fmt.Sprintf("%s.%d.log", id, n))
	}
}

// parseLogName splits "<step>.log" and "<step>.<round>.log", the names
// FreshLog gives, into the step and its round. A step ID that itself ends
// in a dot and a number from 2 on reads as a later round.
func parseLogName(name string) (step string, round int, ok bool) {
	base, found := strings.CutSuffix(name, ".log")
	if !found || base == "" {
		return "", 0, false
	}
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		if n, err := strconv.ParseUint(base[i+1:], 10, 31); err == nil && n >= 2 {
			return base[:i], int(n), true
		}
	}
	return base, 1, true
}

// ReadTail returns the last limit bytes of a regular file, from the start
// of a line, and whether the file was longer. It refuses a symbolic link, and
// a file that is replaced by one between the check and the open.
func ReadTail(path string, limit int) (text string, truncated bool, err error) {
	file, size, err := OpenRegular(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	if limit < 1 || limit > client.MaxLogTail {
		limit = client.MaxLogTail
	}
	start := max(size-int64(limit), 0)
	if start > 0 {
		start-- // the byte before the window tells whether it begins on a line
	}
	window := make([]byte, size-start)
	n, err := file.ReadAt(window, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, err
	}
	window = window[:n]
	if start == 0 {
		return string(window), false, nil
	}
	if n == 0 {
		return "", true, nil
	}
	if window[0] == '\n' {
		return string(window[1:]), true, nil
	}
	_, rest, found := bytes.Cut(window, []byte{'\n'})
	if found {
		return string(rest), true, nil
	}
	// One line fills the window: cut it inside the line, on a character start.
	rest = window[1:]
	for len(rest) > 0 && !utf8.RuneStart(rest[0]) {
		rest = rest[1:]
	}
	return string(rest), true, nil
}

// ReadLog returns the log at rel, a path relative to the state directory, or
// nothing when it cannot be read.
func (d Dir) ReadLog(rel string) string {
	filename, err := d.Absolute(rel)
	if err != nil {
		return ""
	}
	info, err := os.Lstat(filename)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	file, err := os.Open(filename)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, process.DefaultLogLimit+256))
	if err != nil {
		return ""
	}
	return string(data)
}

// AppendNote adds a note to the end of a log, if it can.
func AppendNote(path, note string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(note)
}
