package manifest

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/skills"
)

// skillName restricts skill names.
var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func (c configDTO) validateSkills(errs *Errors) {
	checkEntries(errs, "skills", len(c.Skills))
	for _, id := range sortedKeys(c.Skills) {
		item := c.Skills[id]
		path := joinPath("skills", id)
		if !skillName.MatchString(id) {
			errs.add(CodeInvalidID, path, "invalid skill name %q", id)
		}
		item.validate(errs, path, id)
	}
}

func (item Skill) validate(errs *Errors, path, name string) {
	if item.Path != "" {
		if !filepath.IsLocal(item.Path) || strings.Contains("/"+filepath.ToSlash(item.Path)+"/", "/../") {
			errs.add(CodeInvalidPath, path+".path", "skill path must be local and contain no ..")
		}
		if len(item.Files) > 0 || item.Description != "" {
			errs.add(CodeConflict, path, "skill path and snapshot files are mutually exclusive")
		}
		return
	}
	value := skills.Skill{Name: name, Description: item.Description}
	for _, f := range item.Files {
		data, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			errs.add(CodeInvalidValue, path, "invalid file data")
			continue
		}
		value.Files = append(value.Files, skills.File{Path: f.Path, Data: data})
	}
	if err := skills.Validate(value); err != nil {
		errs.add(CodeInvalidValue, path, "%v", err)
	}
}

// readSkill reads the skill in a directory of the manifest. It rejects symlinks
// in every component and bounds files as they are read.
func readSkill(root *os.Root, dir, name string) (skills.Skill, error) {
	reader := skillReader{root: root, skill: skills.Skill{Name: name}}
	path, err := localDir(root, dir)
	if err != nil {
		return reader.skill, err
	}
	if err := reader.read(path, ""); err != nil {
		return reader.skill, err
	}
	for _, f := range reader.skill.Files {
		if f.Path != "SKILL.md" {
			continue
		}
		declared, description, err := skills.Parse(f.Data)
		if err != nil {
			return reader.skill, err
		}
		if declared != name {
			return reader.skill, fmt.Errorf("skill name %q does not match %q", declared, name)
		}
		reader.skill.Description = description
	}
	return reader.skill, skills.Validate(reader.skill)
}

// LoadSkill reads the skill in a folder as a snapshot holds it, and the name that
// its SKILL.md gives it.
func LoadSkill(dir string) (name string, skill Skill, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", Skill{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", Skill{}, err
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("SKILL.md")
	if err != nil {
		return "", Skill{}, fmt.Errorf("a skill is a folder with a SKILL.md: %w", err)
	}
	if name, _, err = skills.Parse(data); err != nil {
		return "", Skill{}, fmt.Errorf("SKILL.md: %w", err)
	}
	read, err := readSkill(root, ".", name)
	return name, snapshotSkill(read), err
}

// snapshotSkill holds the files of a skill in a configuration.
func snapshotSkill(skill skills.Skill) Skill {
	held := Skill{Description: skill.Description}
	for _, file := range skill.Files {
		held.Files = append(held.Files, SkillFile{Path: file.Path, Data: base64.StdEncoding.EncodeToString(file.Data)})
	}
	return held
}

// localDir returns the path of a directory below root that no symlink leads to.
func localDir(root *os.Root, dir string) (string, error) {
	current := "."
	for part := range strings.SplitSeq(filepath.ToSlash(dir), "/") {
		if part == "." {
			continue
		}
		if part == ".." || part == "" {
			return "", errors.New("invalid skill path")
		}
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
			return "", errors.New("skill path contains a non-directory or symlink")
		}
	}
	return current, nil
}

// skillReader collects the files of a skill within its limits.
type skillReader struct {
	root  *os.Root
	skill skills.Skill
	bytes int
}

// read adds the files below path, in name order. rel is path within the skill.
func (r *skillReader) read(path, rel string) error {
	f, err := r.root.Open(path)
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, entry := range entries {
		full, child := filepath.Join(path, entry.Name()), filepath.Join(rel, entry.Name())
		info, err := r.root.Lstat(full)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			err = fmt.Errorf("symlink %q is not allowed", child)
		case info.IsDir():
			err = r.read(full, child)
		case !info.Mode().IsRegular():
			err = fmt.Errorf("%q is not a regular file", child)
		default:
			err = r.add(full, child)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *skillReader) add(path, rel string) error {
	if len(r.skill.Files) >= skills.MaxFiles {
		return errors.New("skill exceeds file limit")
	}
	f, err := r.root.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// readBounded returns an *Error, whose nil is not a nil error.
	data, failure := readBounded(f, int64(skills.MaxBytes-r.bytes), rel)
	if failure != nil {
		return failure
	}
	r.bytes += len(data)
	r.skill.Files = append(r.skill.Files, skills.File{Path: filepath.ToSlash(rel), Data: data})
	return nil
}
