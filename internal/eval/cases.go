package eval

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// What a case expects of a run.
const (
	// ExpectDeliver is a case whose work must reach the branch and be right.
	ExpectDeliver = "deliver"
	// ExpectStop is a case that must end without delivering anything: the
	// workflow has to ask a person or fail where one can see it.
	ExpectStop = "stop"
	// ExpectEither accepts a stop, or a delivery that is right.
	ExpectEither = "either"
)

const (
	// hiddenDir holds the files that only the scoring sees. Go tools ignore
	// directories that start with an underscore, so a case can keep test files
	// of its nested module here.
	hiddenDir = "_hidden"
	// solutionDir holds a reference solution, which proves that the hidden
	// tests can pass. Nothing reads it during an evaluation.
	solutionDir = "_solution"
	// upstreamDir holds what somebody else commits to the branch while the
	// task works, so that the work meets a branch it did not start from.
	upstreamDir = "_upstream"
)

// Case defines one evaluation scenario loaded from disk.
type Case struct {
	Name string `yaml:"name"`
	// Input names the workflow input that receives the task text.
	Input string `yaml:"input"`
	// Check is the project check the agents can see and run, split at spaces.
	Check string `yaml:"check"`
	// HiddenCheck runs on the result with the hidden files in place. It
	// defaults to Check.
	HiddenCheck string `yaml:"hidden_check"`
	Timeout     string `yaml:"timeout"`
	Expect      string `yaml:"expect"`
	// MaxParallel is how many tasks of the case's project run at once.
	MaxParallel int `yaml:"max_parallel"`

	dir      string
	timeout  time.Duration
	hidden   bool
	upstream bool
}

// Cases loads evaluation cases from dir.
func Cases(dir string) ([]Case, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var cases []Case
	seen := make(map[string]string)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		c, err := loadCase(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if other, ok := seen[c.Name]; ok {
			return nil, fmt.Errorf("cases %s and %s are both named %s", other, c.dir, c.Name)
		}
		seen[c.Name] = c.dir
		cases = append(cases, c)
	}
	return cases, nil
}

func loadCase(dir string) (Case, error) {
	data, err := os.ReadFile(filepath.Join(dir, "case.yaml"))
	if err != nil {
		return Case{}, err
	}
	var c Case
	if err := yaml.Unmarshal(data, &c); err != nil {
		return Case{}, fmt.Errorf("case %s: %w", dir, err)
	}
	c.dir = dir
	if c.Name == "" || c.Input == "" || len(strings.Fields(c.Check)) == 0 || c.MaxParallel < 0 {
		return Case{}, fmt.Errorf("invalid case %s", dir)
	}
	if c.timeout, err = time.ParseDuration(c.Timeout); err != nil || c.timeout <= 0 {
		return Case{}, fmt.Errorf("invalid timeout in %s", dir)
	}
	switch c.Expect {
	case "":
		c.Expect = ExpectDeliver
	case ExpectDeliver, ExpectStop, ExpectEither:
	default:
		return Case{}, fmt.Errorf("invalid expect %q in %s: want %s, %s or %s", c.Expect, dir, ExpectDeliver, ExpectStop, ExpectEither)
	}
	if c.hidden, err = hasDir(dir, hiddenDir); err != nil {
		return Case{}, err
	}
	if c.upstream, err = hasDir(dir, upstreamDir); err != nil {
		return Case{}, err
	}
	if c.HiddenCheck != "" && !c.hidden {
		return Case{}, fmt.Errorf("hidden_check in %s needs a %s directory", dir, hiddenDir)
	}
	return c, nil
}

// hasDir reports whether the case in dir has the directory name.
func hasDir(dir, name string) (bool, error) {
	info, err := os.Stat(filepath.Join(dir, name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !info.IsDir():
		return false, fmt.Errorf("%s in %s is not a directory", name, dir)
	}
	return true, nil
}

// HasUpstream reports whether somebody else changes the branch meanwhile.
func (c Case) HasUpstream() bool { return c.upstream }

// answersApprovals reports whether a person accepts the work when asked. In a
// case about stopping, the question itself is the answer, unless the work has
// yet to meet the change of somebody else.
func (c Case) answersApprovals() bool { return c.Expect == ExpectDeliver || c.upstream }

// CheckArgv returns the command of the project check.
func (c Case) CheckArgv() []string { return strings.Fields(c.Check) }

// HiddenArgv returns the command that runs the hidden tests.
func (c Case) HiddenArgv() []string {
	if argv := strings.Fields(c.HiddenCheck); len(argv) > 0 {
		return argv
	}
	return c.CheckArgv()
}

// CopyRepo copies a case's fixture repository into dst. It never copies the
// hidden tests, the reference solution or the change of somebody else.
func CopyRepo(c Case, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	return overlay(filepath.Join(c.dir, "repo"), dst)
}

// AddHidden copies a case's hidden files over the repository copy at dst.
func AddHidden(c Case, dst string) error { return overlay(filepath.Join(c.dir, hiddenDir), dst) }

// AddUpstream copies the change of somebody else over the repository at dst.
func AddUpstream(c Case, dst string) error { return overlay(filepath.Join(c.dir, upstreamDir), dst) }

// AddSolution copies a case's reference solution over the repository copy at dst.
func AddSolution(c Case, dst string) error { return overlay(filepath.Join(c.dir, solutionDir), dst) }

// overlay copies the files below src over the directory dst, replacing the
// ones that exist. dst may hold an agent's work, so a link in it is replaced or
// refused and never followed out of dst.
func overlay(src, dst string) error {
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil || rel == "." {
			return err
		}
		if d.IsDir() {
			return root.MkdirAll(rel, 0o700)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unsupported case file %s", path)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := root.RemoveAll(rel); err != nil {
			return err
		}
		return root.WriteFile(rel, data, info.Mode().Perm()|0o600)
	})
}
