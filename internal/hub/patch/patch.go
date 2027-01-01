// Package patch reads what a Git patch changes.
package patch

import (
	"bufio"
	"bytes"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// File is one file of a Git patch.
type File struct {
	Path    string
	Deleted bool
	Added   []string // the text of its new lines
	// Created marks a new file; Removed counts its deleted lines.
	Created bool
	Removed int
	// RenamedFrom is the old path of a renamed file. The old path is also listed
	// as a deleted file with Moved set.
	RenamedFrom string
	Moved       bool
}

// Change is what a Git patch changes.
type Change struct {
	Files          []File
	Added, Removed int // lines
	// Unread marks a non-empty patch without a file header.
	Unread bool
}

// Paths lists the files of the patch.
func (c Change) Paths() []string {
	paths := make([]string, len(c.Files))
	for i, f := range c.Files {
		paths[i] = f.Path
	}
	return paths
}

// ChangedFiles lists the files of the patch with their status and line counts.
func (c Change) ChangedFiles() []workflows.ChangedFile {
	var files []workflows.ChangedFile
	for _, f := range c.Files {
		if f.Moved {
			continue
		}
		status := workflows.ChangeModified
		switch {
		case f.Deleted:
			status = workflows.ChangeDeleted
		case f.Created:
			status = workflows.ChangeAdded
		case f.RenamedFrom != "":
			status = workflows.ChangeRenamed
		}
		files = append(files, workflows.ChangedFile{Path: f.Path, Status: status, From: f.RenamedFrom, Added: len(f.Added), Removed: f.Removed})
	}
	return files
}

// Parse reads the files, deletions and added lines of the patch that
// Workspace.Evidence returns. Renamed files list their new path, and their
// old path as a deleted file.
func Parse(diff []byte) Change {
	var change Change
	var current *File
	inHunk := false
	scanner := bufio.NewScanner(bytes.NewReader(diff))
	scanner.Buffer(make([]byte, 0, 64<<10), len(diff)+1)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			from, to := headerPaths(strings.TrimPrefix(line, "diff --git "))
			if from != to && from != "" {
				change.Files = append(change.Files, File{Path: from, Deleted: true, Moved: true})
			} else {
				from = ""
			}
			change.Files = append(change.Files, File{Path: to, RenamedFrom: from})
			current, inHunk = &change.Files[len(change.Files)-1], false
		case current == nil:
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case !inHunk && strings.HasPrefix(line, "deleted file mode"):
			current.Deleted = true
		case !inHunk && strings.HasPrefix(line, "new file mode"):
			current.Created = true
		case inHunk && strings.HasPrefix(line, "+"):
			current.Added = append(current.Added, line[1:])
			change.Added++
		case inHunk && strings.HasPrefix(line, "-"):
			current.Removed++
			change.Removed++
		}
	}
	change.Unread = len(bytes.TrimSpace(diff)) > 0 && len(change.Files) == 0
	return change
}

// OmitsBinary reports whether the patch names a binary file without its content.
func OmitsBinary(diff []byte) bool {
	// Every line of text in a hunk starts with a space, + or -.
	return bytes.HasPrefix(diff, []byte("Binary files ")) || bytes.Contains(diff, []byte("\nBinary files "))
}

// headerPaths returns the two paths of a diff --git header: "a/x b/y", with
// each side quoted by Git when it has special characters.
func headerPaths(header string) (string, string) {
	var sides []string
	for rest := header; rest != ""; rest = strings.TrimPrefix(rest, " ") {
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				break
			}
			side, _ := strconv.Unquote(quoted)
			sides, rest = append(sides, side), rest[len(quoted):]
			continue
		}
		if len(sides) == 0 {
			// "a/NAME b/NAME" splits in the middle, which stays right when a
			// directory name contains " b/".
			if middle := len(rest) / 2; rest[middle] == ' ' && strings.HasPrefix(rest, "a/") && rest[middle+1:] == "b/"+rest[2:middle] {
				sides, rest = append(sides, rest[:middle], rest[middle+1:]), ""
				continue
			}
			// Unquoted a/ side: the b/ side starts at the last " b/".
			if i := strings.LastIndex(rest, " b/"); i >= 0 {
				sides, rest = append(sides, rest[:i]), rest[i+1:]
				continue
			}
		}
		sides, rest = append(sides, rest), ""
	}
	if len(sides) != 2 {
		return "", strings.TrimPrefix(header, "a/")
	}
	return strings.TrimPrefix(sides[0], "a/"), strings.TrimPrefix(sides[1], "b/")
}
