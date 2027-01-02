//go:build unix

package git

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// maxRules bounds the project instructions read for a new conversation.
	maxRules = 32 << 10
	// maxRuleFiles bounds how many files they can come from, maxRuleImports how
	// many imports are looked up, which may name no file, and maxRuleLinks how
	// many symbolic links lead to one.
	maxRuleFiles   = 16
	maxRuleImports = 64
	maxRuleLinks   = 5
)

// ruleRoots are the files where a project can keep its instructions. The first
// that exists counts, as in Claude Code.
var ruleRoots = []string{"CLAUDE.md", ".claude/CLAUDE.md", "AGENTS.md"}

var (
	ruleImport = regexp.MustCompile(`(?:^|\s)@(\S+)`)
	codeSpan   = regexp.MustCompile("`[^`]*`")
)

// Rules returns the instructions that the project has at commit for whoever
// works in it, with the files that they import, such as @AGENTS.md. It is empty
// when there are none to send. It reads only what is committed in the project,
// and says so in the text when something is left out for its size. Files read
// by the CLI are omitted from the text, but their imports are still followed.
func (*Workspace) Rules(ctx context.Context, project, commit string, native ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	var omitted []string
	for _, name := range native {
		file, _, err := readRule(ctx, project, commit, name)
		if err != nil {
			return "", fmt.Errorf("read the project instructions: %w", err)
		}
		if file != "" {
			omitted = append(omitted, file)
		}
	}
	var out strings.Builder
	left := maxRules
	var pending []string
	// Two names of one file count once.
	var seen []string
	add := func(name string) (found bool, err error) {
		file, text, err := readRule(ctx, project, commit, name)
		if err != nil || file == "" {
			return false, err
		}
		if slices.Contains(seen, file) {
			return true, nil
		}
		seen = append(seen, file)
		send := !slices.Contains(omitted, file)
		if left == 0 || len(seen) > maxRuleFiles {
			if send {
				fmt.Fprintf(&out, "[%s is left out for its size: read it in the workspace.]\n\n", file)
			}
			return true, nil
		}
		shown := text
		if len(shown) > left {
			shown = strings.ToValidUTF8(shown[:left], "")
			left = 0
		} else {
			left -= len(shown)
		}
		if send {
			fmt.Fprintf(&out, "Contents of %s:\n\n%s\n\n", file, strings.TrimSpace(shown))
			if len(shown) < len(text) {
				fmt.Fprintf(&out, "[%s is cut here for its size: read the rest in the workspace.]\n\n", file)
			}
		}
		for _, name := range ruleImports(file, shown) {
			if !slices.Contains(pending, name) {
				pending = append(pending, name)
			}
		}
		return true, nil
	}
	for _, root := range ruleRoots {
		found, err := add(root)
		if err != nil {
			return "", fmt.Errorf("read the project instructions: %w", err)
		}
		if found {
			break
		}
	}
	// The files that are only named still count, so that a long chain ends.
	for i := 0; i < min(len(pending), maxRuleImports) && len(seen) <= maxRuleFiles; i++ {
		if _, err := add(pending[i]); err != nil {
			return "", fmt.Errorf("read the project instructions: %w", err)
		}
	}
	return strings.TrimSpace(out.String()), nil
}

// readRule returns the text of a file of the commit and the name that it has
// after its links, or no name when the commit has no such text file.
func readRule(ctx context.Context, project, commit, name string) (file, text string, err error) {
	for range maxRuleLinks {
		// An import such as @:(x) is a name, not a pattern of git.
		entry, err := run(ctx, project, []string{"GIT_LITERAL_PATHSPECS=1"}, "ls-tree", "--full-tree", "-z", commit, "--", name)
		if err != nil {
			return "", "", err
		}
		fields := strings.Fields(strings.TrimSuffix(string(entry), "\x00"))
		if len(fields) < 3 || fields[1] != "blob" {
			return "", "", nil
		}
		var content boundedBuffer
		if err := runTo(ctx, &content, project, nil, "cat-file", "blob", fields[2]); err != nil {
			return "", "", err
		}
		data := content.buf.Bytes()
		if fields[0] == "120000" {
			target, ok := inRepository(name, string(data))
			if !ok {
				return "", "", nil
			}
			name = target
			continue
		}
		if bytes.IndexByte(data, 0) >= 0 || !content.exceeded && !utf8.Valid(data) {
			return "", "", nil
		}
		return name, string(data), nil
	}
	return "", "", nil
}

// ruleImports returns the files that the text of file imports: each @path
// outside code, relative to the file. Those outside the repository are left out.
func ruleImports(file, text string) []string {
	var found []string
	fence := ""
	for line := range strings.Lines(text) {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		for _, match := range ruleImport.FindAllStringSubmatch(codeSpan.ReplaceAllString(line, "`"), -1) {
			name, ok := inRepository(file, strings.TrimRight(match[1], ".,;:!?)"))
			if ok && !slices.Contains(found, name) {
				found = append(found, name)
			}
		}
	}
	return found
}

// inRepository resolves target, a path relative to the folder of file, and
// reports whether it names something inside the repository.
func inRepository(file, target string) (string, bool) {
	if target == "" || path.IsAbs(target) || strings.HasPrefix(target, "~") || strings.ContainsRune(target, 0) {
		return "", false
	}
	name := path.Join(path.Dir(file), target)
	return name, name != "." && name != ".." && !strings.HasPrefix(name, "../")
}
