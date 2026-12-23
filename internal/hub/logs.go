package hub

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// repairDir matches the directory that holds the logs of one repair attempt.
var repairDir = regexp.MustCompile(`^\.fix-([1-9]\d{0,8})$`)

// taskLogFile is a listed log and where it lives. The path comes from reading
// the task's artifacts directory, never from a caller.
type taskLogFile struct {
	client.TaskLog
	path string
}

// TaskLogs lists the logs of a task in the order they were written. A task
// whose artifacts were pruned has none.
func (h *Hub) TaskLogs(ctx context.Context, id string) ([]client.TaskLog, error) {
	files, err := h.taskLogFiles(ctx, id)
	if err != nil {
		return nil, err
	}
	logs := make([]client.TaskLog, len(files))
	for i, file := range files {
		logs[i] = file.TaskLog
	}
	return logs, nil
}

// TaskLog reads the end of one log of a task: the latest of the step unless
// the options name a round or a repair. At most client.MaxLogTail bytes come
// back, cut at a line boundary or, inside a longer line, at a character.
func (h *Hub) TaskLog(ctx context.Context, id string, opts client.TaskLogOptions) (client.TaskLogText, error) {
	files, err := h.taskLogFiles(ctx, id)
	if err != nil {
		return client.TaskLogText{}, err
	}
	chosen, found := lastLog(files, func(l client.TaskLog) bool {
		return l.Step == opts.Step && (opts.Round == 0 || l.Round == opts.Round) &&
			(opts.Repair == nil || l.Repair == *opts.Repair)
	})
	if !found {
		return client.TaskLogText{}, fmt.Errorf("task %s has no log for step %q: it was pruned or never written: %w", id, opts.Step, storage.ErrNotFound)
	}
	text, truncated, err := readLogTail(chosen.path, cmp.Or(opts.Tail, client.MaxLogTail))
	if errors.Is(err, os.ErrNotExist) {
		return client.TaskLogText{}, fmt.Errorf("the log of step %q of task %s was pruned: %w", opts.Step, id, storage.ErrNotFound)
	}
	if err != nil {
		return client.TaskLogText{}, fmt.Errorf("read the log of step %q of task %s: %w", opts.Step, id, err)
	}
	return client.TaskLogText{TaskLog: chosen.TaskLog, Text: text, Truncated: truncated}, nil
}

func lastLog(files []taskLogFile, match func(client.TaskLog) bool) (taskLogFile, bool) {
	var latest taskLogFile
	found := false
	for _, file := range files {
		if !match(file.TaskLog) {
			continue
		}
		// The repair and round decide, not the file time, which a copied or
		// restored state directory does not keep.
		if !found || cmp.Or(cmp.Compare(file.Repair, latest.Repair), cmp.Compare(file.Round, latest.Round)) >= 0 {
			latest, found = file, true
		}
	}
	return latest, found
}

// taskLogFiles lists the regular .log files in the task's artifacts directory
// and its .fix-N directories, oldest first. Symbolic links and anything else
// are left out, so a link planted in the directory is neither listed nor read.
func (h *Hub) taskLogFiles(ctx context.Context, id string) ([]taskLogFile, error) {
	task, err := h.db.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	kinds, err := h.stepKinds(ctx, task.Revision, task.Workflow)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(h.artifactsDir, task.ID)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the artifacts of task %s: %w", id, err)
	}
	var files []taskLogFile
	for _, entry := range entries {
		match := repairDir.FindStringSubmatch(entry.Name())
		switch {
		case entry.Type().IsRegular():
			files = appendLog(files, entry, root, 0, kinds)
		case entry.IsDir() && match != nil:
			repair, _ := strconv.Atoi(match[1]) // the pattern admits digits only
			dir := filepath.Join(root, entry.Name())
			inner, readErr := os.ReadDir(dir)
			if readErr != nil {
				return nil, fmt.Errorf("read the artifacts of task %s: %w", id, readErr)
			}
			for _, file := range inner {
				if file.Type().IsRegular() {
					files = appendLog(files, file, dir, repair, kinds)
				}
			}
		}
	}
	slices.SortFunc(files, func(a, b taskLogFile) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.Repair, b.Repair), cmp.Compare(a.Step, b.Step), cmp.Compare(a.Round, b.Round))
	})
	return files, nil
}

// stepKinds returns the kind of each step of the workflow as the task's pinned
// configuration defines it.
func (h *Hub) stepKinds(ctx context.Context, revisionID, workflow string) (map[string]workflows.StepKind, error) {
	revision, err := h.db.Revision(ctx, revisionID)
	if err != nil {
		return nil, err
	}
	pinned, err := h.catalog(revision)
	if err != nil {
		return nil, fmt.Errorf("read the pinned configuration: %w", err)
	}
	kinds := map[string]workflows.StepKind{}
	for _, step := range pinned.Workflows[workflow].Steps {
		kinds[step.ID] = step.Kind
	}
	return kinds, nil
}

func appendLog(files []taskLogFile, entry os.DirEntry, dir string, repair int, kinds map[string]workflows.StepKind) []taskLogFile {
	step, round, ok := parseLogName(entry.Name())
	info, err := entry.Info()
	if !ok || err != nil {
		return files
	}
	kind := client.LogAgent
	switch {
	case strings.HasSuffix(step, ".lint"):
		kind = client.LogLint
	case step == "deliver":
		kind = client.LogDeliver
	case kinds[step] == workflows.StepCheck:
		kind = client.LogCheck
	}
	return append(files, taskLogFile{
		TaskLog: client.TaskLog{Step: step, Round: round, Repair: repair, Kind: kind, Size: info.Size(), Time: info.ModTime().UTC()},
		path:    filepath.Join(dir, entry.Name()),
	})
}

// parseLogName splits "<step>.log" and "<step>.<round>.log", the names
// freshLogPath gives, into the step and its round. A step ID that itself ends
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

// readLogTail returns the last limit bytes of a regular file, from the start
// of a line, and whether the file was longer. It refuses a symbolic link, and
// a file that is replaced by one between the check and the open.
func readLogTail(path string, limit int) (text string, truncated bool, err error) {
	file, size, err := openRegular(filepath.Dir(path), filepath.Base(path))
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

// openRegular opens the regular file name in dir and returns its size. It
// refuses a symbolic link, a name that leads outside dir, and a file that is
// replaced between the check and the open.
func openRegular(dir, name string) (file *os.File, size int64, err error) {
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
