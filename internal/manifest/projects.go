package manifest

import (
	"path/filepath"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func (p Project) validate(errs *Errors, path string) {
	validateDispatchLimit(errs, joinPath(path, "max_parallel"), p.MaxParallel)
	rootPath := joinPath(path, "root")
	checkAbsPath(errs, rootPath, p.Root)
	if filepath.IsAbs(p.Root) && filepath.Dir(p.Root) == p.Root {
		errs.add(CodeInvalidPath, rootPath, "project root must not be the file system root")
	}
	if p.BaseBranch != "" && !validBranch(p.BaseBranch) {
		errs.add(CodeInvalidValue, joinPath(path, "base_branch"), "invalid branch name %q", p.BaseBranch)
	}
	setupPath := joinPath(path, "setup")
	if p.Setup.Format != "" || p.Setup.Lint != nil || p.Setup.MaxParallel != nil {
		errs.add(CodeInvalidValue, setupPath, "setup accepts only argv and timeout")
	}
	p.Setup.validate(errs, setupPath)
	p.Check.validate(errs, joinPath(path, "check"))
	p.Check.validateLint(errs, joinPath(path, "check"))
	p.validateCheckParallel(errs, joinPath(path, "check"))
	p.Rails.validate(errs, joinPath(path, "rails"))
}

func (cmd Command) validate(errs *Errors, path string) {
	timeoutPath := joinPath(path, "timeout")
	formatPath := joinPath(path, "format")
	if cmd.Format != "" && cmd.Format != workflows.CheckFormatGoTest {
		errs.add(CodeInvalidValue, formatPath, "format must be go_test")
	} else if cmd.Format != "" && len(cmd.Argv) == 0 {
		errs.add(CodeInvalidValue, formatPath, "format requires argv")
	}
	if len(cmd.Argv) == 0 {
		if cmd.Timeout != "" {
			errs.add(CodeInvalidValue, timeoutPath, "timeout requires argv")
		}
		return
	}
	argvPath := joinPath(path, "argv")
	if len(cmd.Argv) > MaxArgs {
		errs.add(CodeTooLarge, argvPath, "argv has %d entries, more than %d", len(cmd.Argv), MaxArgs)
	}
	for i, arg := range cmd.Argv {
		if arg == "" {
			errs.add(CodeInvalidValue, indexPath(argvPath, i), "argument must not be empty")
			continue
		}
		checkText(errs, indexPath(argvPath, i), arg, MaxArgBytes, false)
	}
	checkDuration(errs, timeoutPath, cmd.Timeout, MaxRunTimeout)
}

// validateLint checks the lint command of a project check. Lint has no format
// and cannot nest another lint.
func (cmd Command) validateLint(errs *Errors, path string) {
	if cmd.Lint == nil {
		return
	}
	lintPath := joinPath(path, "lint")
	switch {
	case len(cmd.Argv) == 0:
		errs.add(CodeInvalidValue, lintPath, "lint requires check argv")
	case len(cmd.Lint.Argv) == 0:
		errs.add(CodeInvalidValue, joinPath(lintPath, "argv"), "lint requires argv")
	case cmd.Lint.Format != "" || cmd.Lint.Lint != nil || cmd.Lint.MaxParallel != nil:
		errs.add(CodeInvalidValue, lintPath, "lint accepts only argv and timeout")
	}
	cmd.Lint.validate(errs, lintPath)
}

// validateCheckParallel checks check.max_parallel: it needs a check command
// and cannot exceed the project's own max_parallel (default 1).
func (p Project) validateCheckParallel(errs *Errors, path string) {
	limit := p.Check.MaxParallel
	if limit == nil {
		return
	}
	limitPath := joinPath(path, "max_parallel")
	ceiling := dispatchLimit(p.MaxParallel)
	switch {
	case len(p.Check.Argv) == 0:
		errs.add(CodeInvalidValue, limitPath, "max_parallel requires argv")
	case *limit < 1 || *limit > ceiling:
		errs.add(CodeInvalidValue, limitPath, "must be between 1 and the project max_parallel (%d)", ceiling)
	}
}

// validateCheckPrograms rejects a relative path as the program of a setup, a
// check or its lint, which would not run from the task workspace.
func (c configDTO) validateCheckPrograms(errs *Errors) {
	for _, id := range sortedKeys(c.Projects) {
		check, path := c.Projects[id].Check, joinPath(joinPath("projects", id), "check")
		checkProgram(errs, joinPath(joinPath(joinPath("projects", id), "setup"), "argv"), c.Projects[id].Setup.Argv)
		checkProgram(errs, joinPath(path, "argv"), check.Argv)
		if check.Lint != nil {
			checkProgram(errs, joinPath(joinPath(path, "lint"), "argv"), check.Lint.Argv)
		}
	}
}

func checkProgram(errs *Errors, argvPath string, argv []string) {
	if len(argv) > 0 && strings.Contains(argv[0], "/") && !filepath.IsAbs(argv[0]) {
		errs.add(CodeInvalidPath, indexPath(argvPath, 0), "program %q must be an absolute path or a name on PATH; for a script of the project, use its interpreter, such as [\"sh\", %q]", argv[0], argv[0])
	}
}
